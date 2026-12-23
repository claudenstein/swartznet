package engine

import (
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/anacrolix/torrent"
)

// twoQueued returns an engine with cap 1 holding A (active) and B (queued).
func twoQueued(t *testing.T) (e *Engine, a, b *Handle) {
	t.Helper()
	e = testEngine(t)
	e.SetMaxActiveDownloads(1)
	miA, _ := multiTorrent(t, "qa", false)
	miB, _ := multiTorrent(t, "qb", false)
	a = addMeta(t, e, miA)
	e.queueOrActivate(a)
	b = addMeta(t, e, miB)
	e.queueOrActivate(b)
	if a.isQueued() || !b.isQueued() {
		t.Fatalf("setup: A queued=%v B queued=%v, want false/true", a.isQueued(), b.isQueued())
	}
	return e, a, b
}

// TestResumeOverFullCapQueuesWithoutPanic: resuming a paused torrent that
// holds Normal priorities while the cap is full used to panic in anacrolix
// (DisallowDataDownload ran before the priorities were zeroed) on an
// unrecovered goroutine. It must end up queued, not crash the process.
func TestResumeOverFullCapQueuesWithoutPanic(t *testing.T) {
	e, a, b := twoQueued(t)
	if err := e.PauseTorrent(a.InfoHashHex()); err != nil {
		t.Fatal(err)
	}
	// Pause promotes B asynchronously; wait for it so the cap is full again.
	eventually(t, 10*time.Second, "B promoted", func() bool { return !b.isQueued() })
	if err := e.ResumeTorrent(a.InfoHashHex()); err != nil {
		t.Fatal(err)
	}
	eventually(t, 10*time.Second, "A queued behind B", func() bool { return a.isQueued() })
	if b.isQueued() {
		t.Fatal("B must keep the slot")
	}
	for i, f := range a.T.Files() {
		if f.Priority() != torrent.PiecePriorityNone {
			t.Errorf("queued file %d keeps priority %v: it would download outside the cap", i, f.Priority())
		}
	}
}

// TestResumeDoesNotCountItselfAgainstCap: with cap=1 and a sole torrent, a
// pause+resume used to queue the torrent behind ITSELF and strand it.
func TestResumeDoesNotCountItselfAgainstCap(t *testing.T) {
	e := testEngine(t)
	e.SetMaxActiveDownloads(1)
	mi, _ := multiTorrent(t, "solo", false)
	h := addMeta(t, e, mi)
	e.queueOrActivate(h)
	if err := e.PauseTorrent(h.InfoHashHex()); err != nil {
		t.Fatal(err)
	}
	if err := e.ResumeTorrent(h.InfoHashHex()); err != nil {
		t.Fatal(err)
	}
	eventually(t, 10*time.Second, "resumed torrent active", func() bool {
		return !h.isQueued() && h.isActive()
	})
	for i, f := range h.T.Files() {
		if f.Priority() != torrent.PiecePriorityNormal {
			t.Errorf("file %d priority = %v, want normal", i, f.Priority())
		}
	}
}

// TestSetFilePriorityWhilePausedOrQueuedDoesNotHang: anacrolix panics inside
// SetPriority when data download is disallowed and leaves its client lock
// held, so the node hangs. The selection must be stored and applied on resume.
func TestSetFilePriorityWhilePausedOrQueuedDoesNotHang(t *testing.T) {
	e, a, b := twoQueued(t)
	done := make(chan error, 1)
	go func() {
		if err := e.PauseTorrent(a.InfoHashHex()); err != nil {
			done <- err
			return
		}
		for _, h := range []*Handle{a, b} { // paused, then (still) queued
			for i := 0; i < 2; i++ {
				if err := e.SetFilePriority(h.InfoHashHex(), i, "none"); err != nil {
					done <- err
					return
				}
			}
		}
		done <- nil
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("SetFilePriority on a paused/queued torrent hung")
	}
	if got := prioLabels(t, e, a); !reflect.DeepEqual(got, []string{"none", "none"}) {
		t.Errorf("paused torrent shows %v, want its selection [none none]", got)
	}
}

// TestFileSelectionSurvivesPauseResumeAndQueue: the user's none/high choices
// are kept on the handle; pause, resume, queue and promotion only gate them.
func TestFileSelectionSurvivesPauseResumeAndQueue(t *testing.T) {
	e := testEngine(t)
	mi, _ := multiTorrent(t, "sel", false)
	h := addMeta(t, e, mi)
	e.queueOrActivate(h)
	ih := h.InfoHashHex()
	if err := e.SetFilePriority(ih, 0, "high"); err != nil {
		t.Fatal(err)
	}
	if err := e.SetFilePriority(ih, 1, "none"); err != nil {
		t.Fatal(err)
	}
	want := []string{"high", "none"}

	if err := e.PauseTorrent(ih); err != nil {
		t.Fatal(err)
	}
	if got := prioLabels(t, e, h); !reflect.DeepEqual(got, want) {
		t.Fatalf("while paused: %v, want %v", got, want)
	}
	if err := e.ResumeTorrent(ih); err != nil {
		t.Fatal(err)
	}
	eventually(t, 10*time.Second, "resume applied", func() bool {
		return h.T.Files()[0].Priority() == torrent.PiecePriorityHigh
	})
	if got := prioLabels(t, e, h); !reflect.DeepEqual(got, want) {
		t.Fatalf("after resume: %v, want %v", got, want)
	}
	if h.T.Files()[1].Priority() != torrent.PiecePriorityNone {
		t.Fatal("deselected file was re-enabled on resume")
	}

	// Queue then promote: the selection must come back too.
	e.SetMaxActiveDownloads(1)
	mi2, _ := multiTorrent(t, "sel2", false)
	h2 := addMeta(t, e, mi2)
	e.queueOrActivate(h2)
	if !h2.isQueued() {
		t.Fatal("setup: second torrent should be queued")
	}
	if err := e.SetFilePriority(h2.InfoHashHex(), 1, "none"); err != nil {
		t.Fatal(err)
	}
	e.SetMaxActiveDownloads(0) // promotes
	if h2.isQueued() {
		t.Fatal("setup: not promoted")
	}
	if got := prioLabels(t, e, h2); !reflect.DeepEqual(got, []string{"normal", "none"}) {
		t.Fatalf("after promote: %v", got)
	}
	if h2.T.Files()[1].Priority() != torrent.PiecePriorityNone {
		t.Fatal("promotion re-enabled a deselected file")
	}
}

// TestFileSelectionSurvivesRestart: the selection is persisted in session.json.
func TestFileSelectionSurvivesRestart(t *testing.T) {
	dataDir := filepath.Join(t.TempDir(), "data")
	e1 := dataEngine(t, dataDir)
	mi, _ := multiTorrent(t, "restart", false)
	h := addMeta(t, e1, mi)
	ih := h.InfoHashHex()
	if err := e1.SetFilePriority(ih, 0, "high"); err != nil {
		t.Fatal(err)
	}
	if err := e1.SetFilePriority(ih, 1, "none"); err != nil {
		t.Fatal(err)
	}
	if err := e1.Close(); err != nil {
		t.Fatal(err)
	}

	e2 := dataEngine(t, dataDir)
	if err := e2.RestoreSession(); err != nil {
		t.Fatal(err)
	}
	h2, err := e2.handleByHex(ih)
	if err != nil {
		t.Fatal(err)
	}
	<-h2.T.GotInfo()
	eventually(t, 10*time.Second, "restored selection applied", func() bool {
		return h2.T.Files()[0].Priority() == torrent.PiecePriorityHigh
	})
	if got := prioLabels(t, e2, h2); !reflect.DeepEqual(got, []string{"high", "none"}) {
		t.Fatalf("after restart: %v", got)
	}
	if h2.T.Files()[1].Priority() != torrent.PiecePriorityNone {
		t.Fatal("deselected file came back after restart")
	}
}

// TestPriorityEncodingRoundTrip pins the compact manifest form.
func TestPriorityEncodingRoundTrip(t *testing.T) {
	h := &Handle{}
	if got := h.encodePriorities(); got != "" {
		t.Fatalf("empty selection encodes %q", got)
	}
	h.setDesiredPriority(2, torrent.PiecePriorityNone)
	h.setDesiredPriority(0, torrent.PiecePriorityHigh)
	if got := h.encodePriorities(); got != "hnx" {
		t.Fatalf("encode = %q, want hnx", got)
	}
	back := decodePriorities("hnx")
	if len(back) != 2 || back[0] != torrent.PiecePriorityHigh || back[2] != torrent.PiecePriorityNone {
		t.Fatalf("decode = %v", back)
	}
	h.setDesiredPriority(2, torrent.PiecePriorityNormal)
	h.setDesiredPriority(0, torrent.PiecePriorityNormal)
	if got := h.encodePriorities(); got != "" {
		t.Fatalf("cleared selection encodes %q", got)
	}
}

// TestCompanionHandleIsOutsideTheQueue: a companion bookkeeping torrent must
// neither occupy a queue slot nor be gated by the queue (autoDownload zeroing
// the priorities a companion fetch just set).
func TestCompanionHandleIsOutsideTheQueue(t *testing.T) {
	e := testEngine(t)
	e.SetMaxActiveDownloads(1)
	miX, _ := multiTorrent(t, "compx", false)
	x := addMeta(t, e, miX)
	e.queueOrActivate(x) // the cap is now full
	mi, _ := multiTorrent(t, "comp", false)
	e.mu.Lock()
	spec, err := torrent.TorrentSpecFromMetaInfoErr(mi)
	if err != nil {
		e.mu.Unlock()
		t.Fatal(err)
	}
	t0, _, err := e.client.AddTorrentSpec(spec)
	if err != nil {
		e.mu.Unlock()
		t.Fatal(err)
	}
	h, _ := e.registerLockedCompanion(t0)
	e.mu.Unlock()
	<-h.T.GotInfo()
	h.T.Files()[0].SetPriority(torrent.PiecePriorityNormal)
	e.autoDownload(h) // synchronous: must return without queueing/zeroing
	if h.isQueued() {
		t.Fatal("companion handle was queued")
	}
	if h.T.Files()[0].Priority() != torrent.PiecePriorityNormal {
		t.Fatal("autoDownload zeroed a companion handle's priorities")
	}
	if h.isActive() {
		t.Fatal("companion handle consumes a queue slot")
	}
}

// TestReactivatingAnActiveTorrentKeepsItsSlot: a handle deciding whether it fits
// must not count itself, or re-running activation on the sole active torrent
// would queue it behind itself.
func TestReactivatingAnActiveTorrentKeepsItsSlot(t *testing.T) {
	e := testEngine(t)
	e.SetMaxActiveDownloads(1)
	mi, _ := multiTorrent(t, "reactive", false)
	h := addMeta(t, e, mi)
	// autoDownload may already have activated it in the background, so re-run a
	// few times: every pass must leave it active, whatever state it started in.
	for i := 0; i < 3; i++ {
		e.queueOrActivate(h)
		if h.isQueued() || !h.isActive() {
			t.Fatalf("pass %d: queued=%v active=%v", i, h.isQueued(), h.isActive())
		}
	}
}
