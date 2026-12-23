package engine

import (
	"testing"
	"time"
)

// Two complete nodes stay connected, because they can search each other; on a
// private torrent, where sn_search is never offered, the idle connection is closed.
func TestMutuallyCompleteConnections(t *testing.T) {
	for _, private := range []bool{false, true} {
		a, _ := seedEngine(t, time.Hour)
		b, _ := seedEngine(t, time.Hour)
		mi, content := multiTorrent(t, "bothdone", private)
		ha, err := a.AddTorrentMetaInfoSeedFrom(mi, content)
		if err != nil {
			t.Fatal(err)
		}
		hb, err := b.AddTorrentMetaInfoSeedFrom(mi, content)
		if err != nil {
			t.Fatal(err)
		}
		eventually(t, 20*time.Second, "both complete", func() bool { return ha.T.Complete().Bool() && hb.T.Complete().Bool() })
		if _, err := a.AddTrustedPeerEngine(mi.HashInfoBytes(), b); err != nil {
			t.Fatal(err)
		}
		if !private {
			eventually(t, 20*time.Second, "sn_search between complete nodes", func() bool {
				return a.SwarmSearch().CapablePeerCount() > 0 && b.SwarmSearch().CapablePeerCount() > 0
			})
			idle := a.sweepMutual(nil)
			a.sweepMutual(idle)
			if len(idle) != 0 || len(ha.T.PeerConns()) == 0 {
				t.Fatal("a connection to a search peer was dropped")
			}
			continue
		}
		eventually(t, 20*time.Second, "the idle connection to be seen", func() bool {
			idle := a.sweepMutual(nil)
			if len(idle) == 0 {
				return false
			}
			a.sweepMutual(idle)
			return true
		})
		eventually(t, 20*time.Second, "the idle connection to close", func() bool { return len(ha.T.PeerConns()) == 0 })
	}
}
