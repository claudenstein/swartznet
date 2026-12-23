package engine

import (
	"testing"
	"time"
)

// TestPartialSelectionReleasesQueueSlot: a torrent whose ticked files are all
// finished (others deselected) used to keep its slot forever and show
// "downloading", starving the queue. Two in-process engines move real bytes.
func TestPartialSelectionReleasesQueueSlot(t *testing.T) {
	seed, _ := seedEngine(t, time.Hour)
	mi, root := multiTorrent(t, "partial", false)
	if _, err := seed.AddTorrentMetaInfoSeedFrom(mi, root); err != nil {
		t.Fatal(err)
	}

	leech := testEngine(t)
	leech.SetMaxActiveDownloads(1)
	h := addMeta(t, leech, mi)
	// Deselect file 1 BEFORE the slot is taken; the selection is stored.
	if err := leech.SetFilePriority(h.InfoHashHex(), 1, "none"); err != nil {
		t.Fatal(err)
	}
	leech.queueOrActivate(h)

	miQ, _ := multiTorrent(t, "waiting", false)
	hq := addMeta(t, leech, miQ)
	leech.queueOrActivate(hq)
	if !hq.isQueued() {
		t.Fatal("setup: second torrent should be queued behind the full cap")
	}

	ih := h.T.InfoHash()
	if _, err := seed.AddTrustedPeerEngine(ih, leech); err != nil {
		t.Fatal(err)
	}
	if _, err := leech.AddTrustedPeerEngine(ih, seed); err != nil {
		t.Fatal(err)
	}

	eventually(t, 30*time.Second, "file 0 complete", func() bool {
		f := h.T.Files()[0]
		return f.BytesCompleted() == f.Length()
	})
	if h.T.Files()[1].BytesCompleted() != 0 {
		t.Fatal("deselected file was downloaded")
	}
	eventually(t, 10*time.Second, "queued torrent promoted", func() bool { return !hq.isQueued() })
	if h.isActive() {
		t.Error("a torrent with every selected file done still holds a slot")
	}
	if st := h.snapshot().Status; st == "downloading" {
		t.Errorf("status = %q, want seeding/complete", st)
	}
}
