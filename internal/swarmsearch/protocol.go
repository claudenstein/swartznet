package swarmsearch

import (
	"bytes"
	"crypto/ed25519"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/swartznet/swartznet/contracts/ltepwire"
)

// announceQueueDepth bounds the outbound peer_announce worker; overflow drops.
const announceQueueDepth = 64

// Capabilities is the node's own advertised capability set: the operator
// sharing prefs (for inbound scope/reject decisions) and the live 64-bit
// services mask (for the outbound peer_announce). The engine supplies both from
// the single ltepwire.Announced producer.
type Capabilities struct {
	Sharing  ltepwire.Sharing
	Services uint64
}

// PeerState is what we know about one remote peer.
type PeerState struct {
	Addr            string
	SeenAt          time.Time
	Supported       bool // advertised sn_search in its LTEP m dict
	RemoteExtID     int
	token           PeerToken
	Services        ltepwire.ServiceBits
	Version         int
	PublisherPubkey [32]byte
	hasPubkey       bool

	// announced is set once a peer_announce was processed for this connection.
	// Frames are dispatched on one goroutine each, so a feature frame (sn_peers,
	// sync) can be processed BEFORE the announce that enables it; such a frame
	// from a not-yet-announced peer is dropped uncharged, not treated as abuse.
	announced bool
	// gossipBroadcast: this connection already triggered the "newly gossip
	// capable" re-broadcast; later bit flips must not repeat it (amplification).
	gossipBroadcast bool
	// Inbound limiters for frames our own code sends rarely (see the consts in
	// ratelimit.go). Guarded by Protocol.mu.
	annBucket   tokenBucket
	peersBucket tokenBucket
	// Outbound pacing of our own sn_peers to this peer (see sendGossip).
	gossipOut      tokenBucket
	gossipDeferred bool
}

type announceReq struct {
	token  PeerToken
	gossip bool // true → send an sn_peers PEX frame instead of a peer_announce
}

// Protocol is the sn_search peer-wire engine. It is owned by the engine, which
// injects the transport, the local searcher, and the capability source, and
// drives it through the anacrolix LTEP callbacks. Safe for concurrent use.
type Protocol struct {
	log *slog.Logger

	mu       sync.Mutex
	peers    map[string]*PeerState
	searcher LocalSearcher
	// membership backs ShareLocal level 1; nil makes that level reject.
	membership SwarmMembership
	transport  Transport
	capsFn     func() Capabilities
	pubkey     [32]byte
	hasPub     bool
	epoch      uint64 // bumped per (addr) mint so a stale token cannot resolve

	idxSink IndexerSink
	endSink EndorsementSink
	// endSource backs the endorsement list of our own peer_announce.
	endSource EndorsementSource
	peerSink  PeerSink

	// Sync (Slice 8): record substrate + reconciliation session registry.
	recordSource RecordSource
	recordSink   RecordSink
	pubObserver  PublisherObserver
	syncMu       sync.Mutex
	syncSessions map[string]map[uint32]*SyncSession // (peerAddr, txid)
	syncBytes    *byteBudget                        // sync_records volume per host per hour

	limiter *rateLimiter
	// beginLimiter throttles sync_begin per remote IP (not ip:port), so one host
	// cannot multiply its allowance by opening many connections.
	beginLimiter *rateLimiter
	ban          *banman
	now          func() time.Time // injectable clock for the per-peer buckets

	// seenDial dedups addresses learned via sn_peers before they reach the
	// PeerSink (bounded, TTL'd); guarded by p.mu.
	seenDial  map[string]time.Time
	seenOrder []string

	// pending outbound queries, keyed by txid, guarded by a SEPARATE mutex so
	// a query awaiting results never blocks peer-state updates.
	pendingMu sync.Mutex
	pending   map[uint32]*pendingQuery
	txid      uint32

	announceCh chan announceReq
	closeOnce  sync.Once
	done       chan struct{}
}

// New constructs a Protocol and starts its outbound-announce worker.
func New(log *slog.Logger) *Protocol {
	if log == nil {
		log = slog.Default()
	}
	p := &Protocol{
		log:          log,
		peers:        make(map[string]*PeerState),
		pending:      make(map[uint32]*pendingQuery),
		limiter:      newRateLimiter(DefaultRateLimit()),
		beginLimiter: newRateLimiter(syncBeginPerIPLimit),
		ban:          newBanman(),
		now:          time.Now,
		seenDial:     make(map[string]time.Time),
		announceCh:   make(chan announceReq, announceQueueDepth),
		done:         make(chan struct{}),
		syncSessions: make(map[string]map[uint32]*SyncSession),
		syncBytes:    newByteBudget(DefaultSyncBytesPerHour),
	}
	go p.announceWorker()
	return p
}

// Close stops the background workers.
func (p *Protocol) Close() {
	p.closeOnce.Do(func() { close(p.done) })
}

// ---- injection (all nil-tolerant, mutex-guarded) ----

// SetSearcher installs (or clears) the local searcher backing inbound queries.
func (p *Protocol) SetSearcher(s LocalSearcher) {
	p.mu.Lock()
	p.searcher = s
	p.mu.Unlock()
}

// SetSwarmMembership installs the source of "which torrents do we share with
// this peer", needed to answer at ShareLocal level 1.
func (p *Protocol) SetSwarmMembership(fn SwarmMembership) {
	p.mu.Lock()
	p.membership = fn
	p.mu.Unlock()
}

// SetTransport installs the engine sender used for outbound frames.
func (p *Protocol) SetTransport(t Transport) {
	p.mu.Lock()
	p.transport = t
	p.mu.Unlock()
}

// SetCapabilitySource installs the func the protocol calls to learn our own
// advertised capabilities (sharing prefs + live services mask).
func (p *Protocol) SetCapabilitySource(fn func() Capabilities) {
	p.mu.Lock()
	p.capsFn = fn
	p.mu.Unlock()
}

// SetPublisherPubkey sets the 32-byte publisher key gossiped in peer_announce
// (only sent when the node is actively publishing). A zero key disables it.
func (p *Protocol) SetPublisherPubkey(pk [32]byte, has bool) {
	p.mu.Lock()
	p.pubkey, p.hasPub = pk, has
	p.mu.Unlock()
}

// SetIndexerSink / SetEndorsementSink install the gossip sinks. The engine wires
// the first to the Layer-D lookup, the daemon the second to publisher admission.
func (p *Protocol) SetIndexerSink(s IndexerSink)         { p.mu.Lock(); p.idxSink = s; p.mu.Unlock() }
func (p *Protocol) SetEndorsementSink(s EndorsementSink) { p.mu.Lock(); p.endSink = s; p.mu.Unlock() }

// SetPeerSink installs the sink for sn_peers-learned addresses (nil-tolerant).
func (p *Protocol) SetPeerSink(s PeerSink) { p.mu.Lock(); p.peerSink = s; p.mu.Unlock() }

// SetRateLimit swaps the inbound-query rate limit.
func (p *Protocol) SetRateLimit(rl RateLimit) { p.limiter.setConfig(rl) }

// ---- LTEP negotiation callbacks (driven by the engine) ----

// NotePeerAdded records a new connection (before the extended handshake). The
// peer is not yet addressable for sn_search until it advertises.
func (p *Protocol) NotePeerAdded(addr string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if _, ok := p.peers[addr]; !ok {
		p.peers[addr] = &PeerState{Addr: addr, SeenAt: time.Now()}
	}
}

// OnRemoteHandshake records the remote's advertised sn_search support from its
// LTEP m dict. `supported` is true iff m["sn_search"] is present with a
// non-zero id. A banned peer is never marked Supported. When a peer newly
// advertises, its PeerToken is minted (the ONLY mint site) and an outbound
// peer_announce is enqueued.
func (p *Protocol) OnRemoteHandshake(addr string, supported bool, remoteExtID int) {
	if p.ban.IsBanned(addr) {
		return
	}
	p.mu.Lock()
	ps := p.peers[addr]
	if ps == nil {
		ps = &PeerState{Addr: addr, SeenAt: time.Now()}
		p.peers[addr] = ps
	}
	wasSupported := ps.Supported
	ps.RemoteExtID = remoteExtID
	var tok PeerToken
	if supported && remoteExtID != 0 {
		ps.Supported = true
		if !wasSupported {
			p.epoch++
			ps.token = PeerToken{addr: addr, epoch: p.epoch}
		}
		tok = ps.token
	}
	newlySupported := supported && remoteExtID != 0 && !wasSupported
	p.mu.Unlock()

	if newlySupported {
		// Enqueue the announce off the read loop (non-blocking, drop on full).
		select {
		case p.announceCh <- announceReq{token: tok}:
		default:
			p.log.Debug("swarmsearch.announce_dropped_queue_full", "addr", addr)
		}
	}
}

// OnPeerClosed drops per-peer state (keeps bans) on disconnect, and releases any
// in-flight sync sessions so their symbol pumps stop immediately instead of
// running to budget exhaustion against a dead connection + lingering until the
// lazy reaper.
func (p *Protocol) OnPeerClosed(addr string) {
	p.mu.Lock()
	delete(p.peers, addr)
	p.mu.Unlock()
	p.limiter.forget(addr)
	p.ban.Forget(addr)
	p.releaseAllSyncSessions(addr)
}

// KnownPeers returns the number of peers we have any state for.
func (p *Protocol) KnownPeers() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.peers)
}

// CapablePeerCount returns the number of peers that advertised sn_search.
func (p *Protocol) CapablePeerCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	n := 0
	for _, ps := range p.peers {
		if ps.Supported {
			n++
		}
	}
	return n
}

func (p *Protocol) nextTxID() uint32 { return atomic.AddUint32(&p.txid, 1) }

// caps reads our own advertised capabilities (nil source ⇒ zero).
func (p *Protocol) caps() Capabilities {
	p.mu.Lock()
	fn := p.capsFn
	p.mu.Unlock()
	if fn == nil {
		return Capabilities{}
	}
	return fn()
}

// announceWorker sends outbound peer_announce frames off the read loop.
func (p *Protocol) announceWorker() {
	for {
		select {
		case <-p.done:
			return
		case req := <-p.announceCh:
			if req.gossip {
				p.sendGossip(req.token)
			} else {
				p.sendAnnounce(req.token)
			}
		}
	}
}

func (p *Protocol) sendAnnounce(tok PeerToken) {
	p.mu.Lock()
	t := p.transport
	pk, hasPub := p.pubkey, p.hasPub
	source := p.endSource
	p.mu.Unlock()
	if t == nil || !tok.valid() {
		return
	}
	pa := ltepwire.PeerAnnounce{Services: p.caps().Services}
	if hasPub {
		pa.Pk = pk[:]
	}
	if source != nil {
		p.attachEndorsements(&pa, source)
	}
	frame, err := ltepwire.EncodePeerAnnounce(pa)
	if err != nil {
		p.log.Debug("swarmsearch.announce_encode_err", "err", err)
		return
	}
	if err := t.SendExtension(tok, frame); err != nil {
		p.log.Debug("swarmsearch.announce_send_err", "addr", tok.Addr(), "err", err)
	}
}

// attachEndorsements adds our signed endorsement list to an announce. A node that
// does not publish announces no key; endorsing is an explicit opt-in to signing as
// oneself, so the list then brings the key along. A key other than the announced one
// could not be checked by the receiver, so nothing is attached. An empty list is
// sent too: it withdraws what an earlier one said.
func (p *Protocol) attachEndorsements(pa *ltepwire.PeerAnnounce, source EndorsementSource) {
	priv, keys := source()
	if len(priv) != ed25519.PrivateKeySize ||
		(len(pa.Pk) > 0 && !bytes.Equal(priv.Public().(ed25519.PublicKey), pa.Pk)) {
		return
	}
	if len(keys) > ltepwire.MaxEndorsedPerAnnounce {
		keys = keys[:ltepwire.MaxEndorsedPerAnnounce]
	}
	signed := *pa
	for _, k := range keys {
		signed.Endorsed = append(signed.Endorsed, append([]byte(nil), k[:]...))
	}
	if err := ltepwire.SignEndorsements(&signed, priv, p.now().Unix()); err == nil {
		*pa = signed
	}
}
