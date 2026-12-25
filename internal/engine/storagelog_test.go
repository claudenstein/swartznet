package engine

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/swartznet/swartznet/internal/config"
)

func TestStorageLoggerDropsOnlyTheFalseAlarm(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "done"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	const flush = "error flushing file before promotion"
	missing := &fs.PathError{Op: "open", Path: "x", Err: fs.ErrNotExist}
	for name, tc := range map[string]struct {
		msg, file string
		err       error
		shown     bool
	}{
		"already in place":  {flush, "done.part", missing, false},
		"file is gone":      {flush, "gone.part", missing, true},
		"disk error":        {flush, "done.part", errors.New("input/output error"), true},
		"no .part name":     {flush, "done", missing, true},
		"some other notice": {"file has unexpected size", "done.part", missing, true},
	} {
		t.Run(name, func(t *testing.T) {
			var out bytes.Buffer
			log := storageLogger(slog.New(slog.NewTextHandler(&out, nil)))
			for _, l := range []*slog.Logger{log, log.With("a", 1), log.WithGroup("g")} {
				out.Reset()
				l.Warn(tc.msg, "file", filepath.Join(dir, tc.file), "err", tc.err)
				if (out.Len() > 0) != tc.shown {
					t.Fatalf("logged %q, want shown = %v", out.String(), tc.shown)
				}
			}
		})
	}
}

type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// Seeding a file that is already in place must not warn about its ".part".
func TestSeedingLogsNoFlushWarning(t *testing.T) {
	var out lockedBuffer
	// Not config.Default(): its other paths are the user's own files.
	cfg := config.Config{
		DataDir:    t.TempDir(),
		ListenHost: "127.0.0.1",
		DisableDHT: true, DisablePortForwarding: true, DisableIPv6: true,
	}
	e, err := New(context.Background(), cfg, slog.New(slog.NewTextHandler(&out, nil)))
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()

	src := filepath.Join(t.TempDir(), "file.bin")
	if err := os.WriteFile(src, bytes.Repeat([]byte("x"), 100_000), 0o600); err != nil {
		t.Fatal(err)
	}
	mi, err := CreateTorrent(CreateTorrentOptions{Root: src})
	if err != nil {
		t.Fatal(err)
	}
	h, err := e.AddTorrentMetaInfoSeedFrom(mi, src)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-h.T.Complete().On():
	case <-time.After(20 * time.Second):
		t.Fatal("not verified in time")
	}
	if err := e.Close(); err != nil {
		t.Fatal(err)
	}
	if s := out.String(); strings.Contains(s, "flushing") {
		t.Fatalf("false alarm logged:\n%s", s)
	}
}
