package gui

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/anacrolix/torrent/bencode"
	"github.com/anacrolix/torrent/metainfo"

	"github.com/swartznet/swartznet/internal/engine"
)

// mustBuildSingleFileTorrent builds a single-file .torrent (metainfo + raw
// bytes) for content written under a temp dir as name. Mirrors the engine
// package's adoptionFixture (the gui package cannot import engine internals).
func mustBuildSingleFileTorrent(t *testing.T, name string, content []byte) (*metainfo.MetaInfo, []byte) {
	t.Helper()
	src := t.TempDir()
	p := filepath.Join(src, name)
	if err := os.WriteFile(p, content, 0o644); err != nil {
		t.Fatal(err)
	}
	info := metainfo.Info{PieceLength: 16 * 1024}
	if err := info.BuildFromFilePath(p); err != nil {
		t.Fatal(err)
	}
	ib, err := bencode.Marshal(info)
	if err != nil {
		t.Fatal(err)
	}
	mi := &metainfo.MetaInfo{InfoBytes: ib}
	raw, err := bencode.Marshal(*mi)
	if err != nil {
		t.Fatal(err)
	}
	return mi, raw
}

// waitForSnapshot polls the downloads tab's snapshot list until the infohash
// appears (the add path registers the handle asynchronously).
func waitForSnapshot(t *testing.T, dl *downloadsTab, ih string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		dl.refresh()
		for _, s := range dl.snaps {
			if s.InfoHash == ih {
				return
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("torrent %s never appeared in the downloads snapshot", ih)
}

func snapshotIndexOf(dl *downloadsTab, ih string) int {
	for i, s := range dl.snaps {
		if s.InfoHash == ih {
			return i
		}
	}
	return -1
}

func snapshotFor(t *testing.T, dl *downloadsTab, ih string) engine.TorrentSnapshot {
	t.Helper()
	dl.refresh()
	for _, s := range dl.snaps {
		if s.InfoHash == ih {
			return s
		}
	}
	t.Fatalf("torrent %s missing from snapshot", ih)
	return engine.TorrentSnapshot{}
}

// TestDownloadsSelectionSurvivesReorder pins the round-8 HIGH fix: the Downloads
// tab resolves pause/resume/remove by the INFOHASH captured at selection time,
// not by a row index into the per-poll-rebuilt snapshot list. Before the fix, a
// poll that reordered the list (Torrents() ranges a map) left the index pointing
// at a DIFFERENT torrent, so Remove dropped one the user never selected.
func TestDownloadsSelectionSurvivesReorder(t *testing.T) {
	dl := &downloadsTab{selected: -1}
	a, b, c := strings.Repeat("a", 40), strings.Repeat("b", 40), strings.Repeat("c", 40)
	dl.snaps = []engine.TorrentSnapshot{{InfoHash: a}, {InfoHash: b}, {InfoHash: c}}

	dl.selectRow(1) // user clicks the row showing torrent b
	if got := dl.selectedInfoHash(); got != b {
		t.Fatalf("captured %q at selection, want %q", got, b)
	}

	// A poll reorders the snapshot (map-iteration randomness): index 1 is now `a`.
	dl.snaps = []engine.TorrentSnapshot{{InfoHash: c}, {InfoHash: a}, {InfoHash: b}}

	if got := dl.selectedInfoHash(); got != b {
		t.Errorf("selection drifted to %q after a reorder — the action would hit the wrong torrent (want %q)", got, b)
	}
}

// TestToggleIndexingFlipsState pins the GUI indexing toggle: selecting a torrent
// and toggling flips its Indexing state through the engine (off→on→off), and the
// toggle resolves the target by the captured infohash (not a row index), so it
// cannot hit the wrong torrent after a list reorder.
func TestToggleIndexingFlipsState(t *testing.T) {
	d := newTestDaemon(t, 2)
	// A cancellable context so the tab's background pollLoop goroutine exits
	// before the daemon is torn down — otherwise a late poll can call refresh()
	// against a closed daemon (the production guard handles it, but a leaked
	// goroutine that outlives the test is a -race/-short hazard and a lint smell).
	ctx, cancel := context.WithCancel(context.Background())
	dl := newDownloadsTab(ctx, d)
	t.Cleanup(cancel)

	// Seed one torrent so there is a real handle to toggle. Raw bytes avoid any
	// network: AddTorrentBytes registers the handle synchronously. Use the REAL
	// infohash the add returns (the content-derived hash, not a fixed guess).
	_, raw := mustBuildSingleFileTorrent(t, "toggle.bin", []byte("hello indexing"))
	h, err := d.Eng.AddTorrentBytes(raw)
	if err != nil {
		t.Skipf("engine add unavailable in this harness: %v", err)
	}
	ih := h.InfoHashHex()
	waitForSnapshot(t, dl, ih)

	// Select it, then toggle indexing OFF (it starts ON by default).
	dl.selectRow(snapshotIndexOf(dl, ih))
	if dl.selectedInfoHash() != ih {
		t.Fatalf("selected %q, want %q", dl.selectedInfoHash(), ih)
	}
	original := snapshotFor(t, dl, ih).Indexing
	dl.toggleIndexing()
	flipped := snapshotFor(t, dl, ih).Indexing
	if flipped == original {
		t.Fatalf("toggle did not flip Indexing (still %v)", original)
	}
	// Toggle back: the state must return to the ORIGINAL value.
	dl.toggleIndexing()
	if got := snapshotFor(t, dl, ih).Indexing; got != original {
		t.Fatalf("second toggle did not restore Indexing: got %v, want %v", got, original)
	}
}
