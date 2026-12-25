package engine

import (
	"testing"
	"time"

	"github.com/anacrolix/torrent/metainfo"
)

func snOffered(e *Engine, h *Handle) bool {
	for _, pc := range h.T.PeerConns() {
		if e.swarmPeers.has(pc) {
			return true
		}
	}
	return false
}

// A magnet's first connections must not mention sn_search, since the torrent may
// be private. Once the metadata shows it is public, the capable peer is
// reconnected and both sides negotiate the extension.
func TestMagnetOffersOnlyAfterMetadata(t *testing.T) {
	for _, private := range []bool{false, true} {
		seed, _ := seedEngine(t, time.Hour)
		leech, _ := seedEngine(t, time.Hour)
		mi, _ := multiTorrent(t, "deferred", private)
		addMeta(t, seed, mi) // metadata only: nobody completes, so the connection stays
		h, err := leech.AddInfoHash(mi.HashInfoBytes())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := leech.AddTrustedPeerEngine(mi.HashInfoBytes(), seed); err != nil {
			t.Fatal(err)
		}
		eventually(t, 30*time.Second, "metadata", func() bool { return h.T.Info() != nil })
		if private {
			time.Sleep(500 * time.Millisecond)
			if snOffered(leech, h) || seed.SwarmSearch().CapablePeerCount() != 0 {
				t.Fatal("sn_search offered on a private torrent")
			}
			continue
		}
		eventually(t, 20*time.Second, "sn_search negotiated after the metadata", func() bool {
			return snOffered(leech, h) && leech.SwarmSearch().CapablePeerCount() > 0 && seed.SwarmSearch().CapablePeerCount() > 0
		})
		eventually(t, 10*time.Second, "no connection left waiting", func() bool {
			leech.deferred.mu.Lock()
			defer leech.deferred.mu.Unlock()
			return len(leech.deferred.waiting) == 0
		})
	}
}

// Without metadata a magnet's connections are never offered the extension; a
// rendezvous swarm, public by construction, is offered it at once.
func TestOfferWithoutMetadata(t *testing.T) {
	a, _ := seedEngine(t, time.Hour)
	b, _ := seedEngine(t, time.Hour)
	ih := metainfo.Hash{1, 2, 3}
	ha, err := a.AddInfoHash(ih)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.AddInfoHash(ih); err != nil {
		t.Fatal(err)
	}
	if _, err := a.AddTrustedPeerEngine(ih, b); err != nil {
		t.Fatal(err)
	}
	eventually(t, 20*time.Second, "connected", func() bool { return len(ha.T.PeerConns()) > 0 })
	time.Sleep(300 * time.Millisecond)
	if a.SwarmSearch().KnownPeers()+b.SwarmSearch().KnownPeers() != 0 {
		t.Fatal("a connection of an unknown torrent was tracked for sn_search")
	}
	rv := metainfo.Hash{9, 9}
	for _, e := range []*Engine{a, b} {
		if _, err := e.AddRendezvous(rv, false); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := a.AddTrustedPeerEngine(rv, b); err != nil {
		t.Fatal(err)
	}
	eventually(t, 20*time.Second, "rendezvous peers negotiate", func() bool { return a.SwarmSearch().CapablePeerCount() > 0 })
}

// A companion pointer naming a torrent the user added must not mark it public.
func TestCompanionPointerCannotUnlockMagnet(t *testing.T) {
	e, _ := seedEngine(t, time.Hour)
	ih := metainfo.Hash{4, 5}
	if _, err := e.AddInfoHash(ih); err != nil {
		t.Fatal(err)
	}
	if _, err := e.addCompanionInfoHash(ih); err != nil {
		t.Fatal(err)
	}
	if _, err := e.AddRendezvous(ih, false); err != nil {
		t.Fatal(err)
	}
	if e.deferred.public[ih] {
		t.Fatal("the user's magnet was marked public")
	}
}

func TestRedialAddr(t *testing.T) {
	for _, c := range []struct {
		remote string
		listen int
		ok     bool
	}{{"1.2.3.4:5000", 5000, true}, {"[2001:db8::1]:5000", 5000, true}, {"1.2.3.4:41000", 5000, false}, {"1.2.3.4:0", 0, false}, {"host:5000", 5000, false}, {"junk", 1, false}} {
		if got := redialAddr(c.remote, c.listen); (got != nil) != c.ok {
			t.Errorf("redialAddr(%q, %d) = %v, want ok=%v", c.remote, c.listen, got, c.ok)
		}
	}
}

// Two nodes that open the same magnet hold the extension back from each other.
// They still end up negotiating it once a third peer has given them the metadata,
// whichever of the two gets it first: the dialer (which redials, and retries when
// the other had no metadata yet) or the dialed one (which waits for the dialer).
func TestTwoMagnetsEndUpNegotiating(t *testing.T) {
	for _, first := range []int{0, 1} {
		mi, _ := multiTorrent(t, "twomagnets", false)
		ih := mi.HashInfoBytes()
		nodes, hs := make([]*Engine, 2), make([]*Handle, 2)
		for i := range nodes {
			nodes[i], _ = seedEngine(t, time.Hour)
			nodes[i].deferred.retryDelay = time.Second
			h, err := nodes[i].AddInfoHash(ih)
			if err != nil {
				t.Fatal(err)
			}
			hs[i] = h
		}
		if _, err := nodes[0].AddTrustedPeerEngine(ih, nodes[1]); err != nil {
			t.Fatal(err)
		}
		eventually(t, 20*time.Second, "connected", func() bool { return len(hs[0].T.PeerConns()) > 0 && len(hs[1].T.PeerConns()) > 0 })
		seed, _ := seedEngine(t, time.Hour)
		addMeta(t, seed, mi)
		metadataFrom(t, nodes[first], hs[first], seed, "metadata from the third peer")
		if first == 1 {
			metadataFrom(t, nodes[0], hs[0], seed, "metadata at the dialer")
		}
		_ = seed.Close() // from here on only the two of them can count as capable
		eventually(t, 30*time.Second, "the two magnets to negotiate", func() bool {
			return nodes[0].SwarmSearch().CapablePeerCount() > 0 && nodes[1].SwarmSearch().CapablePeerCount() > 0
		})
	}
}

// metadataFrom connects e to seed until h has its metadata. It dials again every
// second: the library forgets a peer whose dial fails, which happens on a busy machine.
func metadataFrom(t *testing.T, e *Engine, h *Handle, seed *Engine, what string) {
	t.Helper()
	var last time.Time
	eventually(t, 20*time.Second, what, func() bool {
		if h.T.Info() == nil && time.Since(last) > time.Second {
			last = time.Now()
			if _, err := e.AddTrustedPeerEngine(h.T.InfoHash(), seed); err != nil {
				t.Fatal(err)
			}
		}
		return h.T.Info() != nil
	})
}
