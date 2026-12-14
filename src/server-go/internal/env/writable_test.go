package env

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func skipIfRoot(t *testing.T) {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("root can write to read-only directories")
	}
}

// readOnly makes dir read-only and restores it at cleanup, so TempDir can
// remove it.
func readOnly(t *testing.T, dir string) {
	t.Helper()
	if err := os.Chmod(dir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })
}

func TestCheckWritableOK(t *testing.T) {
	dir := t.TempDir()
	for _, sub := range []string{ConfigDir(dir), DownloadsDirFor(dir)} {
		if err := os.MkdirAll(sub, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := CheckWritable(dir); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 {
		t.Errorf("temp file left behind: %v", entries)
	}
}

func TestCheckWritableMissingSubdirs(t *testing.T) {
	dir := t.TempDir()
	if err := CheckWritable(dir); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if _, err := os.Stat(ConfigDir(dir)); !os.IsNotExist(err) {
		t.Errorf("config dir should not be created, stat err = %v", err)
	}
}

func TestCheckWritableCreatesMissingAddonDir(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "new", "addon")
	if err := CheckWritable(dir); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if fi, err := os.Stat(dir); err != nil || !fi.IsDir() {
		t.Fatalf("addon dir not created: %v", err)
	}
}

func TestCheckWritableUncreatableAddonDir(t *testing.T) {
	skipIfRoot(t)
	parent := t.TempDir()
	readOnly(t, parent)
	dir := filepath.Join(parent, "addon")
	err := CheckWritable(dir)
	if err == nil {
		t.Fatal("expected an error")
	}
	for _, want := range []string{dir, "not writable", "65532"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not contain %q", err, want)
		}
	}
}

func TestCheckWritableReadOnlyRoot(t *testing.T) {
	skipIfRoot(t)
	dir := t.TempDir()
	readOnly(t, dir)
	err := CheckWritable(dir)
	if err == nil {
		t.Fatal("expected an error")
	}
	for _, want := range []string{dir, "65532", "chown -R 65532:65532 /addon"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not contain %q", err, want)
		}
	}
}

func TestCheckWritableReadOnlyDownloads(t *testing.T) {
	skipIfRoot(t)
	dir := t.TempDir()
	downloads := filepath.Join(dir, "downloads")
	if err := os.Mkdir(downloads, 0o755); err != nil {
		t.Fatal(err)
	}
	readOnly(t, downloads)
	err := CheckWritable(dir)
	if err == nil {
		t.Fatal("expected an error")
	}
	for _, want := range []string{downloads, "65532", "bind mount", "sudo chown -R 65532:65532 <host downloads dir>"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not contain %q", err, want)
		}
	}
}

func TestCheckWritableReadOnlyConfigHasNoBindMountHint(t *testing.T) {
	skipIfRoot(t)
	dir := t.TempDir()
	config := ConfigDir(dir)
	if err := os.Mkdir(config, 0o755); err != nil {
		t.Fatal(err)
	}
	readOnly(t, config)
	err := CheckWritable(dir)
	if err == nil {
		t.Fatal("expected an error")
	}
	if !strings.Contains(err.Error(), config) || !strings.Contains(err.Error(), "busybox chown -R 65532:65532 /addon") {
		t.Errorf("error %q lacks the directory or the volume hint", err)
	}
	if strings.Contains(err.Error(), "bind mount") {
		t.Errorf("error %q has the bind-mount hint for the config dir", err)
	}
}
