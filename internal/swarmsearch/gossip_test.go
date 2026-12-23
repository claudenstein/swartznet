package swarmsearch

import (
	"net"
	"sync"
	"testing"
	"time"

	"github.com/swartznet/swartznet/contracts/ltepwire"
)

type fakePeerSink struct {
	mu  sync.Mutex
	got []string
}

func (f *fakePeerSink) AddDiscoveredPeers(addrs []string) {
	f.mu.Lock()
	f.got = append(f.got, addrs...)
	f.mu.Unlock()
}
func (f *fakePeerSink) snapshot() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.got...)
}

// frameRecorder records every outbound frame (satisfies Transport).
type frameRecorder struct {
	mu     sync.Mutex
	frames [][]byte
}

func (r *frameRecorder) SendExtension(_ PeerToken, frame []byte) error {
	r.mu.Lock()
	r.frames = append(r.frames, append([]byte(nil), frame...))
	r.mu.Unlock()
	return nil
}
func (r *frameRecorder) snPeers() [][]byte {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out [][]byte
	for _, f := range r.frames {
		if mt, _ := ltepwire.PeekMsgType(f); mt == ltepwire.MsgTypeSnPeers {
			out = append(out, f)
		}
	}
	return out
}

// injectGossipPeer registers a supported peer and marks it BitPeerGossip-capable.
func injectGossipPeer(p *Protocol, addr string) PeerToken {
	p.NotePeerAdded(addr)
	p.OnRemoteHandshake(addr, true, 1)
	p.mu.Lock()
	ps := p.peers[addr]
	ps.Services = ltepwire.BitPeerGossip
	tok := ps.token
	p.mu.Unlock()
	return tok
}

func cAddr(ip string, port uint16) ltepwire.CompactAddr {
	return ltepwire.CompactAddr{IP: net.ParseIP(ip).To4(), Port: port}
}

// TestHandleSnPeersConsentAndFilter: gossip is accepted only from a peer that
// advertised BitPeerGossip, and only public addresses reach the sink.
func TestHandleSnPeersConsentAndFilter(t *testing.T) {
	p := New(testLog())
	defer p.Close()
	sink := &fakePeerSink{}
	p.SetPeerSink(sink)

	// A peer that did NOT advertise gossip → dropped (and charged).
	p.NotePeerAdded("9.9.9.9:1")
	p.OnRemoteHandshake("9.9.9.9:1", true, 1)
	frame, _ := ltepwire.EncodeSnPeers([]ltepwire.CompactAddr{cAddr("1.2.3.4", 6881)})
	p.handleSnPeers("9.9.9.9:1", frame)
	if len(sink.snapshot()) != 0 {
		t.Fatal("gossip from a non-opted-in peer must be dropped")
	}

	// A peer that advertised gossip → public kept, loopback/private filtered.
	injectGossipPeer(p, "8.8.8.8:2")
	mixed, _ := ltepwire.EncodeSnPeers([]ltepwire.CompactAddr{
		cAddr("1.2.3.4", 6881),   // public → kept
		cAddr("127.0.0.1", 6881), // loopback → dropped
		cAddr("10.0.0.1", 6881),  // private → dropped
	})
	p.handleSnPeers("8.8.8.8:2", mixed)
	got := sink.snapshot()
	if len(got) != 1 || got[0] != "1.2.3.4:6881" {
		t.Fatalf("sink got %v, want just [1.2.3.4:6881]", got)
	}
}

func TestHandleSnPeersMalformed(t *testing.T) {
	p := New(testLog())
	defer p.Close()
	sink := &fakePeerSink{}
	p.SetPeerSink(sink)
	injectGossipPeer(p, "8.8.8.8:2")
	p.handleSnPeers("8.8.8.8:2", []byte("not-bencode"))
	if len(sink.snapshot()) != 0 {
		t.Error("malformed sn_peers must not reach the sink")
	}
}

// TestSendGossipConsentAndExclusion: a gossip to B carries only OTHER public,
// gossip-capable peers — not B itself, not private peers, not non-gossip peers.
func TestSendGossipConsentAndExclusion(t *testing.T) {
	p := New(testLog())
	defer p.Close()
	rt := &frameRecorder{}
	p.SetTransport(rt)

	tokB := injectGossipPeer(p, "8.8.8.8:6881") // recipient
	injectGossipPeer(p, "1.2.3.4:6881")         // C: public gossip peer → included
	injectGossipPeer(p, "10.0.0.9:6881")        // D: private → filtered out
	// E: supported but never advertised the gossip bit → excluded.
	p.NotePeerAdded("5.6.7.8:6881")
	p.OnRemoteHandshake("5.6.7.8:6881", true, 1)

	p.sendGossip(tokB)
	frames := rt.snPeers()
	if len(frames) != 1 {
		t.Fatalf("want exactly 1 sn_peers frame, got %d", len(frames))
	}
	addrs, err := ltepwire.DecodeSnPeers(frames[0])
	if err != nil {
		t.Fatal(err)
	}
	if len(addrs) != 1 || net.IP(addrs[0].IP).String() != "1.2.3.4" {
		t.Fatalf("gossip payload = %v, want just C (1.2.3.4)", addrs)
	}
}

// TestPeerAnnounceTriggersGossip exercises the full trigger: a peer_announce
// advertising BitPeerGossip causes a one-shot sn_peers introduction to be sent.
func TestPeerAnnounceTriggersGossip(t *testing.T) {
	p := New(testLog())
	defer p.Close()
	rt := &frameRecorder{}
	p.SetTransport(rt)
	injectGossipPeer(p, "1.2.3.4:6881") // a peer to introduce

	// B connects and advertises gossip via a peer_announce.
	p.NotePeerAdded("8.8.8.8:6881")
	p.OnRemoteHandshake("8.8.8.8:6881", true, 1)
	pa, _ := ltepwire.EncodePeerAnnounce(ltepwire.PeerAnnounce{Services: uint64(ltepwire.BitPeerGossip)})
	p.HandleMessage("8.8.8.8:6881", pa, nil)

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if len(rt.snPeers()) > 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	frames := rt.snPeers()
	if len(frames) == 0 {
		t.Fatal("a gossip-bit peer_announce did not trigger an sn_peers send")
	}
	// The announce worker may emit more than one sn_peers (gossipToAllLocked
	// enqueues one per gossip-capable peer, and the worker is concurrent with
	// this assertion), so scan ALL captured frames and require that SOME frame
	// introduced the pre-existing peer 1.2.3.4 — the property under test. Taking
	// only the last frame raced a concurrent 8.8.8.8-gossip frame and flaked.
	var found bool
	for _, f := range frames {
		addrs, err := ltepwire.DecodeSnPeers(f)
		if err != nil {
			continue
		}
		for _, a := range addrs {
			if net.IP(a.IP).String() == "1.2.3.4" {
				found = true
			}
		}
	}
	if !found {
		t.Fatalf("no triggered gossip frame introduced 1.2.3.4 (captured %d frame(s))", len(frames))
	}
}

// TestGossipRebroadcastsToEarlyPeers pins the review fix: when a later peer C
// arrives, an earlier peer B is re-gossiped so it learns C (a one-shot intro to
// C alone would starve B of every later arrival).
func TestGossipRebroadcastsToEarlyPeers(t *testing.T) {
	p := New(testLog())
	defer p.Close()
	rt := &frameRecorder{}
	p.SetTransport(rt)

	// B connects first + advertises gossip; no other peer yet.
	p.NotePeerAdded("1.1.1.1:6881")
	p.OnRemoteHandshake("1.1.1.1:6881", true, 1)
	paB, _ := ltepwire.EncodePeerAnnounce(ltepwire.PeerAnnounce{Services: uint64(ltepwire.BitPeerGossip)})
	p.HandleMessage("1.1.1.1:6881", paB, nil)

	// C connects later + advertises gossip → B must be re-gossiped and learn C.
	p.NotePeerAdded("2.2.2.2:6881")
	p.OnRemoteHandshake("2.2.2.2:6881", true, 1)
	paC, _ := ltepwire.EncodePeerAnnounce(ltepwire.PeerAnnounce{Services: uint64(ltepwire.BitPeerGossip)})
	p.HandleMessage("2.2.2.2:6881", paC, nil)

	// Only the frame sent to B carries C (2.2.2.2) — C's own frame excludes itself.
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		for _, f := range rt.snPeers() {
			addrs, _ := ltepwire.DecodeSnPeers(f)
			for _, a := range addrs {
				if net.IP(a.IP).String() == "2.2.2.2" {
					return // B learned the later arrival C
				}
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("early peer B was never re-gossiped the later peer C")
}

func TestIsPublicIP(t *testing.T) {
	cases := map[string]bool{
		"1.2.3.4":              true,
		"8.8.8.8":              true,
		"2001:4860:4860::8888": true,
		"127.0.0.1":            false,
		"10.0.0.1":             false,
		"192.168.1.1":          false,
		"172.16.0.1":           false,
		"169.254.1.1":          false, // link-local
		"224.0.0.1":            false, // multicast
		"0.0.0.0":              false, // unspecified
		"::1":                  false, // v6 loopback
		"fc00::1":              false, // v6 ULA (private)
	}
	for s, want := range cases {
		if got := isPublicIP(net.ParseIP(s)); got != want {
			t.Errorf("isPublicIP(%s) = %v, want %v", s, got, want)
		}
	}
	if isPublicIP(nil) {
		t.Error("isPublicIP(nil) should be false")
	}
}

// TestHandleSnPeersV6DialString pins coverage gap #2: a public IPv6 peer
// address survives encode→decode→compactToDial as a properly BRACKETED
// "[ip]:port" dial string (net.JoinHostPort brackets colons), which the engine's
// parseNumericPeers re-parses via net.SplitHostPort. Without the bracketing a
// colon-containing bare v6 would mis-split and the peer would be unreachable.
func TestHandleSnPeersV6DialString(t *testing.T) {
	p := New(testLog())
	defer p.Close()
	sink := &fakePeerSink{}
	p.SetPeerSink(sink)
	injectGossipPeer(p, "8.8.8.8:2")

	// A public v6 endpoint 2001:4860::42 (16-byte IP).
	v6 := ltepwire.CompactAddr{IP: net.ParseIP("2001:4860::42").To16(), Port: 51413}
	frame, err := ltepwire.EncodeSnPeers([]ltepwire.CompactAddr{v6})
	if err != nil {
		t.Fatal(err)
	}
	p.handleSnPeers("8.8.8.8:2", frame)

	got := sink.snapshot()
	if len(got) != 1 {
		t.Fatalf("sink got %v, want exactly 1 v6 peer", got)
	}
	// The dial string must be bracketed so a v6 address round-trips through
	// net.SplitHostPort (which the engine's parseNumericPeers relies on).
	if got[0] != "[2001:4860::42]:51413" {
		t.Fatalf("v6 dial string = %q, want bracketed [2001:4860::42]:51413", got[0])
	}
	// And it must re-split cleanly (the consumer-side contract).
	host, portStr, err := net.SplitHostPort(got[0])
	if err != nil {
		t.Fatalf("consumer SplitHostPort failed on %q: %v", got[0], err)
	}
	if host != "2001:4860::42" || portStr != "51413" {
		t.Fatalf("re-split = (%q,%q), want (2001:4860::42,51413)", host, portStr)
	}
}
