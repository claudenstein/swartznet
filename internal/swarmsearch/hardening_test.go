package swarmsearch

import (
	"context"
	"crypto/ed25519"
	"math"
	"net"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/swartznet/swartznet/contracts/ltepwire"
	"github.com/swartznet/swartznet/contracts/record"
)

// ---- Total / malformed ----

// With ContentHits off, a content-only match must not surface as total>0 with no
// hits (that read as "malformed" to our own asker, and leaked the count).
func TestResponderTotalMatchesReturnedHits(t *testing.T) {
	res := decodeReplyResult(t,
		ltepwire.Sharing{ShareLocal: 2, ContentHits: false},
		[]LocalHit{{DocType: "content", InfoHash: capsTestIH, FileIndex: 1, Score: 0.5}}, "n")
	if res.Total != 0 || len(res.Hits) != 0 {
		t.Fatalf("total=%d hits=%d, want 0/0", res.Total, len(res.Hits))
	}
}

func TestResultTotalWithoutHitsIsNotMalformed(t *testing.T) {
	if resultIsMalformed(ltepwire.Result{Total: 3}) {
		t.Fatal("total>0 with no hits must be tolerated (older responders emit it)")
	}
}

// End to end: ten queries to a ContentHits=off responder must not ban it.
func TestAskerDoesNotBanContentHitsOffResponder(t *testing.T) {
	h := newHarness()
	a, b := New(testLog()), New(testLog())
	defer a.Close()
	defer b.Close()
	h.peers["A"], h.peers["B"] = a, b
	b.SetCapabilitySource(func() Capabilities {
		return Capabilities{Sharing: ltepwire.Sharing{ShareLocal: 2}}
	})
	b.SetSearcher(&fakeSearcher{total: 3, hits: []LocalHit{{DocType: "content", InfoHash: capsTestIH, Score: 1}}})
	h.connect("A", "B")
	for i := 0; i < 10; i++ {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		resp, err := a.Query(ctx, QueryRequest{Q: "ubuntu"})
		cancel()
		if err != nil || resp.Responded != 1 {
			t.Fatalf("query %d: resp=%+v err=%v", i, resp, err)
		}
	}
	if a.ban.IsBanned("B") || a.ban.Score("B") != 0 {
		t.Fatalf("honest responder charged: score=%d", a.ban.Score("B"))
	}
}

// ---- outbound query pre-validation ----

func TestQueryTooShortNeverTouchesWire(t *testing.T) {
	p := New(testLog())
	defer p.Close()
	rt := &frameRecorder{}
	p.SetTransport(rt)
	p.OnRemoteHandshake("peer", true, 1)
	for _, q := range []string{"a", " ", " a "} {
		if _, err := p.Query(context.Background(), QueryRequest{Q: q}); err != ErrQueryTooShort {
			t.Errorf("Query(%q) err=%v, want ErrQueryTooShort", q, err)
		}
	}
	rt.mu.Lock()
	defer rt.mu.Unlock()
	for _, f := range rt.frames { // the async peer_announce is fine; a query is not
		if mt, _ := ltepwire.PeekMsgType(f); mt == ltepwire.MsgTypeQuery {
			t.Fatal("a too-short query reached the wire")
		}
	}
}

// ---- merge clamps ----

func TestMergeResponsesClampsHostileRank(t *testing.T) {
	ih := make([]byte, 20)
	for _, rank := range []int{-1 << 62, math.MaxInt64, math.MinInt64, 1000} {
		out := mergeResponses([]incomingResult{
			{fromAddr: "honest", hits: []ltepwire.Hit{{IH: ih, Rank: 900}}},
			{fromAddr: "evil", hits: []ltepwire.Hit{{IH: ih, Rank: rank}}},
		}, 0)
		if s := out[0].Score; s < 0 || s > 1000 {
			t.Fatalf("rank %d: score %d outside 0..1000", rank, s)
		}
	}
}

// ---- isPublicIP ----

func TestIsPublicIPReservedRanges(t *testing.T) {
	for _, s := range []string{"100.64.1.1", "255.255.255.255", "240.0.0.1", "198.18.0.1", "0.1.2.3",
		"192.0.2.5", "198.51.100.1", "203.0.113.9", "64:ff9b::a00:1", "2002:a00:1::1", "fec0::1", "2001:db8::1",
		"::ffff:100.64.1.1", "10.0.0.1", "127.0.0.1"} {
		if isPublicIP(net.ParseIP(s)) {
			t.Errorf("%s must not be public", s)
		}
	}
	for _, s := range []string{"8.8.8.8", "2001:4860::1", "::ffff:8.8.8.8"} {
		if !isPublicIP(net.ParseIP(s)) {
			t.Errorf("%s must be public", s)
		}
	}
}

// ---- ban table ----

func TestBanmanSweepsExpiredAndStaysBounded(t *testing.T) {
	b := newBanman()
	now := time.Unix(1_000_000, 0)
	b.now = func() time.Time { return now }
	for i := 0; i < 10_000; i++ { // distinct ephemeral ports of one host
		b.Add("1.2.3.4:"+strconv.Itoa(i), BanThreshold)
	}
	if len(b.m) > maxBanEntries {
		t.Fatalf("table grew to %d, cap %d", len(b.m), maxBanEntries)
	}
	now = now.Add(BanDuration + time.Hour)
	b.Add("5.6.7.8:1", 1)
	if len(b.m) != 1 {
		t.Fatalf("expired bans not swept: %d entries left", len(b.m))
	}
}

func TestBanmanIsBannedDeletesExpired(t *testing.T) {
	b := newBanman()
	now := time.Unix(1_000_000, 0)
	b.now = func() time.Time { return now }
	b.Add("a:1", BanThreshold)
	now = now.Add(BanDuration + time.Second)
	if b.IsBanned("a:1") || len(b.m) != 0 {
		t.Fatalf("expired ban kept: %d entries", len(b.m))
	}
}

// ---- peer_announce / sn_peers limits ----

type blockingTransport struct{ release chan struct{} }

func (b *blockingTransport) SendExtension(PeerToken, []byte) error { <-b.release; return nil }

// A peer toggling BitPeerGossip must not make us re-broadcast on every flip,
// and the excess announces are charged.
func TestPeerAnnounceFlipFlopBounded(t *testing.T) {
	p := New(testLog())
	bt := &blockingTransport{release: make(chan struct{})}
	p.SetTransport(bt)
	defer func() { close(bt.release); p.Close() }()
	for _, a := range []string{"1.1.1.1:1", "2.2.2.2:1", "3.3.3.3:1"} {
		injectGossipPeer(p, a)
	}
	const x = "9.9.9.9:9"
	p.NotePeerAdded(x)
	p.OnRemoteHandshake(x, true, 1)
	before := len(p.announceCh)
	on := ltepwire.PeerAnnounce{Services: uint64(ltepwire.BitPeerGossip)}
	for i := 0; i < 1000; i++ {
		pa := ltepwire.PeerAnnounce{}
		if i%2 == 0 {
			pa = on
		}
		p.handlePeerAnnounce(x, pa)
	}
	if grew := len(p.announceCh) - before; grew > 4 {
		t.Fatalf("flip-flopping enqueued %d gossip sends, want <= 4 (one broadcast per connection)", grew)
	}
	if p.ban.Score(x) == 0 {
		t.Fatal("excess peer_announce frames were not charged")
	}
}

func TestSnPeersRateLimitedAndDeduped(t *testing.T) {
	p := New(testLog())
	defer p.Close()
	now := time.Unix(1_000_000, 0)
	p.now = func() time.Time { return now }
	sink := &fakePeerSink{}
	p.SetPeerSink(sink)
	injectGossipPeer(p, "8.8.8.8:2")

	// Dedup: the same address twice reaches the sink once.
	same, _ := ltepwire.EncodeSnPeers([]ltepwire.CompactAddr{cAddr("1.2.3.4", 6881)})
	p.handleSnPeers("8.8.8.8:2", same)
	p.handleSnPeers("8.8.8.8:2", same)
	if got := sink.snapshot(); len(got) != 1 {
		t.Fatalf("duplicate address delivered %d times", len(got))
	}
	// Rate limit: 100 frames in one instant, each with a fresh address.
	for i := 0; i < 100; i++ {
		f, _ := ltepwire.EncodeSnPeers([]ltepwire.CompactAddr{cAddr("5.6.7."+strconv.Itoa(i+1), 6881)})
		p.handleSnPeers("8.8.8.8:2", f)
	}
	if got := len(sink.snapshot()); got > snPeersBurst {
		t.Fatalf("sink received %d addresses from 101 frames, want <= burst %d", got, snPeersBurst)
	}
	// v0.9.x senders do not pace, so the excess must not walk them to a ban.
	if got := p.ban.Score("8.8.8.8:2"); got != 0 {
		t.Fatalf("excess sn_peers frames were charged %d", got)
	}
}

// ---- dispatch reordering ----

// A feature frame processed before the peer_announce that enables it (one
// goroutine per frame) is dropped without a charge; after the announce it is
// abuse and is charged.
func TestFeatureFrameBeforeAnnounceNotCharged(t *testing.T) {
	p := New(testLog())
	defer p.Close()
	p.NotePeerAdded("peer")
	p.OnRemoteHandshake("peer", true, 1)
	peers, _ := ltepwire.EncodeSnPeers([]ltepwire.CompactAddr{cAddr("1.2.3.4", 1)})
	begin, _ := ltepwire.EncodeSyncBegin(ltepwire.SyncBegin{TxID: 1})
	p.HandleMessage("peer", peers, nil)
	p.HandleMessage("peer", begin, nil)
	if s := p.ban.Score("peer"); s != 0 {
		t.Fatalf("pre-announce frames charged %d", s)
	}
	pa, _ := ltepwire.EncodePeerAnnounce(ltepwire.PeerAnnounce{})
	p.HandleMessage("peer", pa, nil)
	p.HandleMessage("peer", peers, nil)
	if p.ban.Score("peer") != ScoreUnexpectedMessage {
		t.Fatalf("post-announce sn_peers without the bit: score=%d", p.ban.Score("peer"))
	}
}

// ---- record cache ----

func foreignRec(t *testing.T, kw string, ts int64) LocalRecord {
	t.Helper()
	pub, priv, _ := ed25519.GenerateKey(nil)
	var pk [32]byte
	copy(pk[:], pub)
	var ih [20]byte
	r, err := record.SignAndMine(priv, pk, kw, ih, ts, 0)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestRecordCacheForeignNeverEvictsLocal(t *testing.T) {
	c := NewRecordCache()
	c.SetMaxRecords(10)
	now := time.Now().Unix()
	own := foreignRec(t, "own", now)
	c.Add(own)
	for i := 0; i < 50; i++ {
		c.AddForeign(foreignRec(t, "k"+strconv.Itoa(i), now))
	}
	if _, ok := c.Get(own.ElementID()); !ok {
		t.Fatal("local record evicted by foreign flood")
	}
	if c.Len() > 10 {
		t.Fatalf("len %d over cap", c.Len())
	}
	// A cache full of local records refuses foreign ones.
	c2 := NewRecordCache()
	c2.SetMaxRecords(2)
	c2.Add(foreignRec(t, "a", now))
	c2.Add(foreignRec(t, "b", now))
	if c2.AddForeign(foreignRec(t, "c", now)) {
		t.Fatal("foreign record accepted into a cache full of local ones")
	}
}

func TestRecordCachePerPublisherQuota(t *testing.T) {
	c := NewRecordCache()
	c.SetMaxRecords(1000)
	c.SetMaxPerPublisher(3)
	pub, priv, _ := ed25519.GenerateKey(nil)
	var pk [32]byte
	copy(pk[:], pub)
	accepted := 0
	for i := 0; i < 10; i++ {
		var ih [20]byte
		r, _ := record.SignAndMine(priv, pk, "kw"+strconv.Itoa(i), ih, time.Now().Unix(), 0)
		if c.AddForeign(r) {
			accepted++
		}
	}
	if accepted != 3 {
		t.Fatalf("accepted %d records from one publisher, want 3", accepted)
	}
}

func TestIngestRejectsRecordsOutsideFreshnessWindow(t *testing.T) {
	p := New(testLog())
	defer p.Close()
	c := NewRecordCache()
	p.SetRecordSink(c)
	now := p.now()
	ok := foreignRec(t, "ok", now.Unix())
	future := foreignRec(t, "future", now.Add(10*365*24*time.Hour).Unix())
	old := foreignRec(t, "old", now.Add(-MaxRecordAge-time.Hour).Unix())
	p.ingestSyncRecords("peer", []LocalRecord{ok, future, old})
	if c.Len() != 1 {
		t.Fatalf("cache has %d records, want only the fresh one", c.Len())
	}
	if _, found := c.Get(ok.ElementID()); !found {
		t.Fatal("fresh record missing")
	}
	if p.ban.Score("peer") != 0 {
		t.Fatal("clock-skewed records must not be charged")
	}
}

// ---- sync caps ----

func TestResponderSessionRefusesInboundSymbols(t *testing.T) {
	s := NewSyncSession(1, RoleResponder, nil)
	if err := s.ApplySymbols(ltepwire.SyncSymbols{TxID: 1}); err != ErrSyncPhase {
		t.Fatalf("err=%v, want ErrSyncPhase", err)
	}
}

func TestGlobalSyncSessionCap(t *testing.T) {
	p := New(testLog())
	defer p.Close()
	for i := 0; i < maxSyncSessionsGlobal; i++ {
		addr := "10.0.0." + strconv.Itoa(i) + ":1"
		if r, _ := p.registerSyncSessionIfUnderCap(addr, NewSyncSession(1, RoleResponder, nil), MaxSyncSessionsPerPeer); r != regOK {
			t.Fatalf("session %d refused: %v", i, r)
		}
	}
	if r, _ := p.registerSyncSessionIfUnderCap("11.0.0.1:1", NewSyncSession(1, RoleResponder, nil), MaxSyncSessionsPerPeer); r != regGlobalCap {
		t.Fatalf("over the global cap got %v, want regGlobalCap", r)
	}
	if n := p.syncSessionTotal(); n != maxSyncSessionsGlobal {
		t.Fatalf("total %d", n)
	}
}

type endRecorder struct {
	mu       sync.Mutex
	statuses []string
}

func (r *endRecorder) SendExtension(_ PeerToken, frame []byte) error {
	if mt, _ := ltepwire.PeekMsgType(frame); mt == ltepwire.MsgTypeSyncEnd {
		if e, err := ltepwire.DecodeSyncEnd(frame); err == nil {
			r.mu.Lock()
			r.statuses = append(r.statuses, e.Status)
			r.mu.Unlock()
		}
	}
	return nil
}

// Many connections from one IP share one sync_begin allowance.
func TestSyncBeginLimitedPerIP(t *testing.T) {
	p := New(testLog())
	defer p.Close()
	er := &endRecorder{}
	p.SetTransport(er)
	begin, _ := ltepwire.EncodeSyncBegin(ltepwire.SyncBegin{TxID: 1})
	const n = 20
	for i := 0; i < n; i++ {
		addr := "8.8.8.8:" + strconv.Itoa(1000+i)
		p.NotePeerAdded(addr)
		p.OnRemoteHandshake(addr, true, 1)
		pa, _ := ltepwire.EncodePeerAnnounce(ltepwire.PeerAnnounce{Services: uint64(ltepwire.BitSetReconciliation)})
		p.HandleMessage(addr, pa, nil)
		p.HandleMessage(addr, begin, nil)
	}
	er.mu.Lock()
	defer er.mu.Unlock()
	conv, abort := 0, 0
	for _, s := range er.statuses {
		switch s {
		case ltepwire.SyncStatusConverged:
			conv++
		case ltepwire.SyncStatusAborted:
			abort++
		}
	}
	if conv != syncBeginPerIPLimit.Burst || abort != n-conv {
		t.Fatalf("converged=%d aborted=%d, want %d/%d", conv, abort, syncBeginPerIPLimit.Burst, n-syncBeginPerIPLimit.Burst)
	}
}

func TestResponderStopsAtNegotiatedMaxBytes(t *testing.T) {
	s := NewSyncSession(1, RoleResponder, nil)
	if err := s.ApplyBegin(ltepwire.SyncBegin{TxID: 1, ElementSize: ltepwire.RIBLTElementSize, MaxBytes: 300}); err != nil {
		t.Fatal(err)
	}
	r := foreignRec(t, "kw", time.Now().Unix())
	if _, err := s.BuildRecordsFrame([]LocalRecord{r}, nil); err != nil {
		t.Fatalf("first record fits: %v", err)
	}
	if _, err := s.BuildRecordsFrame([]LocalRecord{r, r, r, r}, nil); err != ErrSyncBytesBudgetExceeded {
		t.Fatalf("err=%v, want ErrSyncBytesBudgetExceeded", err)
	}
}

// Honest burst: many peers joining at once make us gossip to every capable
// peer once per join. Our own pacing must stay within the limit the receiver
// applies (snPeersBurst), or the honest sender gets charged and banned.
func TestSendGossipPacedBelowReceiverLimit(t *testing.T) {
	p := New(testLog())
	defer p.Close()
	rec := &frameRecorder{}
	p.SetTransport(rec)
	now := time.Unix(2_000_000, 0)
	p.now = func() time.Time { return now }
	tok := injectGossipPeer(p, "8.8.8.8:1")
	for i := 0; i < 30; i++ {
		injectGossipPeer(p, "9.9.9."+strconv.Itoa(i+1)+":6881")
	}
	for i := 0; i < 30; i++ {
		p.sendGossip(tok)
	}
	if got := len(rec.snPeers()); got > snPeersBurst {
		t.Fatalf("sent %d sn_peers to one peer in an instant, receiver burst is %d", got, snPeersBurst)
	}
	if got := len(rec.snPeers()); got == 0 {
		t.Fatal("pacing suppressed every frame")
	}
	// The deferred request is re-sent by its timer once the bucket refilled.
	before := len(rec.snPeers())
	p.mu.Lock()
	now = now.Add(time.Minute)
	p.mu.Unlock()
	deadline := time.Now().Add(6 * time.Second)
	for len(rec.snPeers()) <= before {
		if time.Now().After(deadline) {
			t.Fatal("deferred gossip was never sent")
		}
		time.Sleep(50 * time.Millisecond)
	}
}
