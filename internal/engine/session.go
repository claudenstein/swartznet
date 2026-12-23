package engine

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"
)

// sessionEntry is one persisted torrent. The JSON shape is frozen — existing
// session.json files must keep loading.
type sessionEntry struct {
	InfoHash    string `json:"infohash"`
	AddedVia    string `json:"added_via"` // magnet | file | infohash | metainfo
	MagnetURI   string `json:"magnet_uri,omitempty"`
	TorrentFile string `json:"torrent_file,omitempty"` // basename under <DataDir>/torrents/
	Paused      bool   `json:"paused,omitempty"`
	Indexing    bool   `json:"indexing"` // deliberately NOT omitempty
	QueueOrder  int64  `json:"queue_order,omitempty"`
	SignedBy    string `json:"signed_by,omitempty"`
	DataPath    string `json:"data_path,omitempty"`    // seed-from parent directory
	ContentName string `json:"content_name,omitempty"` // real on-disk basename
	// FilePriorities is the user's per-file selection (see encodePriorities);
	// absent = every file Normal, so old manifests load unchanged.
	FilePriorities string `json:"file_priorities,omitempty"`
	// MintedAt is the unix time stamped on this torrent's Aggregate records,
	// kept so a restart re-mints identical ElementIDs.
	MintedAt int64 `json:"minted_at,omitempty"`
}

type sessionFile struct {
	Version  int            `json:"version"`
	Torrents []sessionEntry `json:"torrents"`
}

// session persists the torrent set. DataDir=="" yields an in-memory session
// where every save is a no-op.
type session struct {
	mu          sync.Mutex
	path        string // "" = in-memory
	torrentsDir string // "" = in-memory
	entries     map[string]sessionEntry
}

func newMemorySession() *session {
	return &session{entries: make(map[string]sessionEntry)}
}

// loadSession loads <dataDir>/session.json and prepares <dataDir>/torrents/.
// A missing or empty file is an empty session; corrupt JSON is an error the
// engine downgrades to a warning (never fails New).
func loadSession(dataDir string) (*session, error) {
	if dataDir == "" {
		return newMemorySession(), nil
	}
	s := &session{
		path:        filepath.Join(dataDir, "session.json"),
		torrentsDir: filepath.Join(dataDir, "torrents"),
		entries:     make(map[string]sessionEntry),
	}
	// A nil session return is FATAL to engine.New: without torrents/ no add
	// can persist, so the whole run would silently lose state.
	if err := os.MkdirAll(s.torrentsDir, 0o755); err != nil {
		return nil, fmt.Errorf("engine: mkdir torrents: %w", err)
	}
	raw, err := os.ReadFile(s.path)
	if os.IsNotExist(err) {
		return s, nil
	}
	if err == nil && len(raw) == 0 {
		// A zero-length manifest is what a crash between create and write
		// leaves behind: nothing to preserve, but the user must hear of it.
		return s, errors.New("engine: session file is empty (torrent list lost); starting a new session")
	}
	if err != nil {
		// The session itself (with paths) is still returned so persistence
		// self-heals: the next save rewrites a valid manifest.
		return s, fmt.Errorf("engine: read session: %w", err)
	}
	var f sessionFile
	if err := json.Unmarshal(raw, &f); err != nil {
		// Move the bad manifest aside instead of letting the next save overwrite
		// the only copy of the user's torrent list (never delete user data).
		bak := fmt.Sprintf("%s.corrupt-%d", s.path, time.Now().Unix())
		if rerr := os.Rename(s.path, bak); rerr != nil {
			return s, fmt.Errorf("engine: decode session: %w (could not preserve it: %v)", err, rerr)
		}
		return s, fmt.Errorf("engine: decode session: %w (kept as %s)", err, filepath.Base(bak))
	}
	for _, ent := range f.Torrents {
		if len(ent.InfoHash) != 40 {
			continue // silently drop malformed rows
		}
		s.entries[ent.InfoHash] = ent
	}
	return s, nil
}

// list returns entries sorted by queue_order asc, then infohash asc.
func (s *session) list() []sessionEntry {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]sessionEntry, 0, len(s.entries))
	for _, e := range s.entries {
		out = append(out, e)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].QueueOrder != out[j].QueueOrder {
			return out[i].QueueOrder < out[j].QueueOrder
		}
		return out[i].InfoHash < out[j].InfoHash
	})
	return out
}

// update upserts the entry for infoHash and saves.
//
// TEST-ONLY SURFACE: production write paths deliberately use updateExisting /
// updateGuarded, which never resurrect an entry a concurrent RemoveTorrent
// deleted. update's unconditional upsert survives solely as test scaffolding —
// a future production caller here would reintroduce exactly the resurrection
// bug those two guards were added to prevent. Do not call it from engine code.
func (s *session) update(infoHash string, mut func(*sessionEntry)) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	ent := s.entries[infoHash]
	ent.InfoHash = infoHash
	mut(&ent)
	s.entries[infoHash] = ent
	return s.saveLocked()
}

// updateExisting mutates the entry only if it still exists — background
// writers (the magnet→metainfo upgrade) must never resurrect an entry a
// concurrent RemoveTorrent deleted. Reports whether the entry existed.
func (s *session) updateExisting(infoHash string, mut func(*sessionEntry)) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ent, ok := s.entries[infoHash]
	if !ok {
		return false, nil
	}
	mut(&ent)
	s.entries[infoHash] = ent
	return true, s.saveLocked()
}

// updateGuarded upserts the entry for infoHash UNLESS abort reports the add was
// cancelled (the handle removed). The abort check runs UNDER s.mu, atomically
// with the upsert; RemoveTorrent closes h.removed before its own s.mu-guarded
// remove(), so a create here can never resurrect an entry a concurrent
// RemoveTorrent already deleted. Reports whether the entry was written.
func (s *session) updateGuarded(infoHash string, abort func() bool, mut func(*sessionEntry)) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if abort != nil && abort() {
		return false, nil
	}
	ent := s.entries[infoHash]
	ent.InfoHash = infoHash
	mut(&ent)
	s.entries[infoHash] = ent
	return true, s.saveLocked()
}

// remove deletes the entry, saves, and best-effort removes the .torrent copy.
// It RETURNS the save error (rather than swallowing it) so the caller can surface
// a non-durable removal: if the on-disk session cannot be rewritten (ENOSPC, a
// read-only remount) the in-memory removal still holds for this run, but the
// stale entry survives on disk and would resurrect the torrent on the next
// restart — the caller must at least log that.
func (s *session) remove(infoHash string) error {
	s.mu.Lock()
	ent, ok := s.entries[infoHash]
	delete(s.entries, infoHash)
	err := s.saveLocked()
	dir := s.torrentsDir
	s.mu.Unlock()
	if ok && ent.TorrentFile != "" && dir != "" {
		_ = os.Remove(filepath.Join(dir, ent.TorrentFile))
	}
	return err
}

// saveLocked rewrites the whole file atomically (.tmp+rename). No-op for
// in-memory sessions.
func (s *session) saveLocked() error {
	if s.path == "" {
		return nil
	}
	entries := make([]sessionEntry, 0, len(s.entries))
	for _, e := range s.entries {
		entries = append(entries, e)
	}
	sort.Slice(entries, func(i, j int) bool {
		if entries[i].QueueOrder != entries[j].QueueOrder {
			return entries[i].QueueOrder < entries[j].QueueOrder
		}
		return entries[i].InfoHash < entries[j].InfoHash
	})
	body, err := json.MarshalIndent(sessionFile{Version: 1, Torrents: entries}, "", "  ")
	if err != nil {
		return fmt.Errorf("engine: marshal session: %w", err)
	}
	tmp := s.path + ".tmp"
	if err := writeFileSync(tmp, body); err != nil {
		return fmt.Errorf("engine: write session tmp: %w", err)
	}
	if err := os.Rename(tmp, s.path); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("engine: rename session: %w", err)
	}
	syncDir(filepath.Dir(s.path))
	return nil
}

// writeTorrentCopy stores a byte-exact .torrent copy as <ih>.torrent and
// returns its basename ("" for in-memory sessions).
func (s *session) writeTorrentCopy(infoHash string, raw []byte) (string, error) {
	s.mu.Lock()
	dir := s.torrentsDir
	s.mu.Unlock()
	if dir == "" {
		return "", nil
	}
	name := infoHash + ".torrent"
	dst := filepath.Join(dir, name)
	tmp := dst + ".tmp"
	if err := writeFileSync(tmp, raw); err != nil {
		return "", fmt.Errorf("engine: write torrent copy: %w", err)
	}
	if err := os.Rename(tmp, dst); err != nil {
		_ = os.Remove(tmp)
		return "", fmt.Errorf("engine: rename torrent copy: %w", err)
	}
	syncDir(dir)
	return name, nil
}

// persistAdd records an add. MagnetURI/TorrentFile are written only when
// non-empty so a raced magnet→metainfo upgrade is never clobbered with "".
func (e *Engine) persistAdd(h *Handle, via, magnetURI, torrentFile string) {
	// updateGuarded, NOT update: persistAdd runs after Add releases e.mu, so a
	// concurrent RemoveTorrent on the same infohash can delete the row (or be
	// about to) before this create runs — an unconditional upsert would resurrect
	// it and silently rejoin, on the next restart, a swarm the user left.
	if _, err := e.sess.updateGuarded(h.InfoHashHex(), h.isRemoved, func(ent *sessionEntry) {
		ent.AddedVia = via
		if magnetURI != "" {
			ent.MagnetURI = magnetURI
		}
		if torrentFile != "" {
			ent.TorrentFile = torrentFile
		}
		ent.Indexing = h.isIndexing()
		ent.Paused = h.isPaused()
		ent.QueueOrder = h.getQueueOrder()
		ent.FilePriorities = h.encodePriorities()
		ent.MintedAt = h.getMintedAt()
		if sb := h.SignedBy(); sb != "" {
			ent.SignedBy = sb
		}
	}); err != nil {
		e.log.Warn("engine.session_update_err", "err", err)
	}
}

// persistState records a paused/indexing/queue-order mutation. It uses
// updateExisting, NOT update: a pause/resume/set-indexing request can race a
// concurrent RemoveTorrent (RemoveTorrent releases e.mu between deleting the
// handle and removing the session row), and an unconditional upsert here would
// resurrect the just-removed entry — which then re-adds the torrent on the next
// restart, silently rejoining a swarm the user explicitly left.
func (e *Engine) persistState(h *Handle) {
	if _, err := e.sess.updateExisting(h.InfoHashHex(), func(ent *sessionEntry) {
		ent.Paused = h.isPaused()
		ent.Indexing = h.isIndexing()
		ent.QueueOrder = h.getQueueOrder()
		ent.FilePriorities = h.encodePriorities()
		ent.MintedAt = h.getMintedAt()
	}); err != nil {
		e.log.Warn("engine.session_update_err", "err", err)
	}
}

// writeFileSync writes data and fsyncs it before returning, so a rename of the
// result never publishes a zero-length file after a power loss.
func writeFileSync(path string, data []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}

// syncDir fsyncs a directory so a completed rename is durable. Best effort:
// not every filesystem supports it.
func syncDir(dir string) {
	if d, err := os.Open(dir); err == nil {
		_ = d.Sync()
		_ = d.Close()
	}
}
