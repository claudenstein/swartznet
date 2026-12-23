package dhtindex

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/swartznet/swartznet/contracts/dhtschema"
)

// Manifest is the persistent record of every keyword this node publishes, plus
// the hits inside each. BEP-44 has no incremental update, so the full hit list
// is held locally and the whole value is re-published on every change; the
// refresh ticker re-announces before the 2h expiry. The on-disk form is JSON
// (forward-compatible reads over a compact wire).
type Manifest struct {
	mu sync.Mutex

	// path is the on-disk path; empty for in-memory test manifests.
	path string

	// Entries is the keyword → *ManifestEntry map. Exported for test
	// inspection; every present key maps to a non-nil entry post-load.
	Entries map[string]*ManifestEntry `json:"entries"`
}

// ManifestEntry is one keyword's published state.
type ManifestEntry struct {
	Hits          []dhtschema.KeywordHit `json:"hits"`
	LastPublished time.Time              `json:"last_published"`
	LastError     string                 `json:"last_error,omitempty"`
	PublishCount  int                    `json:"publish_count"`
}

// LoadOrCreateManifest reads a manifest if it exists, else returns an empty one
// bound to path so the next Save persists there. An empty path yields an
// in-memory manifest (Save is a no-op).
func LoadOrCreateManifest(path string) (*Manifest, error) {
	m := &Manifest{path: path, Entries: make(map[string]*ManifestEntry)}
	if path == "" {
		return m, nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, fmt.Errorf("dhtindex: mkdir manifest dir: %w", err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return m, nil
		}
		return nil, fmt.Errorf("dhtindex: read manifest: %w", err)
	}
	if err := json.Unmarshal(raw, m); err != nil {
		return nil, fmt.Errorf("dhtindex: parse manifest: %w", err)
	}
	if m.Entries == nil {
		m.Entries = make(map[string]*ManifestEntry)
	}
	// Drop JSON-null entries (a hand-edited or truncated file) so the
	// "every key maps to a non-nil entry" invariant holds.
	for k, v := range m.Entries {
		if v == nil || len(k) > dhtschema.MaxSaltBytes {
			delete(m.Entries, k) // null, or an unpublishable (over-cap) keyword
		}
	}
	m.path = path
	return m, nil
}

// Save serialises the manifest atomically (tempfile + rename). No-op for an
// in-memory manifest.
func (m *Manifest) Save() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.path == "" {
		return nil
	}
	raw, err := json.MarshalIndent(struct {
		Entries map[string]*ManifestEntry `json:"entries"`
	}{Entries: m.Entries}, "", "  ")
	if err != nil {
		return fmt.Errorf("dhtindex: marshal manifest: %w", err)
	}
	tmp := m.path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return fmt.Errorf("dhtindex: write manifest tmp: %w", err)
	}
	if err := os.Rename(tmp, m.path); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("dhtindex: rename manifest: %w", err)
	}
	return nil
}

// AddHit appends or updates a hit under keyword. A hit with a matching
// infohash is replaced and moved to the newest position (so seeders/name stay
// fresh and it is the last to be evicted). AddHit keeps the encoded
// entry under MaxValueBytes by evicting the OLDEST hit while the estimated
// encoded size would exceed the cap — a replacement can be larger than what it
// displaced, so eviction runs even without a net count change. Returns the hit
// count after the update.
func (m *Manifest) AddHit(keyword string, hit dhtschema.KeywordHit) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if keyword == "" {
		return 0, errors.New("dhtindex: empty keyword")
	}
	entry, ok := m.Entries[keyword]
	if !ok || entry == nil {
		entry = &ManifestEntry{}
		m.Entries[keyword] = entry
	}
	// Move-to-back: a refreshed hit becomes the newest, so front-eviction below
	// really is least-recently-published and can never drop the hit just added.
	kept := entry.Hits[:0]
	for _, h := range entry.Hits {
		if string(h.IH) != string(hit.IH) {
			kept = append(kept, h)
		}
	}
	entry.Hits = append(kept, hit)
	// Evict the oldest hits until the value fits — but NEVER drop the last hit.
	// A single over-cap hit means a pathologically long cached name; truncate the
	// name to fit rather than leaving an empty list, which would publish a useless
	// empty BEP-44 item and make the torrent undiscoverable under its own keyword.
	for len(entry.Hits) > 1 && dhtschema.EstimateValueSize(dhtschema.KeywordValue{Hits: entry.Hits}) > dhtschema.MaxValueBytes {
		entry.Hits = entry.Hits[1:]
	}
	if len(entry.Hits) == 1 {
		entry.Hits[0] = fitHitToCap(entry.Hits[0])
	}
	return len(entry.Hits), nil
}

// fitHitToCap trims a hit's cached name until a single-hit KeywordValue fits
// under the BEP-44 size cap. An infohash-only hit (empty name) is tiny, so this
// always converges to a publishable, still-discoverable hit.
//
// The trim is RUNE-BOUNDARY-SAFE: cutting at an arbitrary byte can split a
// multi-byte UTF-8 rune, and the resulting name is arbitrary bytes on the wire
// (bencode is byte-safe, so nothing breaks, but a reader rendering it shows
// mojibake). We back off the cut point to the nearest rune boundary, matching
// the ltepwire name-truncation discipline.
func fitHitToCap(h dhtschema.KeywordHit) dhtschema.KeywordHit {
	for len(h.N) > 0 && dhtschema.EstimateValueSize(dhtschema.KeywordValue{Hits: []dhtschema.KeywordHit{h}}) > dhtschema.MaxValueBytes {
		h.N = shrinkRuneSafe(h.N) // ~25% per pass, cut on a rune boundary; converges in a few steps
	}
	return h
}

// shrinkRuneSafe cuts s to ~75% of its length, backing the cut point off to the
// nearest preceding rune boundary so no multi-byte rune is split. Falls back to
// a hard byte cut only for a pathological non-UTF-8 tail (where there is no rune
// boundary to honor).
func shrinkRuneSafe(s string) string {
	cut := len(s) * 3 / 4
	if cut >= len(s) {
		return s
	}
	// Back off to a rune boundary: if the byte at cut is a UTF-8 continuation
	// byte (0b10xxxxxx), step back to the start of that rune.
	for cut > 0 && cut < len(s) && s[cut]&0xC0 == 0x80 {
		cut--
	}
	if !utf8.ValidString(s[:cut]) {
		// Non-UTF-8 input: keep the byte cut (nothing better to honor).
		return s[:cut]
	}
	return s[:cut]
}

// RemoveAllHits scrubs infohash from every keyword. Emptied entries are dropped
// so refresh never re-announces an empty value and the manifest stays bounded
// for a long-running publisher. Returns the number of keyword entries touched.
func (m *Manifest) RemoveAllHits(infohash []byte) int {
	if len(infohash) == 0 {
		return 0
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	touched := 0
	for keyword, entry := range m.Entries {
		if entry == nil {
			delete(m.Entries, keyword)
			continue
		}
		hadIt := false
		out := entry.Hits[:0]
		for _, h := range entry.Hits {
			if string(h.IH) == string(infohash) {
				hadIt = true
				continue
			}
			out = append(out, h)
		}
		entry.Hits = out
		if hadIt {
			touched++
		}
		if len(entry.Hits) == 0 {
			delete(m.Entries, keyword)
		}
	}
	return touched
}

// Snapshot returns a deep copy of every entry so the publisher worker can
// iterate without holding the lock across a put traversal.
func (m *Manifest) Snapshot() map[string]*ManifestEntry {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make(map[string]*ManifestEntry, len(m.Entries))
	for k, v := range m.Entries {
		if v == nil {
			continue
		}
		hits := make([]dhtschema.KeywordHit, len(v.Hits))
		copy(hits, v.Hits)
		out[k] = &ManifestEntry{
			Hits:          hits,
			LastPublished: v.LastPublished,
			LastError:     v.LastError,
			PublishCount:  v.PublishCount,
		}
	}
	return out
}

// MarkPublished records a successful publish: sets LastPublished, clears
// LastError, bumps PublishCount.
func (m *Manifest) MarkPublished(keyword string, when time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if entry, ok := m.Entries[keyword]; ok && entry != nil {
		entry.LastPublished = when
		entry.LastError = ""
		entry.PublishCount++
	}
}

// MarkFailed records the most recent publish failure without bumping
// PublishCount (so a stuck keyword does not look "published").
func (m *Manifest) MarkFailed(keyword string, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if entry, ok := m.Entries[keyword]; ok && entry != nil && err != nil {
		entry.LastError = err.Error()
	}
}

// Keywords returns a sorted slice of every keyword. Stable iteration for tests
// and status.
func (m *Manifest) Keywords() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]string, 0, len(m.Entries))
	for k := range m.Entries {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
