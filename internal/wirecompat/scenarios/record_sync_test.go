package scenarios

import (
	"crypto/ed25519"
	"path/filepath"
	"testing"
	"time"

	"github.com/swartznet/swartznet/internal/config"
	"github.com/swartznet/swartznet/internal/wirecompat"
)

// TestRecordSyncBetweenEngines: in the opt-in Aggregate mode two real nodes that
// meet exchange the signed records of everything else they publish.
// In the default mode they only answer syncs, so nothing is exchanged.
func TestRecordSyncBetweenEngines(t *testing.T) {
	if testing.Short() {
		t.Skip("two real engines; run without -short")
	}
	for mode, exchanged := range map[string]bool{"composite": true, "legacy": false} {
		t.Run(mode, func(t *testing.T) {
			c := wirecompat.NewClusterWith(t, 2, func(cfg *config.Config) { cfg.LayerDMode, cfg.Regtest = mode, true })
			keys := [2][32]byte{}
			for i, n := range c.Nodes {
				pub, priv, _ := ed25519.GenerateKey(nil)
				keys[i] = [32]byte(pub)
				n.Eng.SetSigner(priv, keys[i])
				name := []string{"alphaunique", "betaunique"}[i]
				dir := filepath.Join(n.DataDir, "own")
				mi, _ := wirecompat.BuildFixtureBytes(t, dir, name, []byte("own content of "+name))
				if _, err := n.Eng.AddTorrentMetaInfoSeedFrom(mi, filepath.Join(dir, name)); err != nil {
					t.Fatal(err)
				}
			}
			// They meet in a rendezvous swarm: the usual way capable nodes connect,
			// and (unlike two seeds of one torrent) the connection stays up.
			rv := [20]byte{0x5a, 1}
			for _, n := range c.Nodes {
				if _, err := n.Eng.AddRendezvous(rv, false); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := c.Nodes[1].Eng.AddTrustedPeerEngine(rv, c.Nodes[0].Eng); err != nil {
				t.Fatal(err)
			}
			has := func(node int, kw string, pk [32]byte) bool {
				for _, r := range c.Nodes[node].Eng.RecordCache().Snapshot() {
					if r.Kw == kw && r.Pk == pk {
						return true
					}
				}
				return false
			}
			both := func() bool { return has(0, "betaunique", keys[1]) && has(1, "alphaunique", keys[0]) }
			if exchanged {
				waitFor(t, 20*time.Second, "records exchanged both ways", both)
				return
			}
			waitFor(t, 20*time.Second, "peers negotiated", func() bool {
				return c.Nodes[0].Eng.SwarmSearch().CapablePeerCount() > 0
			})
			time.Sleep(2 * time.Second) // eight initiator ticks, had it been running
			if has(0, "betaunique", keys[1]) || has(1, "alphaunique", keys[0]) {
				t.Fatal("the default mode opened a record sync")
			}
		})
	}
}
