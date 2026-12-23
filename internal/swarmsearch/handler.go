package swarmsearch

import (
	"encoding/hex"
	"sort"
	"strings"
	"time"

	"github.com/swartznet/swartznet/contracts/ltepwire"
)

// ReplyFunc sends a reply frame back to the peer that sent the inbound message.
// It is a per-call closure bound to the exact connection, supplied by the
// engine and never stored — so a reply fires only in response to an inbound
// frame (a vanilla peer never triggers one). A nil ReplyFunc is decode-only
// (used by tests): the handler runs all logic and charges but sends nothing.
type ReplyFunc func(payload []byte) error

var zeroPubkey [32]byte

// HandleMessage processes one inbound sn_search frame from peerAddr. It is
// called by the engine on a worker goroutine OFF the anacrolix read loop (so a
// reply cannot self-deadlock on the client lock). Safe for concurrent use.
func (p *Protocol) HandleMessage(peerAddr string, payload []byte, reply ReplyFunc) {
	if p.ban.IsBanned(peerAddr) {
		return
	}
	msgType, err := ltepwire.PeekMsgType(payload)
	if err != nil {
		p.ban.Add(peerAddr, ScoreBadBencode)
		return
	}
	switch msgType {
	case ltepwire.MsgTypeQuery:
		p.handleQuery(peerAddr, payload, reply)
	case ltepwire.MsgTypeResult:
		r, err := ltepwire.DecodeResult(payload)
		if err != nil {
			p.ban.Add(peerAddr, ScoreBadBencode)
			return
		}
		p.routeResult(peerAddr, r)
	case ltepwire.MsgTypeReject:
		rj, err := ltepwire.DecodeReject(payload)
		if err != nil {
			p.ban.Add(peerAddr, ScoreBadBencode)
			return
		}
		p.routeReject(peerAddr, rj)
	case ltepwire.MsgTypePeerAnnounce:
		pa, err := ltepwire.DecodePeerAnnounce(payload)
		if err != nil {
			p.ban.Add(peerAddr, ScoreBadBencode)
			return
		}
		p.handlePeerAnnounce(peerAddr, pa)
	case ltepwire.MsgTypeSyncBegin, ltepwire.MsgTypeSyncSymbols, ltepwire.MsgTypeSyncNeed,
		ltepwire.MsgTypeSyncRecords, ltepwire.MsgTypeSyncEnd:
		// RIBLT Aggregate set-reconciliation (Slice 8). Gated on the peer
		// having advertised BitSetReconciliation.
		p.handleSyncFrame(peerAddr, payload, reply)
	case ltepwire.MsgTypeSnPeers:
		// sn_peers PEX (capable-peer discovery). Gated on the peer having
		// advertised BitPeerGossip (checked inside).
		p.handleSnPeers(peerAddr, payload)
	default:
		p.ban.Add(peerAddr, ScoreUnexpectedMessage)
	}
}

// handleQuery answers (or rejects) an inbound query. The gate order is
// load-bearing and fail-closed.
func (p *Protocol) handleQuery(addr string, payload []byte, reply ReplyFunc) {
	q, err := ltepwire.DecodeQuery(payload)
	if err != nil {
		// §6 fix: a valid-bencode wrong-shape query is CHARGED (legacy only
		// logged, leaving it free).
		p.ban.Add(addr, ScoreBadBencode)
		return
	}
	if !p.limiter.Allow(addr) {
		p.ban.Add(addr, ScoreRateLimited)
		p.sendReject(reply, q.TxID, ltepwire.RejectRateLimited, "rate_limited")
		return
	}

	p.mu.Lock()
	searcher := p.searcher
	membership := p.membership
	p.mu.Unlock()
	caps := p.caps().Sharing

	// ShareLocal 2 serves the full index; 1 serves only the torrents this very
	// peer is connected to us for. Everything else — including level 1 without a
	// membership source — fails CLOSED.
	restrict := caps.ShareLocal == 1
	if searcher == nil || (caps.ShareLocal != 2 && !(restrict && membership != nil)) {
		p.sendReject(reply, q.TxID, ltepwire.RejectShuttingDown, "searcher_disabled")
		return
	}
	if code, reason, rejected := unsupportedScope(q.Scope, caps); rejected {
		p.sendReject(reply, q.TxID, code, reason)
		return
	}
	if queryTooShort(q.Q) {
		p.ban.Add(addr, ScoreQueryTooBroad)
		p.sendReject(reply, q.TxID, ltepwire.RejectQueryTooBroad, "query_too_short")
		return
	}
	limit := q.Limit
	if limit <= 0 || limit > 100 {
		limit = 50
	}
	lq := LocalQuery{Q: q.Q, Limit: limit, Restrict: restrict}
	if restrict {
		lq.InfoHashes = membership(addr)
	}
	total, hits, err := searcher.SearchLocal(lq)
	if err != nil {
		p.sendReject(reply, q.TxID, ltepwire.RejectTooExpensive, "local_error")
		return
	}
	if reply == nil {
		return
	}
	if restrict {
		hits = withoutRelevance(hits)
	}
	wireHits := hitsToWire(hits, caps)
	// Total is the index-wide match count. When policy withholds content-only
	// torrents (or hitsToWire skipped unusable ones) it would (a) reveal how many
	// withheld docs matched and (b) read as "total>0 with no hits" to the asker.
	// Report only what we actually return.
	if !caps.ContentHits || len(wireHits) == 0 {
		total = len(wireHits)
	}
	frame, err := ltepwire.EncodeResult(ltepwire.Result{TxID: q.TxID, Total: total, Hits: wireHits})
	if err != nil {
		p.log.Debug("swarmsearch.result_encode_err", "err", err)
		return
	}
	if err := reply(frame); err != nil {
		p.log.Debug("swarmsearch.reply_err", "addr", addr, "err", err)
	}
}

// withoutRelevance strips scores and score-derived order from hits. Relevance is
// computed with index-wide term statistics, so at ShareLocal level 1 it would
// hint at how common a term is among torrents the peer does not share with us.
func withoutRelevance(hits []LocalHit) []LocalHit {
	out := append([]LocalHit(nil), hits...)
	for i := range out {
		out[i].Score = 0
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.InfoHash != b.InfoHash {
			return a.InfoHash < b.InfoHash
		}
		return a.FileIndex < b.FileIndex
	})
	return out
}

// minQueryBytes is the shortest query (after trimming) a responder serves; the
// asker applies the same rule before touching the wire (queryTooShort) so an
// honest asker is never charged ScoreQueryTooBroad by its own peers.
const minQueryBytes = 2

func queryTooShort(q string) bool { return len(strings.TrimSpace(q)) < minQueryBytes }

// unsupportedScope reports whether the query's explicit scope demands a
// capability we lack. 'c' is tested before 'f' (a node lacking both returns
// "_c" for scope "fc"). Empty scope and 'n' are always accepted; unknown
// letters ignored. This is a deliberate NON-downgrade: an explicit c/f against
// a lacking node is rejected, never silently narrowed.
func unsupportedScope(scope string, caps ltepwire.Sharing) (code int, reason string, rejected bool) {
	if strings.ContainsRune(scope, 'c') && !caps.ContentHits {
		return ltepwire.RejectUnsupportedScope, "unsupported_scope_c", true
	}
	if strings.ContainsRune(scope, 'f') && !caps.FileHits {
		return ltepwire.RejectUnsupportedScope, "unsupported_scope_f", true
	}
	return 0, "", false
}

func (p *Protocol) sendReject(reply ReplyFunc, txid uint32, code int, reason string) {
	if reply == nil {
		return
	}
	frame, err := ltepwire.EncodeReject(ltepwire.Reject{TxID: txid, Code: code, Reason: reason})
	if err != nil {
		return
	}
	_ = reply(frame)
}

// hitsToWire converts local hits to wire hits, grouping content matches under
// their torrent's single Hit (first-appearance order preserves rank). A
// non-hex / non-20-byte infohash is skipped. The freshness stamp T is emitted
// only when AddedAt is non-zero (never the year-1 stamp — §6 defect b).
//
// Rank normalization (N2): the wire `rank` field is documented as "the
// responder's score, 0-1000", but the local score is a raw, UNSCALED Bleve
// relevance (BM25/TF-IDF routinely exceeds 1.0 and is unbounded). The naive
// `int(Score*1000)` therefore saturated at the 1000 clamp for essentially every
// real hit — making the field meaningless (every hit reads 1000, no relative
// signal). We instead normalize the per-torrent score to [0,1000] across the
// result set by the maximum score present, so the best hit maps to 1000 and the
// rest scale proportionally — restoring the field's intended relative-ranking
// meaning. A non-positive max (all scores ≤ 0) falls back to 0 for every hit.
// The encode-side clampRank still guards the wire bound.
//
// caps enforces the node's OWN advertised sharing policy on the RESPONSE PAYLOAD,
// not just against an explicit scope request (unsupportedScope). Otherwise a peer
// sends scope="n" (or empty) — which unsupportedScope always accepts — and still
// receives content matches + per-file paths the operator set ContentHits/FileHits
// false to withhold. Enforcement:
//   - !ContentHits: drop every content-derived match, and drop a torrent that
//     surfaced ONLY via content (revealing it leaks that its content matched).
//   - !FileHits: strip the per-file path (FP) from any match that survives.
func hitsToWire(hits []LocalHit, caps ltepwire.Sharing) []ltepwire.Hit {
	// Pass 1: group every hit per infohash, preserving first-appearance order,
	// recording each torrent's metadata + score, and tracking the maximum score
	// across the whole set for rank normalization. Content matches are staged
	// per infohash and attached in pass 2 (once we know which torrents survive).
	type group struct {
		ih      []byte
		name    string
		s, l    int
		sz      int64
		t       int64
		score   float64
		matches []ltepwire.FileMatch
	}
	byIH := make(map[string]*group)
	hasName := make(map[string]bool)
	var order []string
	var maxScore float64
	for _, h := range hits {
		ih, err := hex.DecodeString(h.InfoHash)
		if err != nil || len(ih) != 20 {
			continue
		}
		g := byIH[h.InfoHash]
		if g == nil {
			var t int64
			if !h.AddedAt.IsZero() {
				t = h.AddedAt.Unix()
			}
			g = &group{ih: ih, name: h.Name, s: h.Seeders, l: h.Leechers, sz: h.SizeBytes, t: t, score: h.Score}
			byIH[h.InfoHash] = g
			order = append(order, h.InfoHash)
			if h.Score > maxScore {
				maxScore = h.Score
			}
		}
		if h.DocType == "content" {
			if !caps.ContentHits {
				continue // content matches withheld by policy
			}
			fm := ltepwire.FileMatch{FI: h.FileIndex}
			if caps.FileHits {
				fm.FP = h.FilePath // per-file path withheld unless FileHits
			}
			g.matches = append(g.matches, fm)
		} else {
			hasName[h.InfoHash] = true
		}
	}
	// Pass 2: emit the surviving torrents in first-appearance order, with the
	// rank normalized to [0,1000] by the maximum score (N2).
	out := make([]ltepwire.Hit, 0, len(order))
	for _, ih := range order {
		g := byIH[ih]
		if g == nil {
			continue
		}
		// A torrent that surfaced ONLY via content (no name-level hit) is withheld
		// entirely when ContentHits is off — otherwise its presence leaks that the
		// withheld content matched the query.
		if !caps.ContentHits && !hasName[ih] {
			continue
		}
		out = append(out, ltepwire.Hit{
			IH:      g.ih,
			N:       g.name,
			S:       g.s,
			L:       g.l,
			Sz:      g.sz,
			T:       g.t,
			Rank:    normalizeRank(g.score, maxScore),
			Matches: g.matches,
		})
	}
	return out
}

// normalizeRank maps a raw local relevance score onto the wire's documented
// 0-1000 rank band by the maximum score present in the result set, so the best
// hit reads 1000 and the rest scale proportionally (the field's intended
// relative-ranking meaning). A non-positive max (all scores ≤ 0, or an empty set)
// yields 0 for every hit. The result is clamped to [0,1000] here AND again by
// the encode-side clampRank, so the wire bound is doubly guarded.
func normalizeRank(score, maxScore float64) int {
	if maxScore <= 0 || score <= 0 {
		return 0
	}
	r := int(score / maxScore * 1000)
	if r < 0 {
		return 0
	}
	if r > 1000 {
		return 1000
	}
	return r
}

// handlePeerAnnounce records the remote's advertised services/version/pubkey
// and routes gossip. An all-zero pubkey is rejected (impossible ed25519 id)
// while the rest of the frame is still processed.
func (p *Protocol) handlePeerAnnounce(addr string, pa ltepwire.PeerAnnounce) {
	var gotPubkey [32]byte
	havePk := false
	if len(pa.Pk) == 32 && [32]byte(pa.Pk) != zeroPubkey {
		copy(gotPubkey[:], pa.Pk)
		havePk = true
	}

	p.mu.Lock()
	ps := p.peers[addr]
	if ps == nil {
		// The peer is not (or no longer) connected. Do NOT create an entry here:
		// peer_announce is dispatched on an async worker, so it can run AFTER
		// OnPeerClosed already deleted this addr — and p.peers has no reaper or cap,
		// so re-creating a zombie for a dead connection is a remote-triggerable
		// unbounded memory leak (each reconnect uses a fresh ephemeral port → a
		// fresh key). Every LIVE connection already has an entry created
		// synchronously by NotePeerAdded before any message is processed, so a
		// legitimate announce always finds one; a missing entry means "gone".
		p.mu.Unlock()
		return
	}
	// peer_announce is expected once per connection; cap re-announces (the spec
	// says SHOULD rate-limit) so toggling capability bits cannot be used to make
	// us do work or emit frames on every flip.
	if !ps.annBucket.allow(p.now(), announceBurst, announceRefillEvery) {
		p.mu.Unlock()
		p.ban.Add(addr, ScoreRateLimited)
		return
	}
	ps.announced = true
	wasGossip := ps.Services.Has(ltepwire.BitPeerGossip)
	ps.Services = ltepwire.ServiceBits(pa.Services) // unknown bits ignored, never rejected
	ps.Version = pa.Version
	if havePk {
		ps.PublisherPubkey = gotPubkey
		ps.hasPubkey = true
	}
	// PEX: when a peer NEWLY advertises BitPeerGossip, re-broadcast the peer list
	// to every capable peer so early arrivals learn this new one (not just the
	// reverse). Enqueue is non-blocking, so it is safe under p.mu.
	if ps.Supported && !wasGossip && !ps.gossipBroadcast && ps.Services.Has(ltepwire.BitPeerGossip) {
		ps.gossipBroadcast = true // once per connection: a flip-flopping peer cannot re-arm it
		p.gossipToAllLocked()
	}
	idxSink, endSink := p.idxSink, p.endSink
	p.mu.Unlock()

	if !havePk {
		return
	}
	if idxSink != nil {
		idxSink.NoteGossipIndexer(gotPubkey, netGroup(addr))
	}
	if endSink != nil {
		p.noteEndorsements(addr, gotPubkey, pa, endSink)
	}
}

// MaxEndorsementAge is how long a signed endorsement list stays valid. It is a
// transferable statement, so without a limit a withdrawn one could be replayed
// forever.
const MaxEndorsementAge = 30 * 24 * time.Hour

// noteEndorsements checks an announce's endorsement list and hands it on. An
// unsigned list (an older node) is ignored; a wrong signature is charged; a stale
// or future date is only dropped, since an honest clock can be off.
func (p *Protocol) noteEndorsements(addr string, endorser [32]byte, pa ltepwire.PeerAnnounce, sink EndorsementSink) {
	if len(pa.Endorsed) == 0 || len(pa.EndorsedSig) == 0 {
		return
	}
	now := p.now()
	if pa.EndorsedAt < now.Add(-MaxEndorsementAge).Unix() || pa.EndorsedAt > now.Add(MaxRecordFutureSkew).Unix() {
		return
	}
	if !ltepwire.VerifyEndorsements(pa) {
		p.ban.Add(addr, ScoreBadRecordSig)
		return
	}
	cands := make([][32]byte, 0, len(pa.Endorsed))
	for _, e := range pa.Endorsed {
		if c := [32]byte(e); c != ([32]byte{}) && c != endorser { // no zero key, no self-endorsement
			cands = append(cands, c)
		}
	}
	sink.NoteEndorsements(endorser, pa.EndorsedAt, cands)
}
