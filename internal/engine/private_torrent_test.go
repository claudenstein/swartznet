package engine

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/anacrolix/torrent"

	"github.com/swartznet/swartznet/contracts/ltepwire"
	"github.com/swartznet/swartznet/internal/indexer"
	"github.com/swartznet/swartznet/internal/swarmsearch"
)

func indexedEngine(t *testing.T) (*Engine, *indexer.Index) {
	t.Helper()
	e := layerDEngine(t, nil)
	idx, err := indexer.Open(filepath.Join(t.TempDir(), "index"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = idx.Close() })
	e.SetIndex(idx)
	setTestSigner(t, e)
	return e, idx
}

// TestPrivateTorrentStaysLocal: a BEP-27 private torrent must remain findable in
// the owner's own search but never be minted into Aggregate records, published
// to Layer D, exported in a companion index, or answered over sn_search.
func TestPrivateTorrentStaysLocal(t *testing.T) {
	e, idx := indexedEngine(t)
	miP, _ := multiTorrent(t, "privatealpha", true)
	miQ, _ := multiTorrent(t, "publicbeta", false)
	hp := addMeta(t, e, miP)
	hq := addMeta(t, e, miQ)
	// autoIndex mints, publishes and THEN writes the doc, so a visible doc means
	// the earlier steps already ran.
	eventually(t, 15*time.Second, "docs written", func() bool {
		r1, _ := idx.Search(indexer.SearchRequest{Query: "privatealpha"})
		return r1 != nil && r1.Total > 0 && idx.IsShareable(hq.InfoHashHex())
	})

	// Owner's local search still finds the private torrent.
	if r, err := idx.Search(indexer.SearchRequest{Query: "privatealpha"}); err != nil || r.Total == 0 {
		t.Fatalf("private torrent missing from the owner's local search: %v %+v", err, r)
	}
	if idx.IsShareable(hp.InfoHashHex()) {
		t.Error("private torrent reported shareable")
	}

	// No Aggregate record for it; the public control was minted.
	pIH, qIH := hp.T.InfoHash(), hq.T.InfoHash()
	var sawPublic bool
	for _, r := range e.RecordCache().Snapshot() {
		if r.Ih == pIH {
			t.Fatalf("private torrent minted into an Aggregate record: %+v", r)
		}
		if r.Ih == qIH {
			sawPublic = true
		}
	}
	if !sawPublic {
		t.Fatal("control: the public torrent was not minted")
	}

	// Not published to Layer D (publisher queue is FIFO: once the public control
	// shows, anything submitted for the private one earlier would have shown).
	eventually(t, 15*time.Second, "public keyword published", func() bool {
		for _, k := range e.PublisherStatus().Keywords {
			if k.Keyword == "publicbeta" {
				return true
			}
		}
		return false
	})
	for _, k := range e.PublisherStatus().Keywords {
		if k.Keyword == "privatealpha" {
			t.Fatal("private torrent keyword published to Layer D")
		}
	}

	// publishTorrent itself refuses a private handle (defence in depth behind
	// autoIndex): submit it directly, then a public marker behind it.
	e.publishTorrent(hp)
	miG, _ := multiTorrent(t, "publicgamma", false)
	hg := addMeta(t, e, miG)
	e.publishTorrent(hg)
	eventually(t, 15*time.Second, "marker published", func() bool {
		for _, k := range e.PublisherStatus().Keywords {
			if k.Keyword == "publicgamma" {
				return true
			}
		}
		return false
	})
	for _, k := range e.PublisherStatus().Keywords {
		if k.Keyword == "privatealpha" {
			t.Fatal("publishTorrent submitted a private torrent")
		}
	}

	// Not exported to the companion index.
	docs, err := idx.AllTorrentDocs()
	if err != nil {
		t.Fatal(err)
	}
	var sawQ bool
	for _, d := range docs {
		if d.InfoHash == hp.InfoHashHex() {
			t.Fatal("private torrent exported by AllTorrentDocs (companion index)")
		}
		sawQ = sawQ || d.InfoHash == hq.InfoHashHex()
	}
	if !sawQ {
		t.Fatal("control: public torrent missing from AllTorrentDocs")
	}

	// Not answered over sn_search.
	s := &indexerSearcher{idx: idx, isPrivate: e.isPrivateInfoHash}
	if _, hits, err := s.SearchLocal(swarmsearch.LocalQuery{Q: "privatealpha", Limit: 10}); err != nil || len(hits) != 0 {
		t.Fatalf("sn_search answered a private torrent: %v %+v", err, hits)
	}
	if _, hits, err := s.SearchLocal(swarmsearch.LocalQuery{Q: "publicbeta", Limit: 10}); err != nil || len(hits) == 0 {
		t.Fatalf("control: public torrent not answered: %v %+v", err, hits)
	}
	// Restricted to nothing answers nothing; restricted to the private torrent
	// still withholds it.
	for _, only := range [][]string{nil, {hp.InfoHashHex()}} {
		for _, q := range []string{"publicbeta", "privatealpha"} {
			_, hits, err := s.SearchLocal(swarmsearch.LocalQuery{Q: q, Limit: 10, Restrict: true, InfoHashes: only})
			if err != nil || len(hits) != 0 {
				t.Fatalf("restricted to %v, %q answered: %v %+v", only, q, err, hits)
			}
		}
	}
	var _ swarmsearch.LocalSearcher = s
}

// TestLiveHandleGatesSnSearchEvenWithoutFlag: an index document written before
// the private flag existed must not be served for a torrent the node knows is
// private.
func TestLiveHandleGatesSnSearchEvenWithoutFlag(t *testing.T) {
	e, idx := indexedEngine(t)
	mi, _ := multiTorrent(t, "legacydoc", true)
	h := addMeta(t, e, mi)
	eventually(t, 15*time.Second, "doc", func() bool {
		r, _ := idx.Search(indexer.SearchRequest{Query: "legacydoc"})
		return r != nil && r.Total > 0
	})
	// Even a doc explicitly (wrongly) marked public is filtered by the live check.
	if err := idx.IndexTorrent(indexer.TorrentDoc{InfoHash: h.InfoHashHex(), Name: "legacydoc"}); err != nil {
		t.Fatal(err)
	}
	if !e.isPrivateInfoHash(h.InfoHashHex()) {
		t.Fatal("live handle not reported private")
	}
	s := &indexerSearcher{idx: idx, isPrivate: e.isPrivateInfoHash}
	if _, hits, _ := s.SearchLocal(swarmsearch.LocalQuery{Q: "legacydoc", Limit: 10}); len(hits) != 0 {
		t.Fatalf("served a private torrent: %+v", hits)
	}
}

func trackedConns(e *Engine) int {
	e.swarmPeers.mu.RLock()
	defer e.swarmPeers.mu.RUnlock()
	n := 0
	for _, l := range e.swarmPeers.conns {
		n += len(l)
	}
	return n
}

// TestPrivateSwarmIsNotAdvertisedOrGossiped: connections of a private torrent
// are not registered for sn_search (so never queried nor gossiped through
// sn_peers), including when the flag only becomes known after the metadata
// arrives (magnet add). A public torrent is the control.
func TestPrivateSwarmIsNotAdvertisedOrGossiped(t *testing.T) {
	for _, tc := range []struct {
		name    string
		private bool
		viaHash bool // leech knows only the infohash, learns the flag from metadata
	}{
		{"private-metainfo", true, false},
		{"private-magnet", true, true},
		{"public-control", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			seed, _ := seedEngine(t, time.Hour)
			leech, _ := seedEngine(t, time.Hour)
			lidx, err := indexer.Open(filepath.Join(t.TempDir(), "index"))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = lidx.Close() })
			leech.SetIndex(lidx)
			mi, _ := multiTorrent(t, "swarm"+tc.name, tc.private)
			// Nobody has the data: once both sides are complete the client drops the
			// connection, and the checks below would depend on winning that race.
			addMeta(t, seed, mi)
			var h *Handle
			if tc.viaHash {
				h, err = leech.AddInfoHash(mi.HashInfoBytes())
				if err != nil {
					t.Fatal(err)
				}
			} else {
				h = addMeta(t, leech, mi)
			}
			ih := mi.HashInfoBytes()
			if _, err := leech.AddTrustedPeerEngine(ih, seed); err != nil {
				t.Fatal(err)
			}
			if _, err := seed.AddTrustedPeerEngine(ih, leech); err != nil {
				t.Fatal(err)
			}
			var pcs []*torrent.PeerConn // kept: the conn may close again later
			eventually(t, 30*time.Second, "connected with metadata", func() bool {
				pcs = h.T.PeerConns()
				return h.T.Info() != nil && len(pcs) > 0
			})
			// Let the metadata-triggered purge (autoIndex) run before judging.
			eventually(t, 15*time.Second, "autoIndex ran", func() bool {
				return isIndexed(leech, h)
			})
			if tc.private {
				if n := trackedConns(leech) + trackedConns(seed); n != 0 {
					t.Fatalf("private swarm conns tracked for sn_search: %d", n)
				}
				// Even a private conn that did get tracked is not "in common".
				tr := newPeerTracker()
				tr.add("x", pcs[0])
				if got := tr.infoHashes("x"); len(got) != 0 {
					t.Fatalf("private torrent offered as in common: %v", got)
				}
			} else {
				eventually(t, 15*time.Second, "public conns tracked", func() bool {
					return trackedConns(leech) > 0
				})
				assertInCommonAnswered(t, leech, h)
			}
		})
	}
}

// isIndexed reports whether autoIndex has passed its metadata gate and written
// (or skipped) the torrent doc.
func isIndexed(e *Engine, h *Handle) bool {
	idx := e.Index()
	if idx == nil {
		return false
	}
	r, err := idx.Search(indexer.SearchRequest{Query: "infohash:" + h.InfoHashHex()})
	return err == nil && r != nil && r.Total > 0
}

// assertInCommonAnswered pins the engine wiring of ShareLocal level 1 (the
// wire-level scenario that also covers it does not run in CI's main job): a
// connected peer gets a result frame, not the "searcher_disabled" reject.
func assertInCommonAnswered(t *testing.T, e *Engine, h *Handle) {
	t.Helper()
	var addr string
	eventually(t, 15*time.Second, "a tracked conn listed as in common", func() bool {
		e.swarmPeers.mu.RLock()
		for a := range e.swarmPeers.conns {
			addr = a
		}
		e.swarmPeers.mu.RUnlock()
		got := e.swarmPeers.infoHashes(addr)
		return len(got) > 0 && got[0] == h.InfoHashHex()
	})
	e.SetSharing(ltepwire.Sharing{ShareLocal: 1, FileHits: true, ContentHits: true})
	q, err := ltepwire.EncodeQuery(ltepwire.Query{TxID: 1, Q: "anything"})
	if err != nil {
		t.Fatal(err)
	}
	mt := -1
	e.SwarmSearch().HandleMessage(addr, q, func(b []byte) error { mt, _ = ltepwire.PeekMsgType(b); return nil })
	if mt != ltepwire.MsgTypeResult {
		t.Fatalf("level 1 replied with msg_type %d, want a result", mt)
	}
}
