package swarmsearch

import (
	"net"
	"net/netip"
	"time"

	"github.com/swartznet/swartznet/contracts/ltepwire"
)

// Sync session limits (frozen).
const (
	MaxSyncSessionsPerPeer = 4
	SyncSessionStaleAfter  = 2 * time.Minute
	SyncSessionMaxAge      = 10 * time.Minute
	syncPumpPacing         = 2 * time.Millisecond
	syncEndGrace           = time.Second
)

// SetRecordSource / SetRecordSink / SetPublisherObserver install the record
// substrate collaborators (nil-tolerant, mutex-guarded).
func (p *Protocol) SetRecordSource(s RecordSource) { p.mu.Lock(); p.recordSource = s; p.mu.Unlock() }
func (p *Protocol) SetRecordSink(s RecordSink)     { p.mu.Lock(); p.recordSink = s; p.mu.Unlock() }
func (p *Protocol) SetPublisherObserver(o PublisherObserver) {
	p.mu.Lock()
	p.pubObserver = o
	p.mu.Unlock()
}

// ---- session registry (peerAddr, txid) ----

func (p *Protocol) registerSyncSession(addr string, s *SyncSession) {
	p.syncMu.Lock()
	defer p.syncMu.Unlock()
	if p.syncSessions[addr] == nil {
		p.syncSessions[addr] = make(map[uint32]*SyncSession)
	}
	// Stop any incumbent at this txid before replacing it, so its pump goroutine
	// is not orphaned (unreachable from the registry → never StopPump'd, leaking
	// until budget exhaustion). Mirrors registerSyncSessionIfUnderCap; the initiator
	// and responder txid spaces can collide (both climb from 1 per peer).
	if incumbent, ok := p.syncSessions[addr][s.txid]; ok && incumbent != s {
		incumbent.StopPump()
	}
	p.syncSessions[addr][s.txid] = s
}

func (p *Protocol) lookupSyncSession(addr string, txid uint32) *SyncSession {
	p.syncMu.Lock()
	defer p.syncMu.Unlock()
	if m := p.syncSessions[addr]; m != nil {
		return m[txid]
	}
	return nil
}

func (p *Protocol) releaseSyncSession(addr string, txid uint32) {
	p.syncMu.Lock()
	defer p.syncMu.Unlock()
	if m := p.syncSessions[addr]; m != nil {
		delete(m, txid)
		if len(m) == 0 {
			delete(p.syncSessions, addr)
		}
	}
}

// releaseAllSyncSessions stops the pump and forgets EVERY sync session for a
// peer. Called on disconnect so an in-flight responder pump does not keep
// producing symbols to a dead PeerToken until the lazy reaper happens to run —
// no sync_end is sent because the peer is already gone. StopPump is idempotent.
func (p *Protocol) releaseAllSyncSessions(addr string) {
	p.syncMu.Lock()
	m := p.syncSessions[addr]
	delete(p.syncSessions, addr)
	p.syncMu.Unlock()
	for _, s := range m {
		s.StopPump()
	}
}

type regResult int

const (
	regOK regResult = iota
	regPeerCap
	regGlobalCap
)

// registerSyncSessionIfUnderCap atomically checks the per-peer and global
// session caps and registers, so concurrent sync_begin frames cannot both pass
// a separate check and blow a cap (TOCTOU). A re-begin on the same txid
// replaces (not counted). At the global cap the slots are shared fairly between
// hosts: a session of the most greedy host may be evicted (see evictableLocked),
// and is returned for the caller to abort outside the lock.
func (p *Protocol) registerSyncSessionIfUnderCap(addr string, s *SyncSession, cap int) (regResult, *evictedSync) {
	p.syncMu.Lock()
	defer p.syncMu.Unlock()
	m := p.syncSessions[addr]
	if m == nil {
		m = make(map[uint32]*SyncSession)
		p.syncSessions[addr] = m
	}
	n := 0
	for txid := range m {
		if txid != s.txid {
			n++
		}
	}
	if n >= cap {
		return regPeerCap, nil
	}
	var evicted *evictedSync
	total := 0
	for _, mm := range p.syncSessions {
		total += len(mm)
	}
	if _, replacing := m[s.txid]; !replacing && total >= maxSyncSessionsGlobal {
		evicted = p.evictableLocked(netGroup(addr))
		if evicted == nil {
			if len(m) == 0 {
				delete(p.syncSessions, addr)
			}
			return regGlobalCap, nil
		}
		// The victim is never one of addr's own sessions (its group holds at
		// least two more than ours), so m stays registered.
		vm := p.syncSessions[evicted.addr]
		delete(vm, evicted.sess.txid)
		if len(vm) == 0 {
			delete(p.syncSessions, evicted.addr)
		}
	}
	// A re-begin on the same txid replaces the incumbent — but STOP its pump
	// first. Without this, the old session's runSyncPump goroutine is orphaned
	// (unreachable from the registry, so no StopPump call site + not released by
	// OnPeerClosed) and keeps streaming symbols to a dead token until its budget
	// exhausts — a per-peer-cap bypass + pump leak surviving disconnect.
	if incumbent, ok := m[s.txid]; ok && incumbent != s {
		incumbent.StopPump()
	}
	m[s.txid] = s
	return regOK, evicted
}

// evictedSync is a session pushed out to make room for a less greedy host.
type evictedSync struct {
	addr string
	sess *SyncSession
}

// evictableLocked picks the session to give up so a new one from `group` fits
// under the global cap, or nil when the slots are already shared fairly. Without
// it a handful of hosts could hold every slot. Only sessions peers opened
// (responder role) are candidates, never our own; the victim is the oldest
// session of the host holding the most, and only if that host would still hold
// at least as many as the newcomer. Caller holds syncMu.
func (p *Protocol) evictableLocked(group string) *evictedSync {
	held := make(map[string]int)
	oldest := make(map[string]*evictedSync)
	for addr, m := range p.syncSessions {
		g := netGroup(addr)
		for _, s := range m {
			if s.role != RoleResponder {
				continue
			}
			held[g]++
			if o := oldest[g]; o == nil || s.startedAt.Before(o.sess.startedAt) {
				oldest[g] = &evictedSync{addr, s}
			}
		}
	}
	top := ""
	for g, n := range held {
		if n > held[top] || (n == held[top] && top != "" && oldest[g].sess.startedAt.Before(oldest[top].sess.startedAt)) {
			top = g
		}
	}
	if held[top] < held[group]+2 {
		return nil
	}
	return oldest[top]
}

// canAdmitSync is the cheap pre-check run before the O(records) snapshot; the
// atomic decision is registerSyncSessionIfUnderCap's.
func (p *Protocol) canAdmitSync(addr string) bool {
	p.syncMu.Lock()
	defer p.syncMu.Unlock()
	total := 0
	for _, m := range p.syncSessions {
		total += len(m)
	}
	return total < maxSyncSessionsGlobal || p.evictableLocked(netGroup(addr)) != nil
}

// syncSessionTotal counts live sessions across all peers.
func (p *Protocol) syncSessionTotal() int {
	p.syncMu.Lock()
	defer p.syncMu.Unlock()
	n := 0
	for _, m := range p.syncSessions {
		n += len(m)
	}
	return n
}

// sendSyncAborted tells the peer its sync_begin was refused.
func (p *Protocol) sendSyncAborted(peerAddr string, txid uint32) {
	tok, ok := p.peerToken(peerAddr)
	if !ok {
		return
	}
	if frame, e := ltepwire.EncodeSyncEnd(ltepwire.SyncEnd{TxID: txid, Status: ltepwire.SyncStatusAborted}); e == nil {
		p.sendVia(tok, frame)
	}
}

// netGroup is the key per-host limits use: the IPv4 address, or the /64 for
// IPv6 (one subscriber usually controls a whole /64, so keying by full address
// would hand it 2^64 allowances). An unparsable address is its own group.
func netGroup(addr string) string {
	host := addr
	if h, _, err := net.SplitHostPort(addr); err == nil {
		host = h
	}
	ip, err := netip.ParseAddr(host)
	if err != nil {
		return host
	}
	ip = ip.Unmap().WithZone("")
	if ip.Is4() {
		return ip.String()
	}
	pfx, err := ip.Prefix(64)
	if err != nil {
		return host
	}
	return pfx.String()
}

// reapStaleSyncSessions lazily aborts sessions idle longer than
// SyncSessionStaleAfter (no background goroutine), emitting sync_end "aborted".
func (p *Protocol) reapStaleSyncSessions() {
	now := time.Now()
	type victim struct {
		addr string
		sess *SyncSession
	}
	var victims []victim
	p.syncMu.Lock()
	for addr, m := range p.syncSessions {
		for txid, s := range m {
			if s.stale(now, SyncSessionStaleAfter) {
				victims = append(victims, victim{addr, s})
				delete(m, txid)
			}
		}
		if len(m) == 0 {
			delete(p.syncSessions, addr)
		}
	}
	p.syncMu.Unlock()
	for _, v := range victims {
		v.sess.StopPump()
		if tok, ok := p.peerToken(v.addr); ok {
			if frame, err := ltepwire.EncodeSyncEnd(v.sess.Finish(ltepwire.SyncStatusAborted)); err == nil {
				p.sendVia(tok, frame)
			}
		}
	}
}

func (p *Protocol) peerToken(addr string) (PeerToken, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if ps, ok := p.peers[addr]; ok && ps.token.valid() {
		return ps.token, true
	}
	return PeerToken{}, false
}

// PeerCapable reports whether the peer at addr negotiated sn_search with us.
func (p *Protocol) PeerCapable(addr string) bool {
	_, ok := p.peerToken(addr)
	return ok
}

func (p *Protocol) peerHasReconciliation(addr string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	ps, ok := p.peers[addr]
	return ok && ps.Services.Has(ltepwire.BitSetReconciliation)
}

func (p *Protocol) peerAnnounced(addr string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	ps, ok := p.peers[addr]
	return ok && ps.announced
}

func (p *Protocol) sendVia(token PeerToken, frame []byte) {
	p.mu.Lock()
	t := p.transport
	p.mu.Unlock()
	if t != nil {
		_ = t.SendExtension(token, frame)
	}
}

// ---- inbound dispatch (replaces the Slice-7 charge-and-reject stub) ----

// handleSyncFrame processes an inbound sync frame (msg_types 4–8). A peer that
// never advertised BitSetReconciliation gets a reject + charge; others are
// dispatched to the per-type handler.
func (p *Protocol) handleSyncFrame(peerAddr string, payload []byte, reply ReplyFunc) {
	if !p.peerHasReconciliation(peerAddr) {
		if !p.peerAnnounced(peerAddr) {
			return // arrived before the peer_announce that enables it (async dispatch)
		}
		p.ban.Add(peerAddr, ScoreUnexpectedMessage)
		p.sendReject(reply, ltepwire.PeekTxID(payload), ltepwire.RejectUnsupportedScope, "sync_not_supported")
		return
	}
	p.reapStaleSyncSessions()

	mt, err := ltepwire.PeekMsgType(payload)
	if err != nil {
		p.ban.Add(peerAddr, ScoreBadBencode)
		return
	}
	switch mt {
	case ltepwire.MsgTypeSyncBegin:
		p.onSyncBegin(peerAddr, payload)
	case ltepwire.MsgTypeSyncSymbols:
		p.onSyncSymbols(peerAddr, payload)
	case ltepwire.MsgTypeSyncNeed:
		p.onSyncNeed(peerAddr, payload, reply)
	case ltepwire.MsgTypeSyncRecords:
		p.onSyncRecords(peerAddr, payload)
	case ltepwire.MsgTypeSyncEnd:
		p.onSyncEnd(peerAddr, payload)
	}
}

func (p *Protocol) onSyncBegin(peerAddr string, payload []byte) {
	m, err := ltepwire.DecodeSyncBegin(payload)
	if err != nil {
		p.ban.Add(peerAddr, ScoreBadBencode)
		return
	}
	// Opening a session is the expensive verb (record snapshot + pump); throttle
	// it on the shared per-peer token bucket so a peer cannot spin up unbounded
	// reconciliation work.
	// The per-IP bucket stops one host from multiplying its allowance across
	// connections (each has its own ip:port key in p.limiter).
	if !p.limiter.Allow(peerAddr) || !p.beginLimiter.Allow(netGroup(peerAddr)) {
		p.ban.Add(peerAddr, ScoreRateLimited)
		p.sendSyncAborted(peerAddr, m.TxID)
		return
	}
	// Hourly volume spent: refuse uncharged, the peer cannot know our count.
	if !p.syncBytes.take(netGroup(peerAddr), p.now(), 0) {
		p.sendSyncAborted(peerAddr, m.TxID)
		return
	}
	// Global cap on live sessions, checked BEFORE the (O(records)) snapshot: the
	// per-peer cap alone lets many peers each hold sessions that burn CPU. Not
	// charged: it is our capacity, not the peer's fault.
	if !p.canAdmitSync(peerAddr) {
		p.sendSyncAborted(peerAddr, m.TxID)
		return
	}
	// Snapshot the matching local records once for this session.
	var records []LocalRecord
	p.mu.Lock()
	src := p.recordSource
	p.mu.Unlock()
	if src != nil {
		if recs, e := src.LocalRecords(m.Filter); e == nil {
			records = recs
		}
	}
	sess := NewSyncSession(m.TxID, RoleResponder, records)
	if err := sess.ApplyBegin(m); err != nil {
		return
	}
	// Atomically enforce the per-peer session cap (TOCTOU-safe).
	res, evicted := p.registerSyncSessionIfUnderCap(peerAddr, sess, MaxSyncSessionsPerPeer)
	if evicted != nil {
		evicted.sess.StopPump()
		p.sendSyncAborted(evicted.addr, evicted.sess.txid)
	}
	switch res {
	case regPeerCap:
		p.sendSyncAborted(peerAddr, m.TxID)
		p.ban.Add(peerAddr, ScoreUnexpectedMessage)
		return
	case regGlobalCap:
		p.sendSyncAborted(peerAddr, m.TxID)
		return
	}

	tok, ok := p.peerToken(peerAddr)
	if !ok {
		p.releaseSyncSession(peerAddr, m.TxID)
		return
	}
	if len(records) == 0 {
		// A non-publisher converges immediately.
		if frame, e := ltepwire.EncodeSyncEnd(sess.Finish(ltepwire.SyncStatusConverged)); e == nil {
			p.sendVia(tok, frame)
		}
		p.releaseSyncSession(peerAddr, m.TxID)
		return
	}
	go p.runSyncPump(peerAddr, tok, sess)
}

// runSyncPump streams sync_symbols batches until the initiator converges
// (StopPump via sync_need), the symbol budget is exhausted (final done=1), or
// the protocol closes.
func (p *Protocol) runSyncPump(peerAddr string, tok PeerToken, sess *SyncSession) {
	for {
		select {
		case <-p.done:
			return
		case <-sess.pumpDone():
			return
		default:
		}
		frame, err := sess.ProduceSymbols(ltepwire.MaxSymbolsPerMessage)
		if err != nil {
			return // budget exhausted
		}
		done := sess.SymbolsOut() >= sess.MaxSymbols()
		frame.Done = done
		wire, encErr := ltepwire.EncodeSyncSymbols(frame)
		if encErr != nil {
			return
		}
		p.sendVia(tok, wire)
		if done {
			return
		}
		select {
		case <-p.done:
			return
		case <-sess.pumpDone():
			return
		case <-time.After(syncPumpPacing):
		}
	}
}

func (p *Protocol) onSyncSymbols(peerAddr string, payload []byte) {
	m, err := ltepwire.DecodeSyncSymbols(payload)
	if err != nil {
		p.ban.Add(peerAddr, ScoreBadBencode)
		return
	}
	sess := p.lookupSyncSession(peerAddr, m.TxID)
	if sess == nil {
		return // unknown session: silent drop
	}
	sess.mu.Lock()
	sess.touch()
	sess.mu.Unlock()
	if err := sess.ApplySymbols(m); err != nil {
		p.endWithError(peerAddr, sess, err)
		return
	}
	// If the initiator has now finalized (converged past the floor, or the
	// responder signaled done), ask for what it lacks and push what the peer
	// lacks — exactly once (the once-guard prevents duplicate needs/pushes on
	// post-convergence in-flight batches).
	if sess.role == RoleInitiator && sess.ShouldInitiatorConverge() {
		p.initiatorConverge(peerAddr, sess)
	}
}

func (p *Protocol) onSyncNeed(peerAddr string, payload []byte, reply ReplyFunc) {
	m, err := ltepwire.DecodeSyncNeed(payload)
	if err != nil {
		p.ban.Add(peerAddr, ScoreBadBencode)
		return
	}
	sess := p.lookupSyncSession(peerAddr, m.TxID)
	if sess == nil {
		return
	}
	sess.mu.Lock()
	sess.touch()
	sess.mu.Unlock()
	sess.StopPump() // the peer converged — stop streaming symbols
	found, missing, err := sess.ApplyNeed(m)
	if err != nil {
		return
	}
	send := func(wire []byte) {
		if reply != nil {
			_ = reply(wire)
		} else if tok, ok := p.peerToken(peerAddr); ok {
			p.sendVia(tok, wire)
		}
	}
	// CHUNK: a one-directional difference can need more than MaxRecordsPerMessage
	// records. A single BuildRecordsFrame(>cap) returns ErrSyncTooLarge and the
	// old code silently sent NOTHING — reconciling zero records while still
	// reporting convergence. Split into ≤cap-record frames so all records ship.
	if !p.sendRecordsChunked(peerAddr, sess, found, missing, send) {
		// Out of budget midway: end the session, or the peer would wait for the rest
		// until its timeout. Delayed because the receiver dispatches frames
		// concurrently, and an end overtaking the records would discard them.
		time.AfterFunc(syncEndGrace, func() {
			if p.lookupSyncSession(peerAddr, sess.txid) == sess {
				p.endWithError(peerAddr, sess, ErrSyncBytesBudgetExceeded)
			}
		})
	}
}

// sendRecordsChunked builds + sends `found` as one or more sync_records frames,
// each ≤ MaxRecordsPerMessage, so an over-cap one-directional difference
// transfers ALL records instead of none. `missing` rides the final frame; at
// least one frame is always sent (so `missing` and the phase transition ship
// even with zero records). Each frame is ingested independently by the receiver.
// Returns false when a byte budget stopped it before the end.
func (p *Protocol) sendRecordsChunked(peerAddr string, sess *SyncSession, found []LocalRecord, missing [][32]byte, send func([]byte)) bool {
	chunkMax := ltepwire.MaxRecordsPerMessage
	n := len(found)
	for start := 0; start == 0 || start < n; start += chunkMax {
		end := start + chunkMax
		if end > n {
			end = n
		}
		var miss [][32]byte
		if end >= n { // the last (or only) frame carries `missing`
			miss = missing
		}
		if !p.syncBytes.take(netGroup(peerAddr), p.now(), recordsVolume(found[start:end], len(miss))) {
			return false
		}
		frame, err := sess.BuildRecordsFrame(found[start:end], miss)
		if err != nil {
			return false
		}
		wire, err := ltepwire.EncodeSyncRecords(frame)
		if err != nil {
			return false
		}
		send(wire)
		if n == 0 {
			return true
		}
	}
	return true
}

// recordsVolume is what a sync_records frame counts against the budgets.
func recordsVolume(recs []LocalRecord, missing int) int {
	n := 32 * missing
	for _, r := range recs {
		n += syncRecordWireSize(r)
	}
	return n
}

func (p *Protocol) onSyncRecords(peerAddr string, payload []byte) {
	m, err := ltepwire.DecodeSyncRecords(payload)
	if err != nil {
		p.ban.Add(peerAddr, ScoreBadBencode)
		return
	}
	sess := p.lookupSyncSession(peerAddr, m.TxID)
	if sess == nil {
		return
	}
	sess.mu.Lock()
	sess.touch()
	sess.mu.Unlock()
	// Charged before the session counts the records as answered: a refused frame
	// must not look like a finished sync.
	volume := 32 * len(m.Missing)
	for _, w := range m.Records {
		volume += syncRecordWireSize(LocalRecord{Kw: w.Kw})
	}
	if !p.syncBytes.take(netGroup(peerAddr), p.now(), volume) {
		sess.markCut()
		p.endWithError(peerAddr, sess, ErrSyncBytesBudgetExceeded)
		return
	}
	recs, err := sess.ApplyRecords(m)
	if err != nil {
		p.endWithError(peerAddr, sess, err)
		return
	}
	p.ingestSyncRecords(peerAddr, recs)
}

func (p *Protocol) onSyncEnd(peerAddr string, payload []byte) {
	m, err := ltepwire.DecodeSyncEnd(payload)
	if err != nil {
		p.ban.Add(peerAddr, ScoreBadBencode)
		return
	}
	sess := p.lookupSyncSession(peerAddr, m.TxID)
	if sess == nil {
		return
	}
	sess.StopPump()
	_ = sess.ApplyEnd(m)
	p.releaseSyncSession(peerAddr, m.TxID)
}

// initiatorConverge: the initiator's decoder resolved the difference. Request
// the records it lacks and proactively push the records the peer lacks.
func (p *Protocol) initiatorConverge(peerAddr string, sess *SyncSession) {
	defer sess.markPushed()
	tok, ok := p.peerToken(peerAddr)
	if !ok {
		return
	}
	if need, err := sess.NeedFrame(sess.NeedIDs()); err == nil {
		if wire, e := ltepwire.EncodeSyncNeed(need); e == nil {
			p.sendVia(tok, wire)
		}
	}
	if push := sess.RemovedRecords(); len(push) > 0 {
		// Chunk the proactive push too — the same >MaxRecordsPerMessage silent
		// drop applied here (initiatorConverge line dropped the whole push).
		if !p.sendRecordsChunked(peerAddr, sess, push, nil, func(wire []byte) { p.sendVia(tok, wire) }) {
			sess.markCut() // the peer did not get everything it lacks
		}
	}
}

// endWithError terminates a session: limit_exceeded (penalty-free) on a symbol/
// byte budget overrun, else aborted + a misbehavior charge.
func (p *Protocol) endWithError(peerAddr string, sess *SyncSession, err error) {
	status := ltepwire.SyncStatusAborted
	if err == ErrSymbolBudgetExceeded || err == ErrSyncBytesBudgetExceeded {
		status = ltepwire.SyncStatusLimitExceeded
	} else {
		p.ban.Add(peerAddr, ScoreUnexpectedMessage)
	}
	sess.StopPump()
	if tok, ok := p.peerToken(peerAddr); ok {
		if frame, e := ltepwire.EncodeSyncEnd(sess.Finish(status)); e == nil {
			p.sendVia(tok, frame)
		}
	}
	p.releaseSyncSession(peerAddr, sess.txid)
}

// Record freshness window on ingest. A record dated far in the future would
// outlive every age prune, and one older than the prune age is dropped on the
// next hourly prune anyway. MaxRecordAge mirrors the engine's cache max age.
const (
	MaxRecordAge        = 30 * 24 * time.Hour
	MaxRecordFutureSkew = 24 * time.Hour
)

// ingestSyncRecords verifies each record's signature and absorbs the good ones,
// charging a bad signature (that record only) and observing each new publisher.
// Records outside the freshness window are dropped uncharged (an honest peer's
// clock or prune timing can differ), before the costlier signature check.
func (p *Protocol) ingestSyncRecords(peerAddr string, recs []LocalRecord) {
	p.mu.Lock()
	sink := p.recordSink
	obs := p.pubObserver
	p.mu.Unlock()
	now := p.now()
	minT, maxT := now.Add(-MaxRecordAge).Unix(), now.Add(MaxRecordFutureSkew).Unix()
	fsink, _ := sink.(ForeignSink)
	seen := make(map[[32]byte]bool)
	for _, r := range recs {
		if r.T < minT || r.T > maxT {
			continue
		}
		if err := r.Verify(); err != nil {
			p.ban.Add(peerAddr, ScoreBadRecordSig)
			continue
		}
		if fsink != nil {
			if !fsink.AddForeign(r) {
				continue // over quota / cache full of local records
			}
		} else if sink != nil {
			sink.Add(r)
		}
		if obs != nil && !seen[r.Pk] {
			seen[r.Pk] = true
			obs.NotePublisherSeen(r.Pk)
		}
	}
}
