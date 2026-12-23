package engine

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The storage must not keep content files open or mapped: see internal/classicio.
func TestFilesClosedWithEngine(t *testing.T) {
	e, dir := seedEngine(t, time.Hour)
	content := filepath.Join(dir, "content")
	mi := buildTextTorrent(t, content, "held.txt", []byte(strings.Repeat("hello ", 20000)))
	h, err := e.AddTorrentMetaInfoSeedFrom(mi, filepath.Join(content, "held.txt"))
	if err != nil {
		t.Fatal(err)
	}
	eventually(t, 10*time.Second, "complete", func() bool { return h.T.BytesMissing() == 0 })
	r := h.T.NewReader()
	if _, err := r.Read(make([]byte, 100)); err != nil {
		t.Fatal(err)
	}
	r.Close()
	e.Close()
	var held []string
	fds, _ := os.ReadDir("/proc/self/fd")
	for _, fd := range fds {
		if l, err := os.Readlink("/proc/self/fd/" + fd.Name()); err == nil && strings.HasPrefix(l, content) {
			held = append(held, "open "+l)
		}
	}
	maps, err := os.ReadFile("/proc/self/maps")
	if err != nil {
		t.Skip("no /proc")
	}
	if strings.Contains(string(maps), content) {
		held = append(held, "mapped")
	}
	if len(held) > 0 {
		t.Fatalf("content still held after Close: %v", held)
	}
}
