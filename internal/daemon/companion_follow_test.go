package daemon

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/swartznet/swartznet/internal/companion"
	"github.com/swartznet/swartznet/internal/indexer"
)

func discardLog() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

// stubGetter satisfies companion.PointerGetter (the worker never syncs in this
// test, but NewSubscriber validates the ports are non-nil).
type stubGetter struct{}

func (stubGetter) GetInfohashPointer(_ context.Context, _ [32]byte, _ []byte) ([20]byte, error) {
	return [20]byte{}, nil
}

// stubFetcher satisfies companion.CompanionFetcher.
type stubFetcher struct{}

func (stubFetcher) FetchCompanionTorrent(_ context.Context, _ [20]byte) (string, error) {
	return "", nil
}

// stubIngester satisfies companion.Ingester.
type stubIngester struct{}

func (stubIngester) IndexTorrent(_ indexer.TorrentDoc) error { return nil }
func (stubIngester) IndexContent(_ indexer.ContentDoc) error { return nil }

// newTestWorker builds a SubscriberWorker over no-op ports so persistFollows /
// LoadFollowFile can be exercised without a live DHT or network.
func newTestWorker(t *testing.T) *companion.SubscriberWorker {
	t.Helper()
	sub, err := companion.NewSubscriber(stubGetter{}, stubFetcher{}, stubIngester{}, companion.DefaultSubscriberOptions(), discardLog())
	if err != nil {
		t.Fatal(err)
	}
	w, err := companion.NewSubscriberWorker(sub)
	if err != nil {
		t.Fatal(err)
	}
	return w
}

// TestFollowFileSizeSymmetry pins the compact-marshal write/read symmetry the
// persistFollows comment defends against: a LARGE-but-valid follow set (10k
// follows with long labels, the documented capacity target) written by
// persistFollows must re-load WHOLESALE via LoadFollowFile — never exceed the
// read cap and be dropped. Pretty-printing once doubled the on-disk size and
// pushed a valid set over the cap; compact marshalling keeps it under.
func TestFollowFileSizeSymmetry(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "follows.json")
	w := newTestWorker(t)

	// 10k follows with long labels — the documented ~10k-follows target.
	const n = 10_000
	label := strings.Repeat("L", 64)
	for i := 0; i < n; i++ {
		var pub [32]byte
		b := []byte(fmt.Sprintf("follow-%05d", i))
		copy(pub[:], b)
		w.Follow(pub, label)
	}

	a := newCompanionAdapter(nil, w, path)
	if err := a.persistFollows(); err != nil {
		t.Fatalf("persistFollows: %v", err)
	}

	// Reload into a fresh worker and confirm EVERY follow survived.
	w2 := newTestWorker(t)
	count, err := LoadFollowFile(w2, path, discardLog())
	if err != nil {
		t.Fatalf("LoadFollowFile: %v", err)
	}
	if count != n {
		t.Fatalf("reloaded %d follows, want %d (follow set dropped wholesale — write/read size asymmetry)", count, n)
	}
	got := w2.Following()
	if len(got) != n {
		t.Fatalf("worker holds %d follows after reload, want %d", len(got), n)
	}
	// Spot-check a label round-tripped intact.
	var probe [32]byte
	copy(probe[:], []byte("follow-00000"))
	if got[probe] != label {
		t.Fatalf("label round-trip = %q, want %q", got[probe], label)
	}
}

// TestFollowFileBadEntrySkipped pins the per-entry tolerance: one malformed row
// (non-32-byte pubkey) is warned and skipped without stranding the rest.
func TestFollowFileBadEntrySkipped(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "follows.json")
	// Hand-write a file with one good and one bad (too-short) pubkey.
	good := strings.Repeat("ab", 32) // 64 hex chars = 32 bytes
	body := "[{\"pubkey\":\"" + good + "\",\"label\":\"ok\"},{\"pubkey\":\"deadbeef\",\"label\":\"bad\"}]"
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	w := newTestWorker(t)
	count, err := LoadFollowFile(w, path, discardLog())
	if err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("loaded %d follows, want 1 (bad row must be skipped, good row kept)", count)
	}
}
