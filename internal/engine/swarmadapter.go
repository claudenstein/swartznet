package engine

import (
	"errors"
	"fmt"
	"log/slog"
	"sync"

	"github.com/anacrolix/torrent"
	pp "github.com/anacrolix/torrent/peer_protocol"

	"github.com/swartznet/swartznet/contracts/ltepwire"
	"github.com/swartznet/swartznet/internal/indexer"
	"github.com/swartznet/swartznet/internal/swarmsearch"
)

// maxInboundSnSearchWorkers bounds concurrent inbound sn_search handlers and
// reply writers (two independent semaphores). A full semaphore drops the frame
// rather than queueing — the read loop must never block on sn_search work.
const maxInboundSnSearchWorkers = 256

// extName is the anacrolix LTEP extension name for sn_search.
var extName = pp.ExtensionName(ltepwire.ExtensionName)

// errReplyOverloaded is returned by the gated reply writer when the reply
// semaphore is exhausted, so HandleMessage sees the send as failed, not queued.
var errReplyOverloaded = errors.New("engine: sn_search reply dropped: writer slots exhausted")

// peerTracker maps a remote address to its live anacrolix connections, so the
// sn_search sender can resolve a PeerToken to a conn without exposing any
// addr-keyed map to callers. One remote can hold several connections (one per
// shared torrent), so closing one must not hide or hijack the others.
type peerTracker struct {
	mu    sync.RWMutex
	conns map[string][]*torrent.PeerConn // oldest first; get returns the newest
}

func newPeerTracker() *peerTracker { return &peerTracker{conns: make(map[string][]*torrent.PeerConn)} }

// add records a new connection to addr.
func (t *peerTracker) add(addr string, pc *torrent.PeerConn) {
	t.mu.Lock()
	t.conns[addr] = append(t.conns[addr], pc)
	t.mu.Unlock()
}

// remove forgets the one closed connection. It reports whether it was the LAST
// tracked conn for addr (only then is the peer gone); an untracked pc is a
// no-op, so get() can never return a closed conn while a live one remains.
func (t *peerTracker) remove(addr string, pc *torrent.PeerConn) (last bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	list := t.conns[addr]
	for i, c := range list {
		if c != pc {
			continue
		}
		list = append(list[:i:i], list[i+1:]...)
		if len(list) == 0 {
			delete(t.conns, addr)
			return true
		}
		t.conns[addr] = list
		return false
	}
	return false
}

// has reports whether pc is tracked, i.e. we offered sn_search on it.
func (t *peerTracker) has(pc *torrent.PeerConn) bool {
	t.mu.RLock()
	defer t.mu.RUnlock()
	for _, c := range t.conns[pc.RemoteAddr.String()] {
		if c == pc {
			return true
		}
	}
	return false
}

func (t *peerTracker) get(addr string) *torrent.PeerConn {
	t.mu.RLock()
	defer t.mu.RUnlock()
	list := t.conns[addr]
	if len(list) == 0 {
		return nil
	}
	return list[len(list)-1]
}

// infoHashes lists the torrents addr is currently connected to us for: one per
// live tracked connection. Private torrents' conns are never tracked.
func (t *peerTracker) infoHashes(addr string) []string {
	// Copy first: the calls below reach into anacrolix, whose callbacks take
	// t.mu while holding the client lock.
	t.mu.RLock()
	conns := append([]*torrent.PeerConn(nil), t.conns[addr]...)
	t.mu.RUnlock()
	out := make([]string, 0, len(conns))
	for _, pc := range conns {
		if tt := pc.Torrent(); tt != nil && !connPrivate(pc) {
			out = append(out, tt.InfoHash().HexString())
		}
	}
	return out
}

// connPrivate reports whether pc belongs to a BEP-27 private torrent. False
// while the torrent's metadata is still unknown (a magnet add); the handle's
// autoIndex re-checks once it arrives and purges those conns (purgePrivateConns).
func connPrivate(pc *torrent.PeerConn) bool {
	t := pc.Torrent()
	if t == nil {
		return false
	}
	info := t.Info()
	return info != nil && info.Private != nil && *info.Private
}

// purgePrivateConns removes a private torrent's connections from the sn_search
// tracking once its metadata reveals the flag: such peers must neither be
// queried nor gossiped (sn_peers) into public swarms.
func (e *Engine) purgePrivateConns(h *Handle) {
	for _, pc := range h.T.PeerConns() {
		addr := pc.RemoteAddr.String()
		if e.swarmPeers.remove(addr, pc) && e.swarm != nil {
			e.swarm.OnPeerClosed(addr)
		}
	}
}

// swarmSender implements swarmsearch.Transport. It resolves a PeerToken to a
// live connection and writes the frame as a standard BEP-10 extended message.
// A token for a closed/absent conn resolves to nil and errors — no bytes go out.
type swarmSender struct{ peers *peerTracker }

func (s *swarmSender) SendExtension(peer swarmsearch.PeerToken, frame []byte) error {
	pc := s.peers.get(peer.Addr())
	if pc == nil {
		return fmt.Errorf("engine: no live sn_search conn for %s", peer.Addr())
	}
	return pc.WriteExtendedMessage(extName, frame)
}

// gatedReply builds a swarmsearch.ReplyFunc bound to one connection. It takes a
// reply-semaphore slot per accepted reply, copies the body (the protocol layer
// reuses its buffer), writes on its own goroutine, and returns
// errReplyOverloaded when the semaphore is full.
func gatedReply(sem chan struct{}, pc *torrent.PeerConn, log *slog.Logger) swarmsearch.ReplyFunc {
	return func(payload []byte) error {
		select {
		case sem <- struct{}{}:
		default:
			return errReplyOverloaded
		}
		body := append([]byte(nil), payload...)
		go func() {
			defer func() { <-sem }()
			if err := pc.WriteExtendedMessage(extName, body); err != nil {
				log.Debug("engine.swarm.reply_write_err", "err", err)
			}
		}()
		return nil
	}
}

// indexerSearcher adapts *indexer.Index to swarmsearch.LocalSearcher so the
// swarmsearch package never imports Bleve. AddedAt/Seeders/Leechers are not
// available from the index, so they stay zero — and a zero AddedAt correctly
// omits the freshness stamp on the wire (§6 defect b).
//
// Only explicitly-public torrents are answered: a private (BEP-27) torrent's
// name and infohash must never reach a peer, and unflagged old documents fail
// closed (indexer.IsShareable). The owner's own local search is unaffected.
type indexerSearcher struct {
	idx       *indexer.Index
	isPrivate func(infoHash string) bool // live-handle check; may be nil
}

func (s *indexerSearcher) SearchLocal(q swarmsearch.LocalQuery) (int, []swarmsearch.LocalHit, error) {
	req := indexer.SearchRequest{Query: q.Q, Limit: q.Limit}
	if q.Restrict {
		// Non-nil even when empty: the index then answers nothing.
		req.InfoHashes = append([]string{}, q.InfoHashes...)
	}
	resp, err := s.idx.Search(req)
	if err != nil {
		return 0, nil, err
	}
	hits := make([]swarmsearch.LocalHit, 0, len(resp.Hits))
	verdict := make(map[string]bool) // per infohash, one lookup per query
	total := int(resp.Total)
	for _, h := range resp.Hits {
		ok, seen := verdict[h.InfoHash]
		if !seen {
			ok = s.idx.IsShareable(h.InfoHash) && (s.isPrivate == nil || !s.isPrivate(h.InfoHash))
			verdict[h.InfoHash] = ok
		}
		if !ok {
			if total > 0 {
				total--
			}
			continue
		}
		hits = append(hits, swarmsearch.LocalHit{
			DocType:   h.DocType,
			InfoHash:  h.InfoHash,
			Name:      h.Name,
			SizeBytes: h.SizeBytes,
			FileIndex: h.FileIndex,
			FilePath:  h.FilePath,
			Score:     h.Score,
		})
	}
	return total, hits, nil
}
