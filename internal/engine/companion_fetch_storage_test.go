package engine

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/anacrolix/torrent/bencode"
	"github.com/anacrolix/torrent/metainfo"
)

// TestCompanionFetchCannotOverwriteNodeFiles: the companion file name comes from
// an attacker-controlled info dict. Fetched into DataDir it would replace
// session.json (the node's torrent list) or a user's download of that name.
// The fetch must land in its own directory.
func TestCompanionFetchCannotOverwriteNodeFiles(t *testing.T) {
	seed := testEngine(t)
	src := filepath.Join(t.TempDir(), "session.json")
	payload := bytes.Repeat([]byte("X"), 40000)
	if err := os.WriteFile(src, payload, 0o644); err != nil {
		t.Fatal(err)
	}
	info := metainfo.Info{PieceLength: 16 * 1024}
	if err := info.BuildFromFilePath(src); err != nil {
		t.Fatal(err)
	}
	mi := &metainfo.MetaInfo{InfoBytes: bencode.MustMarshal(info)}
	if err := seed.SeedMetaInfo(mi, src); err != nil {
		t.Fatal(err)
	}

	victim := testEngine(t)
	node := filepath.Join(victim.cfg.DataDir, "session.json")
	original := bytes.Repeat([]byte("S"), 261)
	if err := os.WriteFile(node, original, 0o644); err != nil {
		t.Fatal(err)
	}

	ih := mi.HashInfoBytes()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	type res struct {
		path string
		err  error
	}
	out := make(chan res, 1)
	go func() {
		p, err := victim.FetchCompanionTorrent(ctx, ih)
		out <- res{p, err}
	}()
	// The fetch creates its handle itself; wire the seed in once it exists.
	eventually(t, 10*time.Second, "fetch handle", func() bool {
		_, err := victim.AddTrustedPeerEngine(ih, seed)
		return err == nil
	})
	r := <-out
	if r.err != nil {
		t.Fatal(r.err)
	}
	got, err := os.ReadFile(node)
	if err != nil || !bytes.Equal(got, original) {
		t.Fatalf("session.json was overwritten by a companion fetch (len %d, err %v)", len(got), err)
	}
	if filepath.Dir(r.path) == victim.cfg.DataDir {
		t.Fatalf("fetched file landed in DataDir: %s", r.path)
	}
	fetched, err := os.ReadFile(r.path)
	if err != nil || !bytes.Equal(fetched, payload) {
		t.Fatalf("fetched file at %s unreadable or wrong (len %d, err %v)", r.path, len(fetched), err)
	}
}

func TestUnsafeCompanionNames(t *testing.T) {
	for name, unsafe := range map[string]bool{
		"": true, ".": true, "..": true, "a/b": true, `a\b`: true,
		".torrent.bolt.db": true, ".hidden": true,
		"swartznet-content-index-v1.json.gz": false,
	} {
		if got := unsafeCompanionName(name); got != unsafe {
			t.Errorf("unsafeCompanionName(%q) = %v, want %v", name, got, unsafe)
		}
	}
}
