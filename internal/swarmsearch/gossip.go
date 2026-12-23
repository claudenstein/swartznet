package swarmsearch

import (
	"net"
	"strconv"
	"time"

	"github.com/swartznet/swartznet/contracts/ltepwire"
)

// handleSnPeers ingests an inbound sn_peers PEX frame (msg_type 9). It accepts
// gossip ONLY from a peer that advertised BitPeerGossip (the consent model — a
// peer that sends PEX without opting in is charged), decodes + IP-sanity-filters
// the addresses, and hands the dialable ones to the PeerSink (the engine, which
// introduces them to its rendezvous swarms).
func (p *Protocol) handleSnPeers(addr string, payload []byte) {
	p.mu.Lock()
	ps, ok := p.peers[addr]
	if !ok {
		p.mu.Unlock()
		return
	}
	if !ps.Services.Has(ltepwire.BitPeerGossip) {
		announced := ps.announced
		p.mu.Unlock()
		// A frame can be processed before the peer_announce that opts the peer in
		// (one goroutine per frame). Only a peer that DID announce without the
		// bit is misbehaving; a not-yet-announced one is dropped uncharged.
		if announced {
			p.ban.Add(addr, ScoreUnexpectedMessage)
		}
		return
	}
	allowed := ps.peersBucket.allow(p.now(), snPeersBurst, snPeersRefillEvery)
	p.mu.Unlock()
	if !allowed {
		// Dropped, not charged: released v0.9.x nodes send one frame per newly
		// gossip-capable peer with no pacing, so a burst of joins is honest.
		return
	}
	addrs, err := ltepwire.DecodeSnPeers(payload)
	if err != nil {
		p.ban.Add(addr, ScoreBadBencode)
		return
	}
	dial := make([]string, 0, len(addrs))
	for _, a := range addrs {
		if s, ok := compactToDial(a); ok {
			dial = append(dial, s)
		}
	}
	p.mu.Lock()
	sink := p.peerSink
	dial = p.filterNewDialLocked(dial)
	p.mu.Unlock()
	if sink != nil && len(dial) > 0 {
		sink.AddDiscoveredPeers(dial)
	}
}

// filterNewDialLocked drops addresses already handed to the sink within
// seenDialTTL, so the same address cannot be pushed into the rendezvous swarms
// over and over. The set is bounded (FIFO eviction). Caller holds p.mu.
func (p *Protocol) filterNewDialLocked(dial []string) []string {
	now := p.now()
	out := dial[:0]
	for _, d := range dial {
		if t, ok := p.seenDial[d]; ok && now.Sub(t) < seenDialTTL {
			continue
		}
		if _, ok := p.seenDial[d]; !ok {
			p.seenOrder = append(p.seenOrder, d)
		}
		p.seenDial[d] = now
		out = append(out, d)
	}
	for len(p.seenOrder) > seenDialCap {
		delete(p.seenDial, p.seenOrder[0])
		p.seenOrder = p.seenOrder[1:]
	}
	return out
}

// peerHasGossip reports whether the peer advertised BitPeerGossip.
func (p *Protocol) peerHasGossip(addr string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	ps, ok := p.peers[addr]
	return ok && ps.Services.Has(ltepwire.BitPeerGossip)
}

// gossipToAllLocked enqueues an sn_peers introduction to EVERY gossip-capable
// peer. Called (caller holds p.mu) when a peer newly advertises BitPeerGossip:
// the new peer learns the existing peers AND — crucially — the existing peers
// learn the new one. A one-shot introduction to just the new peer would starve
// early-arriving peers of every later arrival (they were gossiped an empty/small
// list at connect and never re-notified). Enqueue is non-blocking (safe under
// p.mu); a saturated queue drops and the next new-peer event re-broadcasts.
func (p *Protocol) gossipToAllLocked() {
	for _, ps := range p.peers {
		if !ps.Supported || !ps.Services.Has(ltepwire.BitPeerGossip) {
			continue
		}
		select {
		case p.announceCh <- announceReq{token: ps.token, gossip: true}:
		default:
			p.log.Debug("swarmsearch.gossip_dropped_queue_full", "addr", ps.Addr)
		}
	}
}

// sendGossip builds and sends an sn_peers frame to the token's peer: the
// addresses of OTHER peers that advertised BitPeerGossip (consent), excluding
// the recipient and any non-public address, capped at MaxPeersPerGossip.
func (p *Protocol) sendGossip(tok PeerToken) {
	recipient := tok.Addr()
	p.mu.Lock()
	// Pace our own sn_peers per recipient below the limit the receiver applies
	// (snPeersBurst / snPeersRefillEvery, with a margin of 2 for jitter). Every
	// newly gossip-capable peer triggers a frame to EVERY capable peer, so a
	// burst of joins would otherwise trip the recipient's limiter and get this
	// honest node charged. An over-pace request is deferred, not dropped: one
	// timer per peer re-queues it, and the frame then carries the full list.
	if ps := p.peers[recipient]; ps != nil && !ps.gossipOut.allow(p.now(), snPeersBurst-2, snPeersRefillEvery) {
		if !ps.gossipDeferred {
			ps.gossipDeferred = true
			time.AfterFunc(snPeersRefillEvery, func() { p.releaseDeferredGossip(tok) })
		}
		p.mu.Unlock()
		return
	}
	t := p.transport
	addrs := make([]ltepwire.CompactAddr, 0, ltepwire.MaxPeersPerGossip)
	for a, ps := range p.peers {
		if a == recipient || !ps.Supported || !ps.Services.Has(ltepwire.BitPeerGossip) {
			continue
		}
		if ca, ok := addrToCompact(a); ok {
			addrs = append(addrs, ca)
			if len(addrs) >= ltepwire.MaxPeersPerGossip {
				break
			}
		}
	}
	p.mu.Unlock()
	if t == nil || !tok.valid() || len(addrs) == 0 {
		return
	}
	frame, err := ltepwire.EncodeSnPeers(addrs)
	if err != nil {
		p.log.Debug("swarmsearch.gossip_encode_err", "err", err)
		return
	}
	if err := t.SendExtension(tok, frame); err != nil {
		p.log.Debug("swarmsearch.gossip_send_err", "addr", recipient, "err", err)
	}
}

// releaseDeferredGossip re-queues an sn_peers introduction that sendGossip
// deferred for pacing.
func (p *Protocol) releaseDeferredGossip(tok PeerToken) {
	p.mu.Lock()
	if ps := p.peers[tok.Addr()]; ps != nil {
		ps.gossipDeferred = false
	}
	p.mu.Unlock()
	select {
	case p.announceCh <- announceReq{token: tok, gossip: true}:
	default:
	}
}

// addrToCompact parses an "ip:port" peer address into a compact endpoint,
// accepting only public numeric addresses (so we neither leak nor propagate
// loopback/private/link-local peers).
func addrToCompact(addr string) (ltepwire.CompactAddr, bool) {
	host, portStr, err := net.SplitHostPort(addr)
	if err != nil {
		return ltepwire.CompactAddr{}, false
	}
	ip := net.ParseIP(host)
	if !isPublicIP(ip) {
		return ltepwire.CompactAddr{}, false
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port <= 0 || port > 65535 {
		return ltepwire.CompactAddr{}, false
	}
	if v4 := ip.To4(); v4 != nil {
		return ltepwire.CompactAddr{IP: v4, Port: uint16(port)}, true
	}
	return ltepwire.CompactAddr{IP: ip.To16(), Port: uint16(port)}, true
}

// compactToDial renders a received compact endpoint as an "ip:port" dial string,
// accepting only public addresses (SSRF guard — a hostile gossip cannot steer us
// at loopback/private/link-local hosts).
func compactToDial(a ltepwire.CompactAddr) (string, bool) {
	ip := net.IP(a.IP)
	if !isPublicIP(ip) || a.Port == 0 {
		return "", false
	}
	return net.JoinHostPort(ip.String(), strconv.Itoa(int(a.Port))), true
}

// nonPublicNets are ranges that are not routable public unicast but pass the
// stdlib's IsPrivate/IsLoopback/... checks: CGNAT, "this network", IETF and
// documentation blocks, benchmarking, reserved/broadcast, and the IPv6 NAT64,
// 6to4, site-local and documentation ranges.
var nonPublicNets = func() []*net.IPNet {
	var out []*net.IPNet
	for _, c := range []string{
		"0.0.0.0/8", "100.64.0.0/10", "192.0.0.0/24", "192.0.2.0/24",
		"198.18.0.0/15", "198.51.100.0/24", "203.0.113.0/24", "240.0.0.0/4",
		"64:ff9b::/96", "2002::/16", "fec0::/10", "2001:db8::/32",
	} {
		_, n, err := net.ParseCIDR(c)
		if err != nil {
			panic(err)
		}
		out = append(out, n)
	}
	return out
}()

// isPublicIP reports whether ip is a routable public unicast address — rejecting
// unspecified, loopback, private, link-local, multicast, and the reserved ranges
// in nonPublicNets (which includes 255.255.255.255 via 240.0.0.0/4).
func isPublicIP(ip net.IP) bool {
	if ip == nil {
		return false
	}
	if ip.IsUnspecified() || ip.IsLoopback() || ip.IsPrivate() ||
		ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() ||
		ip.IsMulticast() || ip.IsInterfaceLocalMulticast() {
		return false
	}
	for _, n := range nonPublicNets {
		if n.Contains(ip) { // Contains normalizes v4-mapped IPv6 itself
			return false
		}
	}
	return true
}
