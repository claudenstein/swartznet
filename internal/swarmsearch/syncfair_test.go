package swarmsearch

import (
	"fmt"
	"testing"
	"time"

	"github.com/swartznet/swartznet/contracts/ltepwire"
)

func respSession(txid uint32, started time.Time) *SyncSession {
	s := NewSyncSession(txid, RoleResponder, nil)
	s.startedAt = started
	return s
}

// Four hosts that fill all 16 slots cannot lock the others out: a newcomer takes
// the oldest slot of the greediest host, until the slots are shared evenly.
func TestSyncSlotsSharedFairlyBetweenHosts(t *testing.T) {
	p := New(testLog())
	defer p.Close()
	base := time.Now().Add(-time.Minute)
	for h := 0; h < 4; h++ {
		for n := 0; n < 4; n++ { // separate connections of one host
			addr := fmt.Sprintf("10.0.0.%d:%d", h, 1000+n)
			s := respSession(1, base.Add(time.Duration(h*4+n)*time.Second))
			if r, ev := p.registerSyncSessionIfUnderCap(addr, s, MaxSyncSessionsPerPeer); r != regOK || ev != nil {
				t.Fatalf("fill: %v %v", r, ev)
			}
		}
	}
	// 4,4,4,4: twelve more hosts fit (each attacker is cut down to one slot).
	for h := 0; h < 12; h++ {
		addr := fmt.Sprintf("11.0.0.%d:1", h)
		if !p.canAdmitSync(addr) {
			t.Fatalf("newcomer %d refused by the pre-check", h)
		}
		r, ev := p.registerSyncSessionIfUnderCap(addr, respSession(1, time.Now()), MaxSyncSessionsPerPeer)
		if r != regOK || ev == nil {
			t.Fatalf("newcomer %d: %v evicted=%v", h, r, ev)
		}
		if h == 0 && ev.addr != "10.0.0.0:1000" {
			t.Fatalf("first victim %s, want the oldest session of the greediest host", ev.addr)
		}
		if g := netGroup(ev.addr); g[:3] != "10." {
			t.Fatalf("evicted a fair host: %s", ev.addr)
		}
		if n := p.syncSessionTotal(); n != maxSyncSessionsGlobal {
			t.Fatalf("total %d", n)
		}
	}
	// One slot each: nobody is entitled to push anyone out.
	if p.canAdmitSync("12.0.0.1:1") {
		t.Fatal("evenly shared slots must not be evicted")
	}
	if r, _ := p.registerSyncSessionIfUnderCap("12.0.0.1:1", respSession(1, time.Now()), MaxSyncSessionsPerPeer); r != regGlobalCap {
		t.Fatalf("got %v, want regGlobalCap", r)
	}
	if _, left := p.syncSessions["12.0.0.1:1"]; left {
		t.Fatal("a refused peer left an empty registry entry")
	}
}

// A host cannot gain slots by evicting, and sessions we opened are never victims.
func TestSyncEvictionNeverGrowsAHostNorTouchesOurOwn(t *testing.T) {
	p := New(testLog())
	defer p.Close()
	for n := 0; n < maxSyncSessionsGlobal; n++ {
		p.registerSyncSession(fmt.Sprintf("10.0.0.1:%d", n), NewSyncSession(1, RoleInitiator, nil))
	}
	if p.canAdmitSync("11.0.0.1:1") {
		t.Fatal("our own sessions must not be evicted")
	}

	p2 := New(testLog())
	defer p2.Close()
	for n := 0; n < maxSyncSessionsGlobal; n++ {
		p2.registerSyncSession(fmt.Sprintf("10.0.0.1:%d", n), respSession(1, time.Now()))
	}
	if p2.canAdmitSync("10.0.0.1:9999") {
		t.Fatal("a host holding every slot must not evict its own to get another")
	}
}

// The evicted peer is told (sync_end aborted), its pump stops, and it is not
// charged; the newcomer gets served through the real inbound path.
func TestSyncEvictionThroughOnSyncBegin(t *testing.T) {
	p := New(testLog())
	defer p.Close()
	er := &endRecorder{}
	p.SetTransport(er)
	const greedy, fresh = "8.8.8.8:1", "9.9.9.9:1"
	for _, a := range []string{greedy, fresh} {
		p.NotePeerAdded(a)
		p.OnRemoteHandshake(a, true, 1)
	}
	victim := respSession(7, time.Now().Add(-time.Minute))
	p.registerSyncSession(greedy, victim)
	for n := 1; n < maxSyncSessionsGlobal; n++ {
		p.registerSyncSession(fmt.Sprintf("8.8.8.8:%d", 100+n), respSession(1, time.Now()))
	}
	begin, _ := ltepwire.EncodeSyncBegin(ltepwire.SyncBegin{
		TxID: 1, Algo: ltepwire.SyncAlgo, ElementSize: ltepwire.RIBLTElementSize})
	p.onSyncBegin(fresh, begin)

	select {
	case <-victim.pumpDone():
	default:
		t.Fatal("the evicted session's pump keeps running")
	}
	if p.lookupSyncSession(greedy, 7) != nil {
		t.Fatal("the evicted session is still registered")
	}
	er.mu.Lock()
	got := append([]string(nil), er.statuses...)
	er.mu.Unlock()
	// aborted → the victim; converged → the newcomer (we hold no records).
	if len(got) != 2 || got[0] != ltepwire.SyncStatusAborted || got[1] != ltepwire.SyncStatusConverged {
		t.Fatalf("sync_end statuses %v, want [aborted converged]", got)
	}
	if p.ban.Score(greedy) != 0 || p.ban.Score(fresh) != 0 {
		t.Fatal("eviction is our capacity decision and must not be charged")
	}
}

// A session that is kept busy still ends: activity cannot hold a slot forever.
func TestSyncSessionMaxAge(t *testing.T) {
	now := time.Now()
	s := respSession(1, now.Add(-SyncSessionMaxAge-time.Second))
	s.lastActivity = now
	if !s.stale(now, SyncSessionStaleAfter) {
		t.Fatal("a busy session past the maximum age must be reaped")
	}
	own := NewSyncSession(1, RoleInitiator, nil)
	own.startedAt = s.startedAt
	if own.stale(now, SyncSessionStaleAfter) {
		t.Fatal("a sync we opened that still progresses must not be cut")
	}
	if respSession(1, now).stale(now, SyncSessionStaleAfter) {
		t.Fatal("a fresh session is not stale")
	}
}

func TestNetGroup(t *testing.T) {
	for in, want := range map[string]string{
		"1.2.3.4:5":                "1.2.3.4",
		"[::ffff:1.2.3.4]:5":       "1.2.3.4",
		"[2001:db8:1:2:3:4:5:6]:7": "2001:db8:1:2::/64",
		"[2001:db8:1:2:ffff::1]:9": "2001:db8:1:2::/64",
		"[2001:db8:1:3::1]:9":      "2001:db8:1:3::/64",
		"[fe80::1%eth0]:9":         "fe80::/64",
		"not-an-address":           "not-an-address",
	} {
		if got := netGroup(in); got != want {
			t.Errorf("netGroup(%q) = %q, want %q", in, got, want)
		}
	}
}
