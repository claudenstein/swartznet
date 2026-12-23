package engine

import (
	"os"
	"path/filepath"
	"time"
)

// A finished download is renamed from "<name>.part" to its final name by the
// library, once. On Windows that rename fails while anything has the file open (an
// upload being read, an antivirus scan), and the file would keep the ".part" name
// until the next start.
const (
	partFileTries = 20
	partFileDelay = 500 * time.Millisecond
)

// finishPartFile gives a completed file under DataDir its final name if the
// library could not. Torrents stored elsewhere have no such ".part" and are left
// alone.
func (e *Engine) finishPartFile(h *Handle, fileIndex int) {
	info := h.T.Info()
	if info == nil || e.cfg.DataDir == "" {
		return
	}
	files := info.UpvertedFiles()
	if fileIndex < 0 || fileIndex >= len(files) {
		return
	}
	rel := filepath.Join(append([]string{info.BestName()}, files[fileIndex].BestPath()...)...)
	if !filepath.IsLocal(rel) {
		return
	}
	e.settleFile(h, filepath.Join(e.cfg.DataDir, rel), files[fileIndex].Length)
}

// settleFile waits until a completed file has its final name, renaming it if the
// library did not. It returns at once when there is no complete ".part" for it.
func (e *Engine) settleFile(h *Handle, final string, length int64) {
	for try := 1; ; try++ {
		if _, err := os.Lstat(final); err == nil {
			return
		}
		st, err := os.Lstat(final + ".part")
		if err != nil || !st.Mode().IsRegular() || st.Size() != length {
			return
		}
		if err = os.Rename(final+".part", final); err == nil {
			return
		}
		if try == partFileTries {
			e.log.Warn("engine.part_file_rename_err", "file", final, "err", err)
			return
		}
		select {
		case <-e.bgCtx.Done():
			return
		case <-h.removed:
			return
		case <-time.After(partFileDelay):
		}
	}
}
