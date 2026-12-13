package fetch

import (
	"context"
	"io"
	"math"
	"net/http"
	"strconv"
	"time"
)

// maxRetryWait caps any single wait, like undici's retry maxTimeout default.
const maxRetryWait = 30 * time.Second

type retryTransport struct {
	next       http.RoundTripper
	maxRetries int
	minWait    time.Duration
	factor     float64
}

// NewRetry retries GET requests on network errors and on status
// 429/500/502/503/504, at most maxRetries times. Before retry n (0-based) it
// waits minWait*factor^n, or the response's Retry-After when present. It
// stops as soon as the request context is done. When retries run out the
// last response (or error) is returned.
func NewRetry(next http.RoundTripper, maxRetries int, minWait time.Duration, factor float64) http.RoundTripper {
	return &retryTransport{next: next, maxRetries: maxRetries, minWait: minWait, factor: factor}
}

func retryableStatus(code int) bool {
	switch code {
	case http.StatusTooManyRequests, http.StatusInternalServerError, http.StatusBadGateway,
		http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		return true
	}
	return false
}

func (t *retryTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Method != http.MethodGet {
		return t.next.RoundTrip(req)
	}
	ctx := req.Context()
	for attempt := 0; ; attempt++ {
		resp, err := t.next.RoundTrip(req)
		if attempt >= t.maxRetries || ctx.Err() != nil {
			return resp, err
		}
		if err == nil && !retryableStatus(resp.StatusCode) {
			return resp, nil
		}

		wait := time.Duration(float64(t.minWait) * math.Pow(t.factor, float64(attempt)))
		if err == nil {
			if ra, ok := retryAfter(resp.Header.Get("Retry-After"), time.Now()); ok {
				wait = ra
			}
			// Close before waiting: the batch transport counts the request as
			// finished only once its body is closed.
			io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
			resp.Body.Close()
		}
		wait = min(wait, maxRetryWait)

		timer := time.NewTimer(wait)
		select {
		case <-timer.C:
		case <-ctx.Done():
			timer.Stop()
			return nil, context.Cause(ctx)
		}
	}
}

// retryAfter parses a Retry-After value: delay seconds or an HTTP date.
func retryAfter(v string, now time.Time) (time.Duration, bool) {
	if v == "" {
		return 0, false
	}
	if s, err := strconv.Atoi(v); err == nil && s >= 0 {
		return time.Duration(s) * time.Second, true
	}
	if at, err := http.ParseTime(v); err == nil {
		return max(at.Sub(now), 0), true
	}
	return 0, false
}
