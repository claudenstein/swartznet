package engine

import (
	"sort"

	"github.com/anacrolix/torrent"
)

// MaxActiveDownloads reports the queue cap (0 = unlimited).
func (e *Engine) MaxActiveDownloads() int {
	e.promoteMu.Lock()
	defer e.promoteMu.Unlock()
	return e.maxActiveDownloads
}

// SetMaxActiveDownloads sets the cap (negatives clamp to 0 = unlimited) and
// runs a promotion pass. Reducing the cap never demotes active torrents.
func (e *Engine) SetMaxActiveDownloads(n int) {
	if n < 0 {
		n = 0
	}
	e.promoteMu.Lock()
	e.maxActiveDownloads = n
	e.promoteMu.Unlock()
	e.log.Info("engine.max_active_downloads_set", "limit", n)
	e.promoteQueued()
}

// isActive implements the documented slot rule FOR REAL (the legacy never
// inspected file priorities — §6): a torrent is active iff it has any
// non-None file priority AND is not paused AND is not queued AND is not
// complete. Metadata-only torrents count as active (they consume download
// attention); seeding torrents never occupy a slot.
//
// Rendezvous meeting-point swarms and companion bookkeeping torrents NEVER
// occupy a slot: a rendezvous handle is metadata-less by construction (it
// exists only so sn_search peers handshake) and would otherwise count as
// "active" forever, silently starving real downloads against the cap; a
// companion fetch owns its own download lifecycle (the fetcher calls
// DownloadAll), so it must not be queue-managed either.
func (h *Handle) isActive() bool {
	if h.isPaused() || h.isQueued() {
		return false
	}
	if h.isRendezvous() || h.isCompanion() {
		return false
	}
	info := h.T.Info()
	if info == nil {
		return true
	}
	// Active only while a SELECTED file (non-None) is still incomplete. Using
	// BytesMissing here would count deselected files too, so a torrent whose
	// ticked files are all done would hold its slot forever.
	for _, f := range h.T.Files() {
		if f.Priority() != torrent.PiecePriorityNone && f.BytesCompleted() < f.Length() {
			return true
		}
	}
	return false
}

// countActive counts slot-occupying torrents. Caller holds promoteMu.
func (e *Engine) countActive() int { return e.countActiveExcluding(nil) }

// countActiveExcluding is countActive without skip: a handle deciding whether
// IT fits must not count itself against the cap (a resumed torrent would
// otherwise queue behind itself with cap=1).
func (e *Engine) countActiveExcluding(skip *Handle) int {
	n := 0
	for _, h := range e.Torrents() {
		if h != skip && h.isActive() {
			n++
		}
	}
	return n
}

// queueOrActivate activates h under the cap or queues it. Paused handles are
// untouched (Resume re-runs activation). Serialized on promoteMu so
// concurrent autoDownload goroutines from a batch restore cannot
// over-subscribe the cap. (Honest name: this acquires its own locks —
// callers must NOT hold e.mu.)
func (e *Engine) queueOrActivate(h *Handle) {
	if h.isPaused() {
		return
	}
	e.promoteMu.Lock()
	defer e.promoteMu.Unlock()
	if e.maxActiveDownloads == 0 || e.countActiveExcluding(h) < e.maxActiveDownloads {
		e.activateDownload(h)
		return
	}
	h.setQueued(true)
	// reconcile zeroes the file priorities and THEN disallows data download
	// (the order matters, see reconcile), so a resume-over-cap torrent cannot
	// keep transferring outside the cap. The user's selection stays in the
	// handle and returns on promotion.
	h.reconcile()
	e.log.Info("engine.torrent_queued", "info_hash", h.InfoHashHex())
}

// activateDownload lifts the queue gate and applies the user's per-file
// selection (default Normal) — NEVER DownloadAll: anacrolix keeps two priority
// surfaces and DownloadAll leaves File.Priority stuck at "none" in snapshots.
// Paused handles are refused with queued state untouched so a later Resume can
// promote.
func (e *Engine) activateDownload(h *Handle) {
	if h.isPaused() {
		return
	}
	h.setQueued(false)
	h.reconcile() // re-allows download; a no-op on files before metadata arrives
}

// promoteQueued promotes queued torrents FIFO by queue order while slots are
// free. Called on cap change, pause, remove, completion (unconditionally —
// the §6 fix), and move-to-front.
func (e *Engine) promoteQueued() {
	e.promoteMu.Lock()
	defer e.promoteMu.Unlock()
	handles := e.Torrents()
	sort.Slice(handles, func(i, j int) bool {
		return handles[i].getQueueOrder() < handles[j].getQueueOrder()
	})
	if e.maxActiveDownloads == 0 {
		for _, h := range handles {
			if h.isQueued() {
				e.activateDownload(h)
			}
		}
		return
	}
	active := e.countActive()
	for _, h := range handles {
		if active >= e.maxActiveDownloads {
			return
		}
		if h.isQueued() && !h.isPaused() {
			e.activateDownload(h)
			// Only count it against the cap if it actually occupies a slot. A
			// COMPLETE seed can be queued (queued while the cap was full, then
			// completed by the background verify); activating it clears the
			// queued flag but leaves it isActive()==false, so an unconditional
			// active++ would waste the freed slot and starve a genuinely-queued
			// download ordered after it. countActive()/isActive() both exclude
			// seeds; this counter must too.
			if h.isActive() {
				active++
			}
		}
	}
}

// QueueMoveToFront makes h next in line and runs a promotion pass. Queue
// moves are runtime-only (legacy parity): the order is not persisted.
func (e *Engine) QueueMoveToFront(ihHex string) error {
	h, err := e.handleByHex(ihHex)
	if err != nil {
		return err
	}
	min := h.getQueueOrder()
	for _, other := range e.Torrents() {
		if qo := other.getQueueOrder(); qo < min {
			min = qo
		}
	}
	h.setQueueOrder(min - 1)
	e.log.Info("engine.queue_move_to_front", "info_hash", h.InfoHashHex())
	go e.promoteQueued()
	return nil
}

// QueueMoveToBack demotes h to the end. Deliberately fires no promotion pass
// — moving back cannot free a slot.
func (e *Engine) QueueMoveToBack(ihHex string) error {
	h, err := e.handleByHex(ihHex)
	if err != nil {
		return err
	}
	max := h.getQueueOrder()
	for _, other := range e.Torrents() {
		if qo := other.getQueueOrder(); qo > max {
			max = qo
		}
	}
	h.setQueueOrder(max + 1)
	e.log.Info("engine.queue_move_to_back", "info_hash", h.InfoHashHex())
	return nil
}
