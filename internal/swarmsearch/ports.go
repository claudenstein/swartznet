package swarmsearch

import (
	"crypto/ed25519"
	"time"
)

// LocalHit mirrors indexer.SearchHit field-for-field so this package answers
// inbound queries WITHOUT importing internal/indexer (the Layer-L/Layer-S
// isolation law). The engine adapts *indexer.Index → LocalSearcher.
type LocalHit struct {
	DocType   string    // "torrent" | "content"
	InfoHash  string    // 40-char lowercase hex (SHA-1)
	Name      string    // torrent name
	SizeBytes int64     // torrent size
	AddedAt   time.Time // zero ⇒ no freshness stamp on the wire (§6 defect b)
	Seeders   int
	Leechers  int
	FileIndex int    // for content hits
	FilePath  string // for content hits
	Score     float64
}

// LocalQuery is one inbound query as handed to the LocalSearcher.
type LocalQuery struct {
	Q     string
	Limit int
	// Restrict limits the answer to InfoHashes (40-char lowercase hex). It is a
	// separate flag so that "restricted to nothing" can never be mistaken for
	// "unrestricted": Restrict with an empty list must answer nothing.
	Restrict   bool
	InfoHashes []string
}

// LocalSearcher answers inbound sn_search queries against the local index. A
// nil searcher makes every inbound query reject with RejectShuttingDown.
type LocalSearcher interface {
	SearchLocal(q LocalQuery) (total int, hits []LocalHit, err error)
}

// SwarmMembership reports the infohashes (40-char lowercase hex) of the
// torrents we currently share a live connection for with the peer at addr. It
// backs ShareLocal level 1 ("only torrents in common").
type SwarmMembership func(addr string) []string

// IndexerSink receives a publisher pubkey gossiped in a peer_announce, for the
// Layer-D indexer set. origin identifies the announcing host (IPv4, or IPv6 /64)
// so the sink can bound one host's share.
type IndexerSink interface {
	NoteGossipIndexer(pubkey [32]byte, origin string)
}

// EndorsementSink receives a peer_announce's endorsement list, only after its
// signature by the endorser's key and its date were checked. The list replaces
// whatever that endorser said before.
type EndorsementSink interface {
	NoteEndorsements(endorser [32]byte, at int64, candidates [][32]byte)
}

// PeerSink receives sn_search-capable peer addresses ("ip:port", already
// IP-sanity filtered) learned via sn_peers PEX. The engine implements it to
// introduce those addresses to its rendezvous swarms (where the shared infohash
// gives a handshake context). Nil when discovery is off.
type PeerSink interface {
	AddDiscoveredPeers(addrs []string)
}

// PeerToken authorizes an sn_search send to a peer that advertised the
// extension in its LTEP `m` dict. Its fields are unexported and it has no
// exported constructor: the ONLY way to obtain one is for the Protocol to mint
// it from a recorded advertisement (OnRemoteHandshake). This makes "you cannot
// send sn_search to a peer that never advertised it" a compile-time property —
// there is no bare-address send API.
type PeerToken struct {
	addr  string
	epoch uint64
}

// Addr is the remote address the token authorizes. The engine's Transport
// implementation reads it to resolve the live connection.
func (t PeerToken) Addr() string { return t.addr }

// valid reports whether the token was minted (a zero token authorizes nothing).
func (t PeerToken) valid() bool { return t.addr != "" }

// Transport is the engine-supplied sender. It takes a PeerToken, never a bare
// address, so a caller physically cannot address a peer that did not advertise.
type Transport interface {
	SendExtension(peer PeerToken, frame []byte) error
}

// EndorsementSource returns the keys this node vouches for (at most
// ltepwire.MaxEndorsedPerAnnounce) and the key that signs the statement. An empty
// list sends no statement.
type EndorsementSource func() (priv ed25519.PrivateKey, endorsed [][32]byte)

// SetEndorsementSource installs what we vouch for in peer_announce (nil: nothing).
func (p *Protocol) SetEndorsementSource(fn EndorsementSource) {
	p.mu.Lock()
	p.endSource = fn
	p.mu.Unlock()
}
