package engine

import (
	"testing"

	"github.com/swartznet/swartznet/contracts/ltepwire"
)

// The publisher key a connected peer announces must reach the DHT lookup: else a
// DHT search only ever asks our own key and finds nobody else's torrents.
func TestAnnouncedPublisherReachesDHTLookup(t *testing.T) {
	e := layerDEngine(t, nil)
	pk := [32]byte{1, 2, 3}
	const addr = "8.8.8.8:1000"
	e.SwarmSearch().NotePeerAdded(addr)
	e.SwarmSearch().OnRemoteHandshake(addr, true, 1)
	frame, err := ltepwire.EncodePeerAnnounce(ltepwire.PeerAnnounce{Pk: pk[:]})
	if err != nil {
		t.Fatal(err)
	}
	e.SwarmSearch().HandleMessage(addr, frame, nil)
	for _, i := range e.DHTLookup().Indexers() {
		if i.PubKey == pk {
			if !i.Auto || i.Origin != "8.8.8.8" {
				t.Fatalf("indexer %+v, want auto from 8.8.8.8", i)
			}
			return
		}
	}
	t.Fatal("the announced publisher key is not in the lookup set")
}
