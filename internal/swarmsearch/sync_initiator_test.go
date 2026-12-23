package swarmsearch

import (
	"context"
	"crypto/ed25519"
	"strconv"
	"testing"
	"time"

	"github.com/swartznet/swartznet/contracts/ltepwire"
	"github.com/swartznet/swartznet/contracts/record"
)

var fastSync = SyncInitiatorOptions{Tick: 10 * time.Millisecond, Cooldown: time.Hour, Timeout: 10 * time.Second, Linger: 100 * time.Millisecond}

type syncPair struct {
	a, b   *Protocol
	ca, cb *RecordCache
	mk     func(kw string, n int) LocalRecord
}

func newSyncPair(t *testing.T) *syncPair {
	t.Helper()
	pub, priv, _ := ed25519.GenerateKey(nil)
	pk := [32]byte(pub)
	h := newHarness()
	sp := &syncPair{a: New(testLog()), b: New(testLog()), ca: NewRecordCache(), cb: NewRecordCache()}
	t.Cleanup(sp.a.Close)
	t.Cleanup(sp.b.Close)
	h.peers["A"], h.peers["B"] = sp.a, sp.b
	for p, c := range map[*Protocol]*RecordCache{sp.a: sp.ca, sp.b: sp.cb} {
		p.SetCapabilitySource(reconCaps)
		p.SetRecordSource(c)
		p.SetRecordSink(c)
	}
	sp.mk = func(kw string, n int) LocalRecord { return signRec(t, priv, pk, kw+strconv.Itoa(n), byte(n)) }
	h.connect("A", "B")
	waitRecon(t, sp.a, sp.b, "A", "B")
	return sp
}

func waitLen(t *testing.T, want int, caches ...*RecordCache) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		ok := true
		for _, c := range caches {
			ok = ok && c.Len() == want
		}
		if ok {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	for i, c := range caches {
		t.Errorf("cache %d has %d records, want %d", i, c.Len(), want)
	}
	t.FailNow()
}

// Both nodes run the initiator, as real nodes do: their sessions must not
// collide, both caches reach the union, and every session is released.
func TestSyncInitiatorBothSides(t *testing.T) {
	sp := newSyncPair(t)
	for i := 0; i < 60; i++ {
		sp.ca.Add(sp.mk("aonly", i))
		sp.cb.Add(sp.mk("bonly", i))
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go sp.a.RunSyncInitiator(ctx, sp.ca, fastSync)
	go sp.b.RunSyncInitiator(ctx, sp.cb, fastSync)
	waitLen(t, 120, sp.ca, sp.cb)
	deadline := time.Now().Add(5 * time.Second)
	for sp.a.syncSessionTotal()+sp.b.syncSessionTotal() > 0 {
		if time.Now().After(deadline) {
			t.Fatal("sessions were not released")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if sp.a.ban.Score("B") != 0 || sp.b.ban.Score("A") != 0 {
		t.Fatal("honest syncs were charged")
	}
}

func TestSyncWithPeerNothingToDo(t *testing.T) {
	sp := newSyncPair(t)
	r := sp.mk("same", 1)
	sp.ca.Add(r)
	sp.cb.Add(r)
	partial, err := sp.a.SyncWithPeer(context.Background(), "B", ltepwire.SyncFilter{}, sp.ca, time.Millisecond)
	if partial || err != nil {
		t.Fatalf("partial=%v err=%v", partial, err)
	}
}

// A peer with no records ends at once; that must not hang until the timeout.
func TestSyncWithPeerEndedByPeer(t *testing.T) {
	sp := newSyncPair(t)
	sp.ca.Add(sp.mk("a", 1))
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := sp.a.SyncWithPeer(ctx, "B", ltepwire.SyncFilter{}, sp.ca, time.Millisecond); err != ErrSyncEnded {
		t.Fatalf("err = %v, want ErrSyncEnded", err)
	}
}

// A silent peer costs one timeout, and the session is released.
func TestSyncWithPeerTimeout(t *testing.T) {
	p := New(testLog())
	defer p.Close()
	p.SetTransport(&endRecorder{})
	p.NotePeerAdded("S")
	p.OnRemoteHandshake("S", true, 1)
	announceRecon(t, p, "S")
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, err := p.SyncWithPeer(ctx, "S", ltepwire.SyncFilter{}, NewRecordCache(), 0); err != context.DeadlineExceeded {
		t.Fatalf("err = %v", err)
	}
	if n := p.syncSessionTotal(); n != 0 {
		t.Fatalf("%d sessions left", n)
	}
}

func announceRecon(t *testing.T, p *Protocol, addr string) {
	t.Helper()
	f, err := ltepwire.EncodePeerAnnounce(ltepwire.PeerAnnounce{Services: uint64(ltepwire.BitSetReconciliation)})
	if err != nil {
		t.Fatal(err)
	}
	p.HandleMessage(addr, f, nil)
}

// The next peer is the one due longest; the cooldown is per host, so another
// connection of a host already synced is not due.
func TestNextSyncPeer(t *testing.T) {
	p := New(testLog())
	defer p.Close()
	for _, a := range []string{"1.1.1.1:1", "1.1.1.1:2", "2.2.2.2:1", "3.3.3.3:1"} {
		p.NotePeerAdded(a)
		p.OnRemoteHandshake(a, true, 1)
		if a != "3.3.3.3:1" { // never announced reconciliation
			announceRecon(t, p, a)
		}
	}
	now := time.Now()
	hosts := map[string]*syncHostState{}
	got := map[string]int{}
	for i := 0; i < 3; i++ {
		a := p.nextSyncPeer(hosts, now, time.Minute, false)
		got[netGroup(a)]++
		if a != "" {
			hosts[netGroup(a)] = &syncHostState{last: now}
		}
	}
	if got["1.1.1.1"] != 1 || got["2.2.2.2"] != 1 || got[""] != 1 {
		t.Fatalf("picked %v, want each reconciling host once", got)
	}
	hosts["1.1.1.1"].last = now.Add(-2 * time.Minute)
	if a := p.nextSyncPeer(hosts, now, time.Minute, false); netGroup(a) != "1.1.1.1" {
		t.Fatalf("after the cooldown got %q", a)
	}
	if a := p.nextSyncPeer(hosts, now, time.Minute, true); a != "" {
		t.Fatalf("no host is proven yet, got %q", a)
	}
	hosts["2.2.2.2"] = &syncHostState{last: now.Add(-90 * time.Second), ok: true}
	if a := p.nextSyncPeer(hosts, now, time.Minute, true); a != "2.2.2.2:1" {
		t.Fatalf("proven turn got %q", a)
	}
	p.ban.Add("2.2.2.2:1", 1000)
	if a := p.nextSyncPeer(hosts, now, time.Minute, true); a != "" {
		t.Fatalf("a banned peer was picked: %q", a)
	}
}

// Fresh hosts that never answer cannot keep an honest, proven peer from its turn.
func TestSyncInitiatorNotStarvedBySilentHosts(t *testing.T) {
	sp := newSyncPair(t)
	for i := 0; i < 3; i++ {
		sp.cb.Add(sp.mk("b", i))
	}
	sp.ca.Add(sp.mk("a", 0))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	o := SyncInitiatorOptions{Tick: 5 * time.Millisecond, Cooldown: 200 * time.Millisecond, Timeout: 100 * time.Millisecond, Linger: 10 * time.Millisecond}
	sp.b.SetRateLimit(RateLimit{QueriesPerSecond: 1000, Burst: 1000})
	go sp.a.RunSyncInitiator(ctx, sp.ca, o)
	waitLen(t, 4, sp.ca)
	for i := 0; i < 200; i++ { // enough fresh silent hosts for 20 s
		addr := "10.1." + strconv.Itoa(i) + ".1:1"
		sp.a.NotePeerAdded(addr)
		sp.a.OnRemoteHandshake(addr, true, 1)
		announceRecon(t, sp.a, addr)
	}
	sp.cb.Add(sp.mk("late", 9))
	waitLen(t, 5, sp.ca)
}

// Settled needs the decision AND an answer for every id asked for.
func TestSyncSettled(t *testing.T) {
	s := NewSyncSession(1, RoleInitiator, nil)
	step := func(what string, want bool) {
		t.Helper()
		if s.Settled() != want {
			t.Fatalf("%s: settled = %v, want %v", what, !want, want)
		}
	}
	s.phase = PhaseSymbolsFlowing
	step("new", false)
	s.convergeFired = true
	step("decided, need not sent", false)
	if _, err := s.NeedFrame([][32]byte{{1}, {2}}); err != nil {
		t.Fatal(err)
	}
	step("two ids open", false)
	id := make([]byte, 32)
	if _, err := s.ApplyRecords(ltepwire.SyncRecords{TxID: 1, Missing: [][]byte{id}}); err != nil {
		t.Fatal(err)
	}
	step("one id open", false)
	if _, err := s.ApplyRecords(ltepwire.SyncRecords{TxID: 1, Missing: [][]byte{id}}); err != nil {
		t.Fatal(err)
	}
	step("all answered, push still going out", false)
	s.markPushed()
	step("all answered", true)
}

// The loop ends with the protocol, not only with its context.
func TestSyncInitiatorStopsWithProtocol(t *testing.T) {
	p := New(testLog())
	done := make(chan struct{})
	go func() {
		p.RunSyncInitiator(context.Background(), NewRecordCache(), SyncInitiatorOptions{Tick: time.Hour})
		close(done)
	}()
	p.Close()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the loop outlived the protocol")
	}
}

// Session ids we choose are random: two nodes whose counters both start at 1
// would otherwise replace each other's sessions.
func TestSyncTxIDsAreNotSequential(t *testing.T) {
	p := New(testLog())
	defer p.Close()
	a, b := p.newSyncTxID("X"), p.newSyncTxID("X")
	if a == 0 || b == 0 || b == a+1 || (a < 100 && b < 100) {
		t.Fatalf("ids %d, %d look sequential", a, b)
	}
}

// A difference beyond the symbol budget is reported partial, and the initiator
// narrows the window so the recent records still get through.
func TestSyncInitiatorNarrowsAfterPartial(t *testing.T) {
	sp := newSyncPair(t)
	pub, priv, _ := ed25519.GenerateKey(nil)
	now := time.Now()
	rec := func(n int, at time.Time) LocalRecord { return signRecAt(t, priv, [32]byte(pub), n, at.Unix()) }
	old := now.Add(-20 * 24 * time.Hour)
	for i := 0; i < 2500; i++ {
		sp.cb.Add(rec(i, old))
	}
	fresh := rec(9999, now.Add(-time.Minute))
	sp.cb.Add(fresh)
	sp.ca.Add(rec(10000, now.Add(-time.Minute)))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	o := fastSync
	o.Cooldown = 100 * time.Millisecond
	sp.b.SetRateLimit(RateLimit{QueriesPerSecond: 1000, Burst: 1000})
	go sp.a.RunSyncInitiator(ctx, sp.ca, o)
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		if _, ok := sp.ca.Get(fresh.ElementID()); ok {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("the fresh record never arrived (%d records)", sp.ca.Len())
}

func signRecAt(t *testing.T, priv ed25519.PrivateKey, pk [32]byte, n int, at int64) LocalRecord {
	t.Helper()
	r, err := record.SignAndMine(priv, pk, "k"+strconv.Itoa(n), [20]byte{byte(n), byte(n >> 8)}, at, 0)
	if err != nil {
		t.Fatal(err)
	}
	return r
}
