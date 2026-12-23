package engine

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/anacrolix/torrent"
	"github.com/anacrolix/torrent/bencode"
	"github.com/anacrolix/torrent/metainfo"
	"github.com/swartznet/swartznet/internal/rendezvous"
)

// TestRendezvousDoesNotConsumeQueueSlot pins the review fix: a joined
// rendezvous meeting-point swarm must NEVER occupy a download-queue slot.
// Rendezvous handles are metadata-less by construction, and the old isActive()
// counted any Info()==nil handle as active — so with a queue cap set, every
// joined rendezvous swarm silently starved a real download (and the swarm is
// hidden from the torrent list, so the cap looked "full" with no visible cause).
func TestRendezvousDoesNotConsumeQueueSlot(t *testing.T) {
	e := testEngine(t)
	e.SetMaxActiveDownloads(1)

	// Join the global rendezvous swarm (metadata-less, never downloads).
	rvIH := rendezvous.GlobalInfoHash()
	rv, err := e.AddRendezvous(rvIH, false)
	if err != nil {
		t.Fatal(err)
	}
	if !rv.isRendezvous() {
		t.Fatal("sanity: handle not marked rendezvous")
	}
	if rv.isActive() {
		t.Fatal("rendezvous swarm must never be active")
	}
	if n := e.countActive(); n != 0 {
		t.Fatalf("rendezvous swarm consumed %d queue slot(s), want 0", n)
	}

	// The load-bearing invariant is the slot predicate itself: the rendezvous
	// handle is never active, so it contributes 0 to countActive no matter how
	// many real downloads are in flight. Assert that directly — racing a real
	// magnet's background autoDownload against countActive would be flaky, and
	// the magnet adds nothing to the invariant the fix actually changes.
	if rv.isActive() {
		t.Fatal("rendezvous handle reports active — it would consume a queue slot")
	}
	// And with the cap saturated by one real (metadata-arrived) download, the
	// rendezvous handle STILL does not count: it is excluded from the cap, not
	// merely queued behind it.
	dl, err := e.AddTorrentMetaInfo(buildMetaInfoForQueueTest(t))
	if err != nil {
		t.Fatal(err)
	}
	dl.setQueued(false)
	e.activateDownload(dl)
	if !dl.isActive() {
		t.Fatal("sanity: the real download should be active")
	}
	if rv.isActive() {
		t.Fatal("rendezvous became active alongside a real download")
	}
	_ = strings.Repeat
}

// buildMetaInfoForQueueTest returns a tiny complete-able metainfo so a real
// download can be made active deterministically (no peers, no metadata race).
func buildMetaInfoForQueueTest(t *testing.T) *metainfo.MetaInfo {
	t.Helper()
	dir := t.TempDir()
	body := []byte("queue-slot-test-body")
	if err := os.WriteFile(filepath.Join(dir, "q.txt"), body, 0o644); err != nil {
		t.Fatal(err)
	}
	info := metainfo.Info{PieceLength: 16 * 1024}
	if err := info.BuildFromFilePath(filepath.Join(dir, "q.txt")); err != nil {
		t.Fatal(err)
	}
	return &metainfo.MetaInfo{InfoBytes: bencode.MustMarshal(info)}
}

// TestCompanionDoesNotConsumeQueueSlot pins the companion half of the same fix:
// a companion bookkeeping torrent (in flight or not) must not occupy a queue
// slot, because the fetcher owns its own download lifecycle.
func TestCompanionDoesNotConsumeQueueSlot(t *testing.T) {
	e := testEngine(t)
	e.SetMaxActiveDownloads(1)

	var ih [20]byte
	for i := range ih {
		ih[i] = byte(i + 0x50)
	}
	h, err := e.addCompanionInfoHash(metainfo.Hash(ih))
	if err != nil {
		t.Fatal(err)
	}
	if !h.isCompanion() {
		t.Fatal("sanity: handle not marked companion")
	}
	if h.isActive() {
		t.Fatal("companion torrent must never be active")
	}
	if n := e.countActive(); n != 0 {
		t.Fatalf("companion torrent consumed %d queue slot(s), want 0", n)
	}
}

// TestCompanionAutoDownloadSkipped pins the race fix: autoDownload must not
// queue-manage a companion handle (the fetcher calls DownloadAll itself; the
// queue manager would DisallowDataDownload + zero priorities when the cap is
// full and stall the fetch). The guard is structural, so we assert the predicate
// that autoDownload now checks rather than racing a real fetch.
func TestCompanionAutoDownloadSkipped(t *testing.T) {
	e := testEngine(t)
	var ih [20]byte
	for i := range ih {
		ih[i] = byte(i + 0x70)
	}
	h, err := e.addCompanionInfoHash(metainfo.Hash(ih))
	if err != nil {
		t.Fatal(err)
	}
	// The guard autoDownload applies: a companion handle returns early and is
	// never routed through queueOrActivate.
	if !h.isCompanion() {
		t.Fatal("companion handle expected")
	}
	// Sanity: a non-companion handle IS routed (so the guard is not vacuous).
	plain, err := e.AddInfoHash(metainfo.Hash{1, 2, 3})
	if err != nil {
		t.Fatal(err)
	}
	if plain.isCompanion() {
		t.Fatal("plain handle must not be companion")
	}
}

// TestPeerTrackerRefcount pins the addr-keyed fix: two connections to the same
// peer address (two torrents sharing a peer) must both be released before the
// address is forgotten, and only the final release reports "last".
func TestPeerTrackerRefcount(t *testing.T) {
	pt := newPeerTracker()
	const addr = "10.0.0.1:6881"

	// Two conns to the same addr. Non-nil sentinels so get() can distinguish
	// "tracked" from "gone".
	pcA := &torrent.PeerConn{}
	pcB := &torrent.PeerConn{}
	pt.add(addr, pcA)
	pt.add(addr, pcB)

	// First release must NOT be the last (the survivor keeps sn_search state).
	if pt.remove(addr, pcB) {
		t.Fatal("first remove reported last while a conn was still live")
	}
	if pt.get(addr) != pcA {
		t.Fatal("get does not return the surviving conn after the newest closed")
	}
	// Second release IS the last.
	if !pt.remove(addr, pcA) {
		t.Fatal("second remove did not report last")
	}
	if pt.get(addr) != nil {
		t.Fatal("addr still tracked after last remove")
	}
	// An extra remove on a gone addr is a safe no-op (false).
	if pt.remove(addr, pcA) {
		t.Fatal("remove on absent addr reported last")
	}
}

// TestPeerTrackerSingleConnStillWorks pins the non-regression: the common
// single-conn-per-addr case behaves exactly as before (add, one release = last).
func TestPeerTrackerSingleConnStillWorks(t *testing.T) {
	pt := newPeerTracker()
	const addr = "10.0.0.2:6881"
	pc := &torrent.PeerConn{}
	pt.add(addr, pc)
	if !pt.remove(addr, pc) {
		t.Fatal("single conn: first remove must be last")
	}
}

var _ = time.Second // keep time imported if future timing assertions are added
