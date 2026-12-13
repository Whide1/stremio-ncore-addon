package torrentengine

import "time"

// preloadInterval is how often a torrent's progress is checked against the
// preload thresholds.
const preloadInterval = 2 * time.Second

// watchPreload mirrors the TS preload listeners: once the torrent reaches
// PreloadTorrent the whole torrent is downloaded and watching stops;
// otherwise each file reaching PreloadFile is downloaded whole (once).
func (e *Engine) watchPreload(t *Torrent) {
	defer e.wg.Done()
	defer close(t.stopped)
	ticker := time.NewTicker(preloadInterval)
	defer ticker.Stop()
	selected := make(map[int]bool)
	for {
		if e.checkPreload(t, selected) {
			return
		}
		select {
		case <-ticker.C:
		case <-t.stop:
			return
		case <-e.closing:
			return
		case <-t.t.Closed():
			return
		}
	}
}

// checkPreload applies the thresholds once and reports whether the whole
// torrent is now downloading.
func (e *Engine) checkPreload(t *Torrent, selected map[int]bool) bool {
	if t.Progress() >= e.cfg.PreloadTorrent {
		t.t.DownloadAll()
		return true
	}
	for i, f := range t.files {
		if !selected[i] && f.Progress() >= e.cfg.PreloadFile {
			f.f.Download()
			selected[i] = true
		}
	}
	return false
}
