package companion

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/swartznet/swartznet/internal/indexer"
)

// These tests drive the Publisher / SubscriberWorker goroutines with a short
// interval and fakes that signal on a channel, so nothing sleeps to wait for
// state: each test blocks on the event it needs (bounded by a generous
// timeout that is only reached when the loop is broken).

const loopWait = 10 * time.Second

// tickPutter signals every pointer put; failFirst makes the first N puts fail.
type tickPutter struct {
	puts      chan struct{}
	failFirst int
	n         int
}

func (p *tickPutter) PutInfohashPointer(_ context.Context, _ []byte, _ [20]byte) error {
	p.n++ // only touched from the single publisher goroutine
	// Non-blocking: a full buffer must never wedge the publisher goroutine
	// (and so Stop) when the test has already read what it needs.
	select {
	case p.puts <- struct{}{}:
	default:
	}
	if p.n <= p.failFirst {
		return errors.New("put failed")
	}
	return nil
}

func waitSignal(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(loopWait):
		t.Fatalf("timed out waiting for %s", what)
	}
}

func stopped(f func()) <-chan struct{} {
	done := make(chan struct{})
	go func() { f(); close(done) }()
	return done
}

func newLoopPublisher(t *testing.T, put *tickPutter, interval time.Duration) *Publisher {
	t.Helper()
	src := &fakeCorpus{torrents: []indexer.TorrentDoc{{InfoHash: strings.Repeat("4", 40), Name: "loop", FilePaths: []string{"a"}}}}
	opts := DefaultPublisherOptions()
	opts.Dir = t.TempDir()
	opts.PublisherKey = keypair(40)
	opts.Interval = interval
	opts.MinInterval = time.Nanosecond
	p, err := NewPublisher(src, put, &memSeeder{}, opts, discardLog())
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// The loop publishes at once, then again on every interval tick; a failed put
// does not end the loop.
func TestPublisherLoopRefreshesOnInterval(t *testing.T) {
	t.Parallel()
	put := &tickPutter{puts: make(chan struct{}, 64), failFirst: 1}
	p := newLoopPublisher(t, put, 5*time.Millisecond)
	p.Start()
	p.Start() // idempotent: must not start a second loop
	defer p.Stop()
	for i := 0; i < 3; i++ {
		waitSignal(t, put.puts, "a periodic put")
	}
	// The first put failed and later ones succeeded: the loop kept going.
	deadline := time.After(loopWait)
	for p.Status().PublishedCount == 0 {
		select {
		case <-put.puts:
		case <-deadline:
			t.Fatalf("no successful publish after a failed one; status=%+v", p.Status())
		}
	}
}

// RefreshNow triggers an immediate rebuild without waiting for the (huge)
// interval, and Stop is idempotent and returns promptly.
func TestPublisherRefreshNowAndStopIdempotent(t *testing.T) {
	t.Parallel()
	put := &tickPutter{puts: make(chan struct{}, 8)}
	p := newLoopPublisher(t, put, time.Hour)
	p.Start()
	waitSignal(t, put.puts, "the immediate first put")
	time.Sleep(20 * time.Millisecond) // a Windows clock tick is ~15 ms
	// MinInterval is 1ns, so the throttle is already open; the trigger is
	// buffered, so a refresh issued mid-run is never lost.
	if err := p.RefreshNow(); err != nil {
		t.Fatalf("RefreshNow: %v", err)
	}
	waitSignal(t, put.puts, "the RefreshNow put")
	select {
	case <-stopped(func() { p.Stop(); p.Stop() }):
	case <-time.After(loopWait):
		t.Fatal("Stop did not return (loop ignored the stop signal)")
	}
}

// Stop before Start must not hang or panic.
func TestPublisherStopWithoutStart(t *testing.T) {
	t.Parallel()
	p := newLoopPublisher(t, &tickPutter{puts: make(chan struct{}, 1)}, time.Hour)
	select {
	case <-stopped(p.Stop):
	case <-time.After(loopWait):
		t.Fatal("Stop without Start hung")
	}
}

// countGetter signals every pointer lookup and always fails, so each runOnce
// ends in an error result.
type countGetter struct{ calls chan struct{} }

func (g *countGetter) GetInfohashPointer(_ context.Context, _ [32]byte, _ []byte) ([20]byte, error) {
	select { // non-blocking, same reason as tickPutter
	case g.calls <- struct{}{}:
	default:
	}
	return [20]byte{}, errors.New("no pointer")
}

func newLoopWorker(t *testing.T, interval time.Duration) (*SubscriberWorker, *countGetter) {
	t.Helper()
	g := &countGetter{calls: make(chan struct{}, 64)}
	opts := DefaultSubscriberOptions()
	opts.Interval = interval
	sub, err := NewSubscriber(g, &pathFetcher{err: errors.New("no")}, &recorder{}, opts, discardLog())
	if err != nil {
		t.Fatal(err)
	}
	w, err := NewSubscriberWorker(sub)
	if err != nil {
		t.Fatal(err)
	}
	return w, g
}

// A failing sync is recorded per publisher and does not kill the loop: later
// ticks run again and TotalRuns keeps climbing.
func TestWorkerRunOnceErrorKeepsLooping(t *testing.T) {
	t.Parallel()
	w, g := newLoopWorker(t, 5*time.Millisecond)
	pub := keypair(50)
	w.Follow(pub, "p")
	w.Start()
	w.Start() // idempotent
	defer w.Stop()
	for i := 0; i < 3; i++ {
		waitSignal(t, g.calls, "a periodic sync")
	}
	// A run is counted after its syncs; wait for the counter, not the clock.
	deadline := time.After(loopWait)
	for w.TotalRuns() < 2 {
		select {
		case <-g.calls:
		case <-deadline:
			t.Fatalf("TotalRuns stuck at %d", w.TotalRuns())
		}
	}
	res := w.LastSync(pub)
	if res.Err == nil || res.Publisher == "" {
		t.Errorf("LastSync = %+v, want the recorded failure for the followed publisher", res)
	}
}

// Following a publisher wakes the loop immediately (buffered trigger) even
// though the interval is an hour.
func TestWorkerFollowTriggersSyncBeforeInterval(t *testing.T) {
	t.Parallel()
	w, g := newLoopWorker(t, time.Hour)
	w.Start()
	defer w.Stop()
	// The initial run has no follows; Follow must trigger a second one.
	w.Follow(keypair(60), "q")
	waitSignal(t, g.calls, "the sync triggered by Follow")
}

func TestWorkerStopIsIdempotent(t *testing.T) {
	t.Parallel()
	w, _ := newLoopWorker(t, time.Hour)
	w.Start()
	select {
	case <-stopped(func() { w.Stop(); w.Stop() }):
	case <-time.After(loopWait):
		t.Fatal("Stop did not return")
	}
	var nilw *SubscriberWorker
	nilw.Stop() // documented nil-safe
}

// IngestReader decodes then ingests, stamping SignedBy with the given pubkey
// regardless of what the payload claims; undecodable input is an error and
// writes nothing.
func TestSubscriberIngestReaderStampsAndRejectsGarbage(t *testing.T) {
	t.Parallel()
	rec := &recorder{}
	sub, err := NewSubscriber(&memGetter{store: newPointerStore()}, &pathFetcher{}, rec, DefaultSubscriberOptions(), discardLog())
	if err != nil {
		t.Fatal(err)
	}
	raw, err := Encode(CompanionIndex{
		Publisher:   strings.Repeat("ab", 32),
		GeneratedAt: 1700000000,
		Torrents:    []TorrentRecord{{InfoHash: strings.Repeat("5", 40), Name: "n"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	signer := strings.Repeat("cd", 32)
	_, nt, _, err := sub.IngestReader(signer, bytes.NewReader(raw))
	if err != nil || nt != 1 {
		t.Fatalf("IngestReader = %d torrents, err %v", nt, err)
	}
	if len(rec.torrents) != 1 || rec.torrents[0].SignedBy != signer {
		t.Errorf("SignedBy not stamped with the supplied pubkey: %+v", rec.torrents)
	}

	rec2 := &recorder{}
	sub2, _ := NewSubscriber(&memGetter{store: newPointerStore()}, &pathFetcher{}, rec2, DefaultSubscriberOptions(), discardLog())
	if _, _, _, err := sub2.IngestReader(signer, strings.NewReader("not a gzip stream")); err == nil {
		t.Error("garbage payload was accepted")
	}
	if len(rec2.torrents) != 0 {
		t.Error("garbage payload wrote documents")
	}
}
