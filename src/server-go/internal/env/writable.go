package env

import (
	"fmt"
	"os"
	"path/filepath"
)

// ConfigDir is the directory that holds the database: <addonDir>/config.
func ConfigDir(addonDir string) string { return filepath.Join(addonDir, "config") }

// DownloadsDirFor is the downloads directory, where the torrent engine also
// keeps its data: <addonDir>/downloads.
func DownloadsDirFor(addonDir string) string { return filepath.Join(addonDir, "downloads") }

// ownershipHint tells users of the nonroot image how to fix a volume written
// by the root TypeScript image.
const ownershipHint = "the Go image runs as uid 65532 (nonroot); if this volume was created by the TypeScript image, run: docker run --rm -v <volume>:/addon busybox chown -R 65532:65532 /addon"

// CheckWritable reports whether the server can write to dir and to each of
// its subdirectories the server writes to that already exist (the database's
// directory and the downloads directory). Missing subdirectories are created
// later by the server; dir itself was checked for that.
func CheckWritable(dir string) error {
	for _, d := range []string{dir, ConfigDir(dir), DownloadsDirFor(dir)} {
		if d != dir {
			if _, err := os.Stat(d); os.IsNotExist(err) {
				continue
			}
		}
		if err := probeWrite(d); err != nil {
			return fmt.Errorf("directory %s is not writable by uid %d: %w; %s", d, os.Geteuid(), err, ownershipHint)
		}
	}
	return nil
}

// probeWrite creates and removes a temporary file in dir.
func probeWrite(dir string) error {
	f, err := os.CreateTemp(dir, ".write-check-*")
	if err != nil {
		return err
	}
	name := f.Name()
	closeErr := f.Close()
	if err := os.Remove(name); err != nil {
		return err
	}
	return closeErr
}
