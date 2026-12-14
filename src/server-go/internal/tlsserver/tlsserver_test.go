package tlsserver

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const testHostname = "local-ip.test"

// keys is a CA certificate and a leaf for *.local-ip.test signed by it, in
// the local-ip keys response shape.
type keys struct {
	resp map[string]string
	ca   *x509.Certificate
}

func newKeys(t *testing.T) keys {
	t.Helper()
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	caTmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "test CA"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTmpl, caTmpl, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	ca, err := x509.ParseCertificate(caDER)
	if err != nil {
		t.Fatal(err)
	}

	leafKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	leafTmpl := &x509.Certificate{
		SerialNumber: big.NewInt(2),
		Subject:      pkix.Name{CommonName: "*." + testHostname},
		DNSNames:     []string{"*." + testHostname},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	leafDER, err := x509.CreateCertificate(rand.Reader, leafTmpl, ca, &leafKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalECPrivateKey(leafKey)
	if err != nil {
		t.Fatal(err)
	}
	certPEM := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: leafDER}))
	chainPEM := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER}))
	return keys{
		resp: map[string]string{
			"privkey":   string(pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})),
			"cert":      certPEM,
			"chain":     chainPEM,
			"fullchain": certPEM + chainPEM,
		},
		ca: ca,
	}
}

// keysServer serves body as the keys endpoint and counts requests.
func keysServer(t *testing.T, handler http.HandlerFunc) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		handler(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv, &hits
}

func jsonHandler(v any) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(v)
	}
}

// fakeClock is a settable clock.
type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

func hello(name string) *tls.ClientHelloInfo { return &tls.ClientHelloInfo{ServerName: name} }

// captureLogs sends the default slog output to a buffer for the test.
func captureLogs(t *testing.T) *syncBuffer {
	t.Helper()
	buf := &syncBuffer{}
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return buf
}

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// serveTLS starts an HTTPS server using c for certificates.
func serveTLS(t *testing.T, c *Certs) string {
	t.Helper()
	ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{GetCertificate: c.GetCertificate})
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{
		Handler:  http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "Hello, world!") }),
		ErrorLog: slog.NewLogLogger(slog.DiscardHandler, slog.LevelDebug),
	}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	return ln.Addr().String()
}

// get requests https://<serverName>/ from addr, trusting only ca.
func get(addr, serverName string, ca *x509.Certificate) (*http.Response, error) {
	roots := x509.NewCertPool()
	if ca != nil {
		roots.AddCert(ca)
	}
	client := &http.Client{
		Timeout: 5 * time.Second,
		Transport: &http.Transport{
			TLSClientConfig: &tls.Config{RootCAs: roots, ServerName: serverName},
			DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
				var d net.Dialer
				return d.DialContext(ctx, network, addr)
			},
		},
	}
	resp, err := client.Get("https://" + serverName + "/")
	if err != nil {
		return nil, err
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	return resp, nil
}

func TestHandshakeWithLocalIPCert(t *testing.T) {
	k := newKeys(t)
	ks, hits := keysServer(t, jsonHandler(k.resp))
	c := &Certs{Hostname: testHostname, KeysURL: ks.URL + "/keys", HTTP: ks.Client()}
	addr := serveTLS(t, c)

	resp, err := get(addr, "127-0-0-1."+testHostname, k.ca)
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	if resp.StatusCode != 200 {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	// cert + "\n" + chain: the server sends the leaf and the CA.
	if n := len(resp.TLS.PeerCertificates); n != 2 {
		t.Errorf("peer certificates = %d, want 2 (cert + chain)", n)
	}
	if got := hits.Load(); got != 1 {
		t.Errorf("keys fetched %d times, want 1", got)
	}
}

func TestSubsequentHandshakesUseCachedKeys(t *testing.T) {
	k := newKeys(t)
	ks, hits := keysServer(t, jsonHandler(k.resp))
	c := &Certs{Hostname: testHostname, KeysURL: ks.URL, HTTP: ks.Client()}
	addr := serveTLS(t, c)

	for i := range 2 {
		resp, err := get(addr, "127-0-0-1."+testHostname, k.ca)
		if err != nil {
			t.Fatalf("request %d: %v", i, err)
		}
		if resp.StatusCode != 200 {
			t.Fatalf("request %d: status = %d", i, resp.StatusCode)
		}
	}
	if got := hits.Load(); got != 1 {
		t.Errorf("keys fetched %d times, want 1", got)
	}
}

func TestCertsCacheOneHour(t *testing.T) {
	k := newKeys(t)
	clock := &fakeClock{now: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
	// The fetch itself takes 10 minutes: the hour counts from its start.
	ks, hits := keysServer(t, func(w http.ResponseWriter, r *http.Request) {
		clock.Advance(10 * time.Minute)
		jsonHandler(k.resp)(w, r)
	})
	c := &Certs{Hostname: testHostname, KeysURL: ks.URL, HTTP: ks.Client(), Now: clock.Now}

	if _, err := c.GetCertificate(hello("10-0-0-1." + testHostname)); err != nil {
		t.Fatal(err)
	}
	clock.Advance(49 * time.Minute) // 59 min after the fetch started
	if _, err := c.GetCertificate(hello("10-0-0-1." + testHostname)); err != nil {
		t.Fatal(err)
	}
	if got := hits.Load(); got != 1 {
		t.Fatalf("within the hour: keys fetched %d times, want 1", got)
	}
	clock.Advance(time.Minute) // exactly one hour after the fetch started
	if _, err := c.GetCertificate(hello("10-0-0-1." + testHostname)); err != nil {
		t.Fatal(err)
	}
	if got := hits.Load(); got != 2 {
		t.Fatalf("after the hour: keys fetched %d times, want 2", got)
	}
}

func TestOtherSNIFails(t *testing.T) {
	k := newKeys(t)
	ks, hits := keysServer(t, jsonHandler(k.resp))
	c := &Certs{Hostname: testHostname, KeysURL: ks.URL, HTTP: ks.Client()}

	for _, name := range []string{"example.com", ""} {
		cert, err := c.GetCertificate(hello(name))
		if err == nil || cert != nil {
			t.Errorf("SNI %q: cert=%v err=%v, want an error", name, cert, err)
		}
	}
	if got := hits.Load(); got != 0 {
		t.Errorf("keys fetched %d times for unrelated hostnames, want 0", got)
	}

	// A real handshake fails immediately instead of hanging.
	addr := serveTLS(t, c)
	done := make(chan error, 1)
	go func() {
		_, err := get(addr, "example.com", k.ca)
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("handshake for example.com succeeded")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("handshake for example.com did not fail promptly")
	}
}

func TestInvalidKeysFail(t *testing.T) {
	logs := captureLogs(t)
	ks, hits := keysServer(t, jsonHandler(map[string]string{"privkey": "", "chain": "", "fullchain": ""}))
	c := &Certs{Hostname: testHostname, KeysURL: ks.URL, HTTP: ks.Client()}
	addr := serveTLS(t, c)

	if _, err := get(addr, "127-0-0-1."+testHostname, nil); err == nil {
		t.Fatal("handshake succeeded with invalid keys")
	}
	out := logs.String()
	if !strings.Contains(out, "Failed to parse local IP keys") {
		t.Errorf("logs = %q, want a parse error", out)
	}
	if !strings.Contains(out, "Local IP keys not available") {
		t.Errorf("logs = %q, want 'Local IP keys not available'", out)
	}
	// Failures are not cached: the next handshake fetches again.
	if _, err := c.GetCertificate(hello("127-0-0-1." + testHostname)); err == nil {
		t.Fatal("second attempt succeeded")
	}
	if got := hits.Load(); got != 2 {
		t.Errorf("keys fetched %d times, want 2", got)
	}
}

func TestUnusableKeyPairFails(t *testing.T) {
	ks, _ := keysServer(t, jsonHandler(map[string]string{"privkey": "x", "cert": "y", "chain": "z", "fullchain": "w"}))
	c := &Certs{Hostname: testHostname, KeysURL: ks.URL, HTTP: ks.Client()}
	if _, err := c.GetCertificate(hello("127-0-0-1." + testHostname)); err == nil {
		t.Fatal("garbage PEM accepted")
	}
}

func TestNonOKStatusFails(t *testing.T) {
	ks, _ := keysServer(t, func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "nope", http.StatusBadGateway)
	})
	c := &Certs{Hostname: testHostname, KeysURL: ks.URL, HTTP: ks.Client()}
	if _, err := c.GetCertificate(hello("127-0-0-1." + testHostname)); err == nil {
		t.Fatal("502 accepted")
	}
}

func TestFetchFailureLogsHostOnly(t *testing.T) {
	logs := captureLogs(t)
	c := &Certs{
		Hostname: testHostname,
		KeysURL:  "https://keys.invalid:1/secret-path?token=secret-query",
		HTTP: &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			return nil, errors.New("network failure")
		})},
	}
	if _, err := c.GetCertificate(hello("127-0-0-1." + testHostname)); err == nil {
		t.Fatal("fetch failure accepted")
	}
	out := logs.String()
	if !strings.Contains(out, "Failed to fetch local IP keys") || !strings.Contains(out, "network failure") {
		t.Errorf("logs = %q, want the fetch failure", out)
	}
	if !strings.Contains(out, "keys.invalid") {
		t.Errorf("logs = %q, want the keys host", out)
	}
	if strings.Contains(out, "secret") {
		t.Errorf("logs leak the keys URL path or query: %q", out)
	}
	if !strings.Contains(out, "Local IP keys not available") {
		t.Errorf("logs = %q, want 'Local IP keys not available'", out)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
