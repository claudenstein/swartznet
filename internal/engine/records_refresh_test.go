package engine

import (
	"testing"
	"time"
)

// TestOwnRecordsKeepStableTimestamp: records are stamped from a persisted
// per-torrent time, not time.Now() on every mint, so a restart reproduces the
// same ElementIDs instead of making every peer re-reconcile the whole set.
func TestOwnRecordsKeepStableTimestamp(t *testing.T) {
	e := layerDEngine(t, nil)
	setTestSigner(t, e)
	mi, _ := multiTorrent(t, "stablestamp", false)
	h := addMeta(t, e, mi)
	eventually(t, 15*time.Second, "autoIndex mint", func() bool { return e.RecordCache().Len() > 0 })

	stamp := time.Now().Add(-72 * time.Hour).Unix()
	h.mu.Lock()
	h.mintedAt = stamp
	h.mu.Unlock()
	for _, r := range e.RecordCache().Snapshot() {
		e.RecordCache().Remove(r.ElementID())
	}
	e.mintAggregateRecords(h)
	recs := e.RecordCache().Snapshot()
	if len(recs) == 0 {
		t.Fatal("nothing minted")
	}
	for _, r := range recs {
		if r.T != stamp {
			t.Fatalf("record stamped %d, want the persisted %d", r.T, stamp)
		}
	}
	n := e.RecordCache().Len()
	e.mintAggregateRecords(h) // idempotent: same IDs, no growth
	if e.RecordCache().Len() != n {
		t.Fatalf("re-mint changed the record set: %d -> %d", n, e.RecordCache().Len())
	}

	// The stamp is persisted with the session entry.
	e.persistState(h)
	for _, ent := range e.sess.list() {
		if ent.InfoHash == h.InfoHashHex() && ent.MintedAt != stamp {
			t.Fatalf("session MintedAt = %d, want %d", ent.MintedAt, stamp)
		}
	}
}

// TestOwnRecordsAreRefreshedBeforeTheyExpire: the age prune drops every record
// older than 30 days and nothing re-minted our own, so a long-running node
// stopped serving its records. They are re-minted once past half the max age.
func TestOwnRecordsAreRefreshedBeforeTheyExpire(t *testing.T) {
	e := layerDEngine(t, nil)
	setTestSigner(t, e)
	mi, _ := multiTorrent(t, "refreshme", false)
	h := addMeta(t, e, mi)
	eventually(t, 15*time.Second, "autoIndex mint", func() bool { return e.RecordCache().Len() > 0 })

	old := time.Now().Add(-20 * 24 * time.Hour).Unix() // past half of the 30 d max age
	h.mu.Lock()
	h.mintedAt = old
	h.mu.Unlock()
	for _, r := range e.RecordCache().Snapshot() {
		e.RecordCache().Remove(r.ElementID())
	}
	e.refreshOwnRecords()

	recs := e.RecordCache().Snapshot()
	if len(recs) == 0 {
		t.Fatal("own records were not re-minted")
	}
	cutoff := time.Now().Add(-DefaultRecordCacheMaxAge).Unix()
	for _, r := range recs {
		if r.T <= old {
			t.Fatalf("record keeps the stale stamp %d", r.T)
		}
	}
	if n := e.RecordCache().PruneOlderThan(cutoff); n != 0 {
		t.Fatalf("freshly refreshed records were pruned (%d)", n)
	}

	// A fresh-enough stamp is left alone (no ID churn).
	h.mu.Lock()
	h.mintedAt = time.Now().Add(-24 * time.Hour).Unix()
	fresh := h.mintedAt
	h.mu.Unlock()
	e.refreshOwnRecords()
	if got := h.getMintedAt(); got != fresh {
		t.Fatalf("a fresh stamp was changed: %d -> %d", fresh, got)
	}
}
