package engine

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestCorruptSessionIsKeptNotOverwritten: a bad session.json used to be
// replaced by the next save, destroying the only copy of the torrent list.
func TestCorruptSessionIsKeptNotOverwritten(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "session.json")
	garbage := []byte(`{"version":1,"torrents":[{"infohash":"aaaa`) // truncated write
	if err := os.WriteFile(path, garbage, 0o644); err != nil {
		t.Fatal(err)
	}
	s, err := loadSession(dir)
	if err == nil {
		t.Fatal("corrupt session must report an error")
	}
	if s == nil {
		t.Fatal("session must still be usable")
	}
	if err := s.update(strings.Repeat("b", 40), func(e *sessionEntry) {}); err != nil {
		t.Fatal(err)
	}
	matches, _ := filepath.Glob(path + ".corrupt-*")
	if len(matches) != 1 {
		t.Fatalf("want one .corrupt backup, got %v", matches)
	}
	got, err := os.ReadFile(matches[0])
	if err != nil || string(got) != string(garbage) {
		t.Fatalf("backup bytes = %q, err %v; want the original", got, err)
	}
}

// TestEmptySessionIsReported: a zero-length manifest (crash between create and
// write) used to pass as a normal empty session with no warning.
func TestEmptySessionIsReported(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "session.json"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	s, err := loadSession(dir)
	if err == nil || s == nil {
		t.Fatalf("empty file: session=%v err=%v, want a warning error and a usable session", s, err)
	}
}

// TestRestoreFallsBackToMagnetWhenCopyMissing: a magnet entry whose torrents/
// copy is gone must still restore from its magnet link, and file entries keep
// failing (they have no other source).
func TestRestoreFallsBackToMagnetWhenCopyMissing(t *testing.T) {
	e := testEngine(t)
	ih := strings.Repeat("c", 40)
	ent := sessionEntry{
		InfoHash:    ih,
		AddedVia:    "magnet",
		MagnetURI:   "magnet:?xt=urn:btih:" + ih,
		TorrentFile: ih + ".torrent", // not on disk
		Indexing:    true,
	}
	if err := e.restoreEntry(ent); err != nil {
		t.Fatalf("magnet entry with a missing copy must restore: %v", err)
	}
	if !e.hasHandle(mustHash(t, ih)) {
		t.Fatal("no handle registered after fallback")
	}

	ih2 := strings.Repeat("d", 40)
	bad := sessionEntry{InfoHash: ih2, AddedVia: "file", TorrentFile: ih2 + ".torrent"}
	if err := e.restoreEntry(bad); err == nil {
		t.Fatal("a file entry with a missing copy must keep failing")
	}

	// Garbage copy, infohash-only entry: also falls back.
	ih3 := strings.Repeat("e", 40)
	if err := os.WriteFile(filepath.Join(e.sess.torrentsDir, ih3+".torrent"), []byte("garbage"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := e.restoreEntry(sessionEntry{InfoHash: ih3, AddedVia: "infohash", TorrentFile: ih3 + ".torrent"}); err != nil {
		t.Fatalf("infohash entry with a garbage copy must restore: %v", err)
	}
}

func mustHash(t *testing.T, hexStr string) [20]byte {
	t.Helper()
	var out [20]byte
	for i := 0; i < 20; i++ {
		var b byte
		for _, c := range hexStr[2*i : 2*i+2] {
			b <<= 4
			switch {
			case c >= '0' && c <= '9':
				b |= byte(c - '0')
			default:
				b |= byte(c-'a') + 10
			}
		}
		out[i] = b
	}
	return out
}

// TestMagnetSessionHealsLostCopy: after a restore fell back to the magnet
// because the torrents/ copy was gone, the entry still NAMES that copy. The
// metadata upgrade must notice the file is missing and write it again, or the
// node depends on live peers for the metadata on every restart.
func TestMagnetSessionHealsLostCopy(t *testing.T) {
	e := testEngine(t)
	mi, _ := multiTorrent(t, "healme", false)
	h := addMeta(t, e, mi)
	ih := h.InfoHashHex()
	name := ih + ".torrent"
	if _, err := e.sess.updateExisting(ih, func(ent *sessionEntry) {
		ent.AddedVia = "magnet"
		ent.MagnetURI = "magnet:?xt=urn:btih:" + ih
		ent.TorrentFile = name
	}); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(e.sess.torrentsDir, name)
	_ = os.Remove(path)

	e.upgradeMagnetSession(h)

	if _, err := os.Stat(path); err != nil {
		t.Fatalf("lost torrents/ copy was not rewritten: %v", err)
	}
}
