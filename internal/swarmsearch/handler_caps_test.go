package swarmsearch

import (
	"testing"

	"github.com/swartznet/swartznet/contracts/ltepwire"
)

// decodeReplyResult runs handleQuery with the given caps + hits and returns the
// decoded Result frame the responder put on the wire.
func decodeReplyResult(t *testing.T, caps ltepwire.Sharing, hits []LocalHit, scope string) ltepwire.Result {
	t.Helper()
	p := New(testLog())
	t.Cleanup(func() { p.Close() })
	p.SetCapabilitySource(func() Capabilities { return Capabilities{Sharing: caps} })
	p.SetSearcher(&fakeSearcher{total: len(hits), hits: hits})

	var frame []byte
	reply := func(f []byte) error { frame = append([]byte(nil), f...); return nil }
	q, err := ltepwire.EncodeQuery(ltepwire.Query{TxID: 1, Q: "ubuntu", Scope: scope})
	if err != nil {
		t.Fatal(err)
	}
	p.handleQuery("peer", q, reply)
	if frame == nil {
		t.Fatal("responder produced no result frame")
	}
	res, err := ltepwire.DecodeResult(frame)
	if err != nil {
		t.Fatalf("decode result: %v", err)
	}
	return res
}

const capsTestIH = "1111111111111111111111111111111111111111"

func capsTestHits() []LocalHit {
	return []LocalHit{
		{DocType: "torrent", InfoHash: capsTestIH, Name: "ubuntu.iso", SizeBytes: 100, Score: 0.9},
		{DocType: "content", InfoHash: capsTestIH, Name: "ubuntu.iso", FileIndex: 2, FilePath: "/home/user/secret.pdf", Score: 0.8},
	}
}

// TestQueryResponseWithholdsContentWhenContentHitsOff pins the round-6 fix: a
// node that shares local NAMES but not content/file info must not leak content
// matches or file paths — even for a scope="n" query that unsupportedScope
// always accepts. The name hit is returned; the content match is withheld.
func TestQueryResponseWithholdsContentWhenContentHitsOff(t *testing.T) {
	res := decodeReplyResult(t,
		ltepwire.Sharing{ShareLocal: 2, FileHits: false, ContentHits: false},
		capsTestHits(), "n")

	if len(res.Hits) != 1 || res.Hits[0].N != "ubuntu.iso" {
		t.Fatalf("name hit not returned: %+v", res.Hits)
	}
	if len(res.Hits[0].Matches) != 0 {
		t.Errorf("content/file matches leaked despite ContentHits=false: %+v", res.Hits[0].Matches)
	}
}

// TestQueryResponseWithholdsContentOnlyTorrent: a torrent that surfaced ONLY via
// content must not appear at all when ContentHits is off.
func TestQueryResponseWithholdsContentOnlyTorrent(t *testing.T) {
	res := decodeReplyResult(t,
		ltepwire.Sharing{ShareLocal: 2, FileHits: false, ContentHits: false},
		[]LocalHit{{DocType: "content", InfoHash: capsTestIH, Name: "ubuntu.iso", FileIndex: 0, FilePath: "/secret.pdf", Score: 0.7}},
		"n")
	if len(res.Hits) != 0 {
		t.Errorf("a content-only torrent leaked despite ContentHits=false: %+v", res.Hits)
	}
}

// TestQueryResponseStripsFilePathWhenFileHitsOff: with ContentHits on but
// FileHits off, the content match is shared but its per-file PATH is stripped
// (the file index survives).
func TestQueryResponseStripsFilePathWhenFileHitsOff(t *testing.T) {
	res := decodeReplyResult(t,
		ltepwire.Sharing{ShareLocal: 2, FileHits: false, ContentHits: true},
		capsTestHits(), "n")

	if len(res.Hits) != 1 || len(res.Hits[0].Matches) != 1 {
		t.Fatalf("content match dropped despite ContentHits=true: %+v", res.Hits)
	}
	m := res.Hits[0].Matches[0]
	if m.FP != "" {
		t.Errorf("file path leaked despite FileHits=false: %q", m.FP)
	}
	if m.FI != 2 {
		t.Errorf("file index lost: got %d, want 2", m.FI)
	}
}

// TestQueryResponseFullShareKeepsEverything guards against over-filtering: with
// both caps on, content matches AND file paths are shared.
func TestQueryResponseFullShareKeepsEverything(t *testing.T) {
	res := decodeReplyResult(t,
		ltepwire.Sharing{ShareLocal: 2, FileHits: true, ContentHits: true},
		capsTestHits(), "nfc")
	if len(res.Hits) != 1 || len(res.Hits[0].Matches) != 1 {
		t.Fatalf("full-share dropped a content match: %+v", res.Hits)
	}
	if res.Hits[0].Matches[0].FP != "/home/user/secret.pdf" {
		t.Errorf("full-share stripped the file path: %q", res.Hits[0].Matches[0].FP)
	}
}

// TestQueryResponseNormalizesRank pins the N2 fix: the wire `rank` field is a
// relative 0-1000 score, NOT a saturating `int(rawBleveScore*1000)`. A raw Bleve
// relevance above 1.0 must no longer clamp every hit to 1000 — the best hit in
// the set maps to 1000 and lower-scoring hits scale proportionally, restoring
// the field's intended relative-ranking meaning.
func TestQueryResponseNormalizesRank(t *testing.T) {
	hits := []LocalHit{
		{DocType: "torrent", InfoHash: "1111111111111111111111111111111111111111", Name: "best.iso", Score: 12.5},
		{DocType: "torrent", InfoHash: "2222222222222222222222222222222222222222", Name: "worse.iso", Score: 2.5},
	}
	res := decodeReplyResult(t, ltepwire.Sharing{ShareLocal: 2}, hits, "")

	rankBy := map[string]int{}
	for _, h := range res.Hits {
		rankBy[h.N] = h.Rank
	}
	if rankBy["best.iso"] != 1000 {
		t.Errorf("best hit rank = %d, want 1000 (normalized to the max)", rankBy["best.iso"])
	}
	if rankBy["worse.iso"] != 200 {
		t.Errorf("worse hit rank = %d, want 200 (2.5/12.5 * 1000)", rankBy["worse.iso"])
	}
	// The pre-fix behavior would have clamped BOTH to 1000 (12.5*1000 and
	// 2.5*1000 both exceed the 1000 cap); assert that no longer happens.
	if rankBy["worse.iso"] >= 1000 {
		t.Error("lower-scoring hit saturated at 1000 — rank not normalized")
	}
}

// TestNormalizeRankEdgeCases pins the normalizeRank helper's boundaries directly.
func TestNormalizeRankEdgeCases(t *testing.T) {
	cases := []struct {
		score, max int
		want       int
	}{
		{0, 0, 0},      // empty / all-zero → 0
		{5, 0, 0},      // non-positive max → 0
		{-1, 10, 0},    // negative score → 0
		{10, 10, 1000}, // best hit → 1000
	}
	for _, tc := range cases {
		if got := normalizeRank(float64(tc.score), float64(tc.max)); got != tc.want {
			t.Errorf("normalizeRank(%d,%d) = %d, want %d", tc.score, tc.max, got, tc.want)
		}
	}
}

// TestHitQueryLimitClamping pins the handler's limit clamp (coverage gap #4):
// a query with limit<=0 or limit>100 is silently reduced to the 50 default
// before hitting the local searcher, while an in-range limit passes through
// unchanged. This is the documented defensive behavior, now locked in.
func TestHitQueryLimitClamping(t *testing.T) {
	cases := []struct {
		name   string
		qLimit int
		want   int
	}{
		{"zero clamps to default", 0, 50},
		{"negative clamps to default", -5, 50},
		{"over cap clamps to default", 101, 50},
		{"in range passes through", 25, 25},
		{"at cap passes through", 100, 100},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fs := &fakeSearcher{total: 1, hits: []LocalHit{
				{DocType: "torrent", InfoHash: capsTestIH, Name: "ubuntu.iso", Score: 1},
			}}
			p := New(testLog())
			t.Cleanup(func() { p.Close() })
			p.SetCapabilitySource(func() Capabilities { return Capabilities{Sharing: ltepwire.Sharing{ShareLocal: 2}} })
			p.SetSearcher(fs)
			q, err := ltepwire.EncodeQuery(ltepwire.Query{TxID: 1, Q: "ubuntu", Limit: tc.qLimit})
			if err != nil {
				t.Fatal(err)
			}
			p.handleQuery("peer", q, func([]byte) error { return nil })
			if fs.lastLimit != tc.want {
				t.Fatalf("searcher got limit %d, want %d", fs.lastLimit, tc.want)
			}
		})
	}
}
