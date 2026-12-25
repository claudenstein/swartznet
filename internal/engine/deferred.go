package engine

import (
	"net"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/anacrolix/torrent"
	"github.com/anacrolix/torrent/metainfo"
)

// Until a magnet's metadata arrives nobody knows whether the torrent is private
// (BEP-27), so its connections stay plain BitTorrent: no sn_search in our
// handshake and no tracking. Once the torrent proves public, the peers that did
// offer sn_search are reconnected, because the extension can only be offered in
// the handshake.

// deferredConns holds the state of that rule. Its own lock, taken inside
// anacrolix callbacks (client lock held), so it must never call into the client.
type deferredConns struct {
	mu sync.Mutex
	// public lists infohashes public by construction whose metadata is not needed:
	// rendezvous swarms and companion indexes.
	public map[metainfo.Hash]bool
	// waiting maps a connection made too early, whose peer offers sn_search, to the
	// address that peer can be dialed at.
	waiting map[*torrent.PeerConn]*net.TCPAddr
	// retried lists the peers already given their one later reconnection.
	retried    map[retryKey]bool
	retryDelay time.Duration
}

type retryKey struct {
	ih   metainfo.Hash
	addr string
}

const maxRetried = 4096

// sameClient reports whether an extended handshake comes from another SwartzNet
// node (the library names the main module there). Two nodes that opened the same
// magnet both hold the extension back, so its absence alone proves nothing.
func sameClient(v string) bool { return strings.Contains(strings.ToLower(v), "swartznet") }

// retryOnce reports whether this peer may be reconnected later because it still
// did not offer sn_search after we did; true once per torrent and address.
func (d *deferredConns) retryOnce(ih metainfo.Hash, addr string) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	k := retryKey{ih, addr}
	if d.retried[k] || len(d.retried) >= maxRetried {
		return false
	}
	d.retried[k] = true
	return true
}

func newDeferredConns() *deferredConns {
	return &deferredConns{public: make(map[metainfo.Hash]bool), waiting: make(map[*torrent.PeerConn]*net.TCPAddr), retried: make(map[retryKey]bool), retryDelay: 10 * time.Second}
}

func (d *deferredConns) markPublic(ih metainfo.Hash) {
	d.mu.Lock()
	d.public[ih] = true
	d.mu.Unlock()
}

func (d *deferredConns) unmarkPublic(ih metainfo.Hash) {
	d.mu.Lock()
	delete(d.public, ih)
	d.mu.Unlock()
}

// mayOffer reports whether pc's torrent is known to be public.
func (d *deferredConns) mayOffer(pc *torrent.PeerConn) bool {
	if connPrivate(pc) {
		return false
	}
	t := pc.Torrent()
	if t == nil {
		return false
	}
	if t.Info() != nil {
		return true
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.public[t.InfoHash()]
}

func (d *deferredConns) wait(pc *torrent.PeerConn, addr *net.TCPAddr) {
	d.mu.Lock()
	d.waiting[pc] = addr
	d.mu.Unlock()
}

func (d *deferredConns) forget(pc *torrent.PeerConn) {
	d.mu.Lock()
	delete(d.waiting, pc)
	d.mu.Unlock()
}

// take removes and returns the waiting connections of one torrent.
func (d *deferredConns) take(t *torrent.Torrent) map[*torrent.PeerConn]*net.TCPAddr {
	d.mu.Lock()
	defer d.mu.Unlock()
	out := make(map[*torrent.PeerConn]*net.TCPAddr)
	for pc, addr := range d.waiting {
		if pc.Torrent() == t {
			out[pc] = addr
			delete(d.waiting, pc)
		}
	}
	return out
}

// redialAddr is where the peer of an established connection can be dialed again,
// or nil when that is not certain: only if the address we are connected to is the
// one it listens on. Closing any other connection (a peer behind NAT that dialed
// us) could lose the peer for good.
func redialAddr(remote string, listenPort int) *net.TCPAddr {
	host, portStr, err := net.SplitHostPort(remote)
	if err != nil {
		return nil
	}
	ip := net.ParseIP(host)
	port, err := strconv.Atoi(portStr)
	if ip == nil || err != nil || port == 0 || port != listenPort {
		return nil
	}
	return &net.TCPAddr{IP: ip, Port: port}
}

// reconnectDeferred reopens h's early connections to sn_search peers, now that
// its metadata shows a public torrent.
func (e *Engine) reconnectDeferred(h *Handle) {
	for pc, addr := range e.deferred.take(h.T) {
		go e.reconnect(h, pc, addr)
	}
}

// retryLater reconnects a SwartzNet peer that had no metadata yet when we met it;
// by then it has probably fetched it, over this very connection.
func (e *Engine) retryLater(ih metainfo.Hash, pc *torrent.PeerConn, addr *net.TCPAddr) {
	select {
	case <-e.bgCtx.Done():
		return
	case <-time.After(e.deferred.retryDelay):
	}
	if h, err := e.HandleByInfoHash(ih); err == nil && !h.isPrivate() && connListed(h.T, pc) {
		e.reconnect(h, pc, addr)
	}
}

func (e *Engine) reconnect(h *Handle, pc *torrent.PeerConn, addr *net.TCPAddr) {
	_ = pc.Close()
	// anacrolix refuses to dial an address it is still connected to.
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	for i := 0; i < 250 && connListed(h.T, pc); i++ {
		select {
		case <-e.bgCtx.Done():
			return
		case <-h.removed:
			return
		case <-tick.C:
		}
	}
	e.redial(h, addr)
}

// redial dials addr until a connection to it exists, waiting 1, 2, 4, 8 and 16 s
// between tries. The library forgets a peer whose dial fails, and we closed a
// working connection to get here: without DHT or trackers it may be the only one.
func (e *Engine) redial(h *Handle, addr *net.TCPAddr) {
	peer := []torrent.PeerInfo{{Addr: addr, Source: torrent.PeerSourceDirect}}
	for wait := time.Second; ; wait *= 2 {
		h.T.AddPeers(peer)
		if wait > 16*time.Second {
			return
		}
		select {
		case <-e.bgCtx.Done():
			return
		case <-h.removed:
			return
		case <-time.After(wait):
		}
		for _, c := range h.T.PeerConns() {
			if c.RemoteAddr.String() == addr.String() {
				return
			}
		}
	}
}

func connListed(t *torrent.Torrent, pc *torrent.PeerConn) bool {
	for _, c := range t.PeerConns() {
		if c == pc {
			return true
		}
	}
	return false
}

// hintWaits are the pauses before each new try at a magnet's own peers.
var hintWaits = []time.Duration{2 * time.Second, 4 * time.Second, 8 * time.Second, 16 * time.Second, 32 * time.Second}

// retryHints dials the peers named in a magnet (x.pe) again while nobody has given
// us the metadata. The library dials them once and forgets those that fail, such as
// a node that is just starting; without DHT or trackers there is no one else.
func (e *Engine) retryHints(h *Handle, uri string) {
	m, err := metainfo.ParseMagnetUri(uri)
	if err != nil || len(m.Params["x.pe"]) == 0 {
		return
	}
	var peers []torrent.PeerInfo
	for _, a := range m.Params["x.pe"] {
		peers = append(peers, torrent.PeerInfo{Addr: torrent.StringAddr(a), Source: torrent.PeerSourceDirect, Trusted: true})
	}
	for _, wait := range hintWaits {
		select {
		case <-h.T.GotInfo():
			return
		case <-e.bgCtx.Done():
			return
		case <-h.removed:
			return
		case <-time.After(wait):
		}
		if len(h.T.PeerConns()) == 0 {
			h.T.AddPeers(peers)
		}
	}
}
