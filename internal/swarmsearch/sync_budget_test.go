package swarmsearch

import (
	"context"
	"strconv"
	"testing"
	"time"

	"github.com/swartznet/swartznet/contracts/ltepwire"
)

func TestByteBudgetWindow(t *testing.T) {
	b, t0 := newByteBudget(100), time.Unix(1_000_000, 0)
	step := func(what string, at time.Duration, host string, n int, want bool) {
		t.Helper()
		if got := b.take(host, t0.Add(at), n); got != want {
			t.Fatalf("%s: take = %v, want %v", what, got, want)
		}
	}
	step("ask before any use", 0, "a", 0, true)
	step("first", 0, "a", 60, true)
	step("too much", time.Minute, "a", 41, false)
	step("the refusal charged nothing", time.Minute, "a", 40, true)
	step("ask when spent", 2*time.Minute, "a", 0, false)
	step("another host", 2*time.Minute, "b", 100, true)
	step("just before the hour", time.Hour-time.Second, "a", 1, false)
	step("next hour", time.Hour, "a", 100, true)
	b.limit = 0
	step("unlimited", time.Hour, "a", 1<<30, true)
}

func TestByteBudgetBounded(t *testing.T) {
	b, now := newByteBudget(10), time.Unix(1_000_000, 0)
	b.take("first", now, 10)
	for i := 0; i < maxBudgetHosts+100; i++ {
		// A newcomer always gets its own allowance, however many hosts there are.
		if !b.take(strconv.Itoa(i), now.Add(time.Second+time.Duration(i)), 10) {
			t.Fatalf("host %d refused", i)
		}
	}
	if len(b.hosts) != maxBudgetHosts || b.hosts["first"] != nil {
		t.Fatalf("%d hosts kept, oldest kept: %v", len(b.hosts), b.hosts["first"] != nil)
	}
	if !b.take("yet another", now.Add(2*time.Hour), 1) || len(b.hosts) != 1 {
		t.Fatalf("old hosts were not dropped (%d)", len(b.hosts))
	}
}

// A responder out of volume refuses the sync without charging the peer, and does
// so for every connection of that host.
func TestSyncBeginRefusedWhenVolumeSpent(t *testing.T) {
	sp := newSyncPair(t)
	sp.cb.Add(sp.mk("b", 1))
	sp.ca.Add(sp.mk("a", 1))
	sp.b.SetSyncBytesPerHour(10)
	sp.b.syncBytes.take(netGroup("A"), time.Now(), 10)
	if _, err := sp.a.SyncWithPeer(context.Background(), "B", ltepwire.SyncFilter{}, sp.ca, 0); err != ErrSyncEnded {
		t.Fatalf("err = %v, want ErrSyncEnded", err)
	}
	if sp.b.ban.Score("A") != 0 {
		t.Fatal("the peer was charged for our own limit")
	}
	if sp.ca.Len() != 1 || sp.cb.Len() != 1 {
		t.Fatal("records moved past the limit")
	}
}

// Running out midway ends the session promptly and reports it as partial, so the
// initiator asks for less next time instead of waiting for its timeout.
func TestSyncVolumeRunsOutMidway(t *testing.T) {
	sp := newSyncPair(t)
	for i := 0; i < 20; i++ {
		sp.cb.Add(sp.mk("bonly", i))
	}
	sp.b.SetSyncBytesPerHour(500) // less than the 20 records take
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	partial, err := sp.a.SyncWithPeer(ctx, "B", ltepwire.SyncFilter{}, sp.ca, 0)
	if err != nil || !partial {
		t.Fatalf("partial=%v err=%v, want a partial result", partial, err)
	}
	if sp.a.ban.Score("B")+sp.b.ban.Score("A") != 0 {
		t.Fatal("a volume limit was charged as misbehaviour")
	}
}

// The receiving side enforces it too: a peer that floods records is cut off.
func TestSyncVolumeLimitsReceiver(t *testing.T) {
	sp := newSyncPair(t)
	for i := 0; i < 20; i++ {
		sp.cb.Add(sp.mk("bonly", i))
	}
	sp.a.SetSyncBytesPerHour(500)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	partial, err := sp.a.SyncWithPeer(ctx, "B", ltepwire.SyncFilter{}, sp.ca, 0)
	if err != nil || !partial {
		t.Fatalf("partial=%v err=%v: a sync that dropped records was reported complete", partial, err)
	}
	if n := sp.ca.Len(); n != 0 {
		t.Fatalf("%d records accepted past the limit", n)
	}
	if ctx.Err() != nil {
		t.Fatal("the session hung until its timeout")
	}
	if a := sp.a.nextSyncPeer(map[string]*syncHostState{}, time.Now(), time.Minute, false); a != "B" {
		t.Fatalf("nothing was charged for the refused frame, B should stay eligible, got %q", a)
	}
	sp.a.syncBytes.take(netGroup("B"), time.Now(), 500)
	if a := sp.a.nextSyncPeer(map[string]*syncHostState{}, time.Now(), time.Minute, false); a != "" {
		t.Fatalf("picked %q with no volume left", a)
	}
}

// The push of what the peer lacks counts too: cut short, the sync is partial.
func TestSyncVolumeLimitsPush(t *testing.T) {
	sp := newSyncPair(t)
	for i := 0; i < 20; i++ {
		sp.ca.Add(sp.mk("aonly", i))
	}
	sp.cb.Add(sp.mk("bonly", 1)) // a peer with no records at all ends the sync at once
	sp.a.SetSyncBytesPerHour(500)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	partial, err := sp.a.SyncWithPeer(ctx, "B", ltepwire.SyncFilter{}, sp.ca, 0)
	if err != nil || !partial || sp.cb.Len() != 1 {
		t.Fatalf("partial=%v err=%v, peer has %d records", partial, err, sp.cb.Len())
	}
}
