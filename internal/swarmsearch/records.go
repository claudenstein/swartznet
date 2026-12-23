package swarmsearch

import (
	"strings"
	"sync"

	"github.com/swartznet/swartznet/contracts/ltepwire"
	"github.com/swartznet/swartznet/contracts/record"
)

// LocalRecord is a signed keyword→infohash record. It aliases the frozen
// contracts/record.Record so the ElementID/signature contracts have a single
// source of truth (swarmsearch imports the stdlib-only contract, not the
// engine/indexer/companion packages).
type LocalRecord = record.Record

// RecordSource supplies the local records a sync responder reconciles against
// (snapshotted once per sync_begin). nil = no records.
type RecordSource interface {
	LocalRecords(filter ltepwire.SyncFilter) ([]LocalRecord, error)
}

// RecordSink absorbs records decoded from a peer during sync.
type RecordSink interface {
	Add(r LocalRecord)
}

// PublisherObserver is notified once per distinct publisher pubkey seen in a
// valid synced record (feeds Layer-D indexer discovery in a later slice).
type PublisherObserver interface {
	NotePublisherSeen(pubkey [32]byte)
}

// ForeignSink is the optional RecordSink extension for records that arrived
// from a peer. A sink that implements it lets the protocol mark them as
// foreign (quota'd, evicted before locally minted records).
type ForeignSink interface {
	AddForeign(r LocalRecord) bool
}

// RecordCache is an in-memory, capped store of signed records. It serves as
// both the RecordSource and RecordSink. Safe for concurrent use.
//
// Two classes of record: LOCAL (Add: minted by this node) and FOREIGN
// (AddForeign: received from a peer during sync). Peers sign records with
// free throwaway keys, so a foreign record must never push out a local one:
// at the cap, foreign records are evicted first, and a foreign record is
// refused when only local ones remain. Foreign records are also limited per
// publisher key.
type RecordCache struct {
	mu        sync.Mutex
	m         map[[32]byte]LocalRecord // keyed by record.ElementID
	foreign   map[[32]byte]bool        // ids that came from AddForeign
	perPub    map[[32]byte]int         // foreign record count per publisher key
	locOrder  [][32]byte               // FIFO of local ids (may hold stale ids)
	forOrder  [][32]byte               // FIFO of foreign ids (may hold stale ids)
	max       int                      // 0 = unlimited
	maxPerPub int                      // 0 = max/10 (when max>0), else explicit
}

// NewRecordCache builds an empty cache (unlimited until SetMaxRecords).
func NewRecordCache() *RecordCache {
	return &RecordCache{
		m:       make(map[[32]byte]LocalRecord),
		foreign: make(map[[32]byte]bool),
		perPub:  make(map[[32]byte]int),
	}
}

// SetMaxRecords sets the cap (0 = unlimited). Lowering the cap does not
// proactively evict; the next Add drains toward the cap.
func (c *RecordCache) SetMaxRecords(n int) {
	c.mu.Lock()
	c.max = n
	c.mu.Unlock()
}

// SetMaxPerPublisher sets how many FOREIGN records one publisher key may hold
// (0 = a tenth of the cap, no limit when the cap is unlimited).
func (c *RecordCache) SetMaxPerPublisher(n int) {
	c.mu.Lock()
	c.maxPerPub = n
	c.mu.Unlock()
}

// MaxRecords returns the cap.
func (c *RecordCache) MaxRecords() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.max
}

// Len returns the record count.
func (c *RecordCache) Len() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.m)
}

// dropLocked removes id from every index. Caller holds c.mu.
func (c *RecordCache) dropLocked(id [32]byte) {
	r, ok := c.m[id]
	if !ok {
		return
	}
	delete(c.m, id)
	if c.foreign[id] {
		delete(c.foreign, id)
		if c.perPub[r.Pk]--; c.perPub[r.Pk] <= 0 {
			delete(c.perPub, r.Pk)
		}
	}
}

// evictLocked frees one slot, popping the oldest live id of the given class.
func (c *RecordCache) evictLocked(foreign bool) bool {
	q := &c.locOrder
	if foreign {
		q = &c.forOrder
	}
	for len(*q) > 0 {
		head := (*q)[0]
		*q = (*q)[1:]
		if _, live := c.m[head]; live && c.foreign[head] == foreign {
			c.dropLocked(head)
			return true
		}
	}
	return false
}

// Add inserts or overwrites a LOCAL record (one this node minted). Idempotent
// on ElementID (a re-signed record replaces without a new order entry). At cap
// it evicts a foreign record first, and only then the oldest local one. A
// foreign copy of the same record is promoted to local.
func (c *RecordCache) Add(r LocalRecord) {
	id := r.ElementID()
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, exists := c.m[id]; exists {
		if c.foreign[id] {
			c.dropLocked(id)
		} else {
			c.m[id] = r
			return
		}
	}
	if c.max > 0 && len(c.m) >= c.max {
		if !c.evictLocked(true) {
			c.evictLocked(false)
		}
	}
	c.m[id] = r
	c.locOrder = append(c.locOrder, id)
}

// AddForeign inserts a record received from a peer. It returns false when the
// record was refused: its publisher is over quota, or the cache is full of
// local records. A record already present (local or foreign) is left alone.
func (c *RecordCache) AddForeign(r LocalRecord) bool {
	id := r.ElementID()
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, exists := c.m[id]; exists {
		return true
	}
	quota := c.maxPerPub
	if quota <= 0 && c.max > 0 {
		quota = c.max / 10
		if quota < 1 {
			quota = 1
		}
	}
	if quota > 0 && c.perPub[r.Pk] >= quota {
		return false
	}
	if c.max > 0 && len(c.m) >= c.max && !c.evictLocked(true) {
		return false
	}
	c.m[id] = r
	c.foreign[id] = true
	c.perPub[r.Pk]++
	c.forOrder = append(c.forOrder, id)
	return true
}

// Get returns a record by ElementID.
func (c *RecordCache) Get(id [32]byte) (LocalRecord, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	r, ok := c.m[id]
	return r, ok
}

// Remove drops a record by ElementID.
func (c *RecordCache) Remove(id [32]byte) {
	c.mu.Lock()
	c.dropLocked(id)
	c.mu.Unlock()
}

// PruneOlderThan drops every record with T strictly less than cutoff, returning
// how many were removed.
func (c *RecordCache) PruneOlderThan(cutoff int64) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := 0
	for id, r := range c.m {
		if r.T < cutoff {
			c.dropLocked(id)
			n++
		}
	}
	// Compact the FIFO order slices so they do not grow unbounded across
	// long-lived age-pruning (stale ids are otherwise only skipped at cap).
	if n > 0 {
		compact := func(q [][32]byte, foreign bool) [][32]byte {
			kept := q[:0]
			for _, id := range q {
				if _, live := c.m[id]; live && c.foreign[id] == foreign {
					kept = append(kept, id)
				}
			}
			return kept
		}
		c.locOrder = compact(c.locOrder, false)
		c.forOrder = compact(c.forOrder, true)
	}
	return n
}

// Snapshot returns a copy of all records.
func (c *RecordCache) Snapshot() []LocalRecord {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]LocalRecord, 0, len(c.m))
	for _, r := range c.m {
		out = append(out, r)
	}
	return out
}

// LocalRecords returns the records matching filter (conjunctive; zero filter =
// all).
func (c *RecordCache) LocalRecords(filter ltepwire.SyncFilter) ([]LocalRecord, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]LocalRecord, 0)
	for _, r := range c.m {
		if matchFilter(r, filter) {
			out = append(out, r)
		}
	}
	return out, nil
}

func matchFilter(r LocalRecord, f ltepwire.SyncFilter) bool {
	if len(f.Pubkeys) > 0 {
		found := false
		for _, pk := range f.Pubkeys {
			if len(pk) == 32 && [32]byte(pk) == r.Pk {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	if f.Since > 0 && r.T < f.Since { // inclusive floor
		return false
	}
	if f.Prefix != "" && !strings.HasPrefix(r.Kw, f.Prefix) {
		return false
	}
	return true
}

// syncRecordWireSize is the SEMANTIC byte size used for budget accounting (NOT
// the bencoded size): 32(pk)+len(kw)+20(ih)+8(t)+8(pow)+64(sig).
func syncRecordWireSize(r LocalRecord) int { return 32 + len(r.Kw) + 20 + 8 + 8 + 64 }
