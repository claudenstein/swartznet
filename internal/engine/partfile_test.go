package engine

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A completed file left as ".part" gets its final name; an unfinished one, or one
// whose final name is taken, is left alone.
func TestFinishPartFile(t *testing.T) {
	e, dir := seedEngine(t, time.Hour)
	body := strings.Repeat("part file body ", 100)
	mi := buildTextTorrent(t, filepath.Join(t.TempDir(), "content"), "late.txt", []byte(body))
	h, err := e.AddTorrentMetaInfo(mi)
	if err != nil {
		t.Fatal(err)
	}
	e.Close() // the library renames these files too while it verifies them
	final := filepath.Join(dir, "late.txt")
	write := func(p, s string) {
		t.Helper()
		if err := os.WriteFile(p, []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	read := func(p string) string { b, _ := os.ReadFile(p); return string(b) }

	write(final+".part", body[:10])
	e.finishPartFile(h, 0)
	if read(final) != "" {
		t.Fatal("an unfinished file was renamed")
	}
	write(final+".part", body)
	e.finishPartFile(h, 0)
	if read(final) != body || read(final+".part") != "" {
		t.Fatal("the finished file kept its .part name")
	}
	write(final+".part", strings.Repeat("x", len(body)))
	e.finishPartFile(h, 0)
	if read(final) != body {
		t.Fatal("an existing file was replaced")
	}
	e.finishPartFile(h, 5) // out of range: no panic
}
