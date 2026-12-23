package engine

import (
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/anacrolix/torrent/bencode"
	"github.com/anacrolix/torrent/metainfo"

	"github.com/swartznet/swartznet/internal/config"
)

// multiTorrent builds a real multi-file torrent (two 64 KiB files, 32 KiB
// pieces, so each file owns whole pieces) from content under root and returns
// its metainfo plus the hashed content root. Nothing is added to an engine, so
// an engine that adds it has every piece pending.
func multiTorrent(t *testing.T, name string, private bool) (*metainfo.MetaInfo, string) {
	t.Helper()
	root := filepath.Join(t.TempDir(), name)
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	for i, fn := range []string{"a.bin", "b.bin"} {
		b := make([]byte, 64*1024)
		for j := range b {
			b[j] = byte(j*7 + i + len(name))
		}
		if err := os.WriteFile(filepath.Join(root, fn), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	info := metainfo.Info{PieceLength: 32 * 1024}
	if private {
		p := true
		info.Private = &p
	}
	if err := info.BuildFromFilePath(root); err != nil {
		t.Fatal(err)
	}
	return &metainfo.MetaInfo{InfoBytes: bencode.MustMarshal(info)}, root
}

// dataEngine is an offline engine with a persistent DataDir (session on disk).
func dataEngine(t *testing.T, dataDir string) *Engine {
	t.Helper()
	cfg := config.Config{
		DataDir:               dataDir,
		ListenPort:            0,
		DisableDHT:            true,
		DisablePortForwarding: true,
		Seed:                  true,
	}
	e, err := New(context.Background(), cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = e.Close() })
	return e
}

// eventually polls cond until it holds or d elapses; the states waited for are
// produced by background goroutines the engine owns, so there is no channel to
// block on.
func eventually(t *testing.T, d time.Duration, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(d)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

// addMeta adds mi with metadata known and waits for the metadata gate, so file
// operations on the handle are valid.
func addMeta(t *testing.T, e *Engine, mi *metainfo.MetaInfo) *Handle {
	t.Helper()
	h, err := e.AddTorrentMetaInfo(mi)
	if err != nil {
		t.Fatal(err)
	}
	<-h.T.GotInfo()
	return h
}

func prioLabels(t *testing.T, e *Engine, h *Handle) []string {
	t.Helper()
	files, err := e.TorrentFiles(h.InfoHashHex())
	if err != nil {
		t.Fatal(err)
	}
	out := make([]string, len(files))
	for i, f := range files {
		out[i] = f.Priority
	}
	return out
}
