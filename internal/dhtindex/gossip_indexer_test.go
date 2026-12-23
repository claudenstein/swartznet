package dhtindex

import (
	"encoding/binary"
	"testing"
)

func gossipKey(n int) (k [32]byte) {
	binary.BigEndian.PutUint32(k[:], uint32(n)+1)
	return k
}

// A host that announces endless fresh keys only ever replaces its own; honest
// publishers and operator-added keys stay.
func TestGossipIndexersBoundedPerOrigin(t *testing.T) {
	l := NewLookup(nil)
	honest, explicit := gossipKey(1), gossipKey(2)
	l.NoteGossipIndexer(honest, "1.1.1.1")
	l.AddIndexer(explicit, "self")
	for n := 100; n < 600; n++ {
		l.NoteGossipIndexer(gossipKey(n), "6.6.6.6")
	}
	got := map[[32]byte]IndexerInfo{}
	for _, i := range l.Indexers() {
		got[i.PubKey] = i
	}
	if len(got) != maxAutoIndexersPerOrigin+2 {
		t.Fatalf("%d indexers, want %d", len(got), maxAutoIndexersPerOrigin+2)
	}
	if _, ok := got[honest]; !ok {
		t.Fatal("a flooding host evicted an honest publisher")
	}
	if i := got[explicit]; i.Auto || i.Label != "self" {
		t.Fatalf("explicit indexer changed: %+v", i)
	}
	if got[honest].Label != "" {
		t.Fatal("a gossiped indexer must not be labelled (it would show a peer address)")
	}
}

// Announcing a key we already hold explicitly must not demote it.
func TestGossipIndexerKeepsExplicit(t *testing.T) {
	l := NewLookup(nil)
	l.AddIndexer(gossipKey(1), "self")
	l.NoteGossipIndexer(gossipKey(1), "6.6.6.6")
	if i := l.Indexers()[0]; i.Auto || i.Label != "self" || i.Origin != "" {
		t.Fatalf("got %+v", i)
	}
}

// Many hosts together still respect the global cap.
func TestGossipIndexersGlobalCap(t *testing.T) {
	l := NewLookup(nil)
	for n := 0; n < 3*maxAutoIndexers; n++ {
		l.NoteGossipIndexer(gossipKey(n), string(rune('a'+n%50))+"-host")
	}
	if n := len(l.Indexers()); n != maxAutoIndexers {
		t.Fatalf("%d auto indexers, want %d", n, maxAutoIndexers)
	}
}
