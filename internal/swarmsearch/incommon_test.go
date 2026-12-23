package swarmsearch

import (
	"reflect"
	"strings"
	"testing"

	"github.com/swartznet/swartznet/contracts/ltepwire"
)

func inCommonProtocol(t *testing.T, fs *fakeSearcher) *Protocol {
	t.Helper()
	p := New(testLog())
	t.Cleanup(p.Close)
	p.SetCapabilitySource(func() Capabilities {
		return Capabilities{Sharing: ltepwire.Sharing{ShareLocal: 1, FileHits: true, ContentHits: true}}
	})
	p.SetSearcher(fs)
	return p
}

// ShareLocal 1 asks the searcher ONLY about the torrents the asking peer shares
// with us, and never sends an unrestricted query — not even for a peer that
// shares nothing.
func TestShareLocalOneRestrictsToTorrentsInCommon(t *testing.T) {
	common := map[string][]string{"1.1.1.1:1": {"aa", "bb"}}
	for addr, want := range map[string][]string{"1.1.1.1:1": {"aa", "bb"}, "2.2.2.2:2": nil} {
		fs := &fakeSearcher{}
		p := inCommonProtocol(t, fs)
		p.SetSwarmMembership(func(a string) []string { return common[a] })
		q, _ := ltepwire.EncodeQuery(ltepwire.Query{TxID: 1, Q: "ubuntu"})
		var got []byte
		p.handleQuery(addr, q, func(b []byte) error { got = b; return nil })
		if !fs.last.Restrict || !reflect.DeepEqual(fs.last.InfoHashes, want) {
			t.Fatalf("%s: searcher got %+v, want restricted to %v", addr, fs.last, want)
		}
		if mt, _ := ltepwire.PeekMsgType(got); mt != ltepwire.MsgTypeResult {
			t.Fatalf("%s: reply type %d, want a result", addr, mt)
		}
	}
}

// Level 2 stays unrestricted and level 0 stays closed with a membership source
// installed.
func TestMembershipDoesNotAffectOtherLevels(t *testing.T) {
	for level, served := range map[uint8]bool{0: false, 2: true} {
		fs := &fakeSearcher{}
		p := inCommonProtocol(t, fs)
		p.SetCapabilitySource(func() Capabilities {
			return Capabilities{Sharing: ltepwire.Sharing{ShareLocal: level}}
		})
		p.SetSwarmMembership(func(string) []string { return []string{"aa"} })
		q, _ := ltepwire.EncodeQuery(ltepwire.Query{TxID: 1, Q: "ubuntu"})
		p.handleQuery("1.1.1.1:1", q, func([]byte) error { return nil })
		if (fs.last.Q != "") != served || fs.last.Restrict {
			t.Fatalf("level %d: searcher got %+v, want served=%v unrestricted", level, fs.last, served)
		}
	}
}

// At level 1 neither rank nor order may carry the relevance score (it depends on
// torrents the peer does not share). Level 2 keeps both.
func TestShareLocalOneHidesRelevance(t *testing.T) {
	a, b := strings.Repeat("a", 40), strings.Repeat("b", 40)
	for level, wantRank := range map[uint8]int{1: 0, 2: 1000} {
		fs := &fakeSearcher{total: 2, hits: []LocalHit{
			{DocType: "torrent", InfoHash: b, Name: "b", Score: 9}, {DocType: "torrent", InfoHash: a, Name: "a", Score: 1}}}
		p := inCommonProtocol(t, fs)
		p.SetCapabilitySource(func() Capabilities { return Capabilities{Sharing: ltepwire.Sharing{ShareLocal: level}} })
		p.SetSwarmMembership(func(string) []string { return []string{a, b} })
		q, _ := ltepwire.EncodeQuery(ltepwire.Query{TxID: 1, Q: "ubuntu"})
		var r ltepwire.Result
		p.handleQuery("1.1.1.1:1", q, func(f []byte) error { r, _ = ltepwire.DecodeResult(f); return nil })
		if len(r.Hits) != 2 {
			t.Fatalf("level %d: %d hits", level, len(r.Hits))
		}
		firstIsB := r.Hits[0].N == "b"
		if r.Hits[0].Rank != wantRank || firstIsB != (level == 2) {
			t.Fatalf("level %d: first hit %q rank %d", level, r.Hits[0].N, r.Hits[0].Rank)
		}
	}
}
