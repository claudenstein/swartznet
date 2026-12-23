package daemon

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"reflect"
	"testing"
	"time"

	"github.com/swartznet/swartznet/internal/dhtindex"
	"github.com/swartznet/swartznet/internal/httpapi"
	"github.com/swartznet/swartznet/internal/indexer"
	"github.com/swartznet/swartznet/internal/swarmsearch"
)

func TestLimitDHTHits(t *testing.T) {
	mk := func(n int) *dhtindex.LookupResponse {
		r := &dhtindex.LookupResponse{IndexersAsked: 3, IndexersResponded: 2}
		for i := 0; i < n; i++ {
			r.Hits = append(r.Hits, dhtindex.LookupHit{InfoHash: string(rune('a' + i))})
		}
		return r
	}
	in := mk(8)
	got := limitDHTHits(in, 5)
	if len(got.Hits) != 5 || got.IndexersAsked != 3 || got.IndexersResponded != 2 {
		t.Fatalf("limit 5: hits=%d asked=%d responded=%d", len(got.Hits), got.IndexersAsked, got.IndexersResponded)
	}
	if len(in.Hits) != 8 {
		t.Fatalf("input mutated: %d hits", len(in.Hits))
	}
	if g := limitDHTHits(in, 0); len(g.Hits) != 8 {
		t.Fatalf("limit 0 must not cap, got %d", len(g.Hits))
	}
	if g := limitDHTHits(in, 20); len(g.Hits) != 8 {
		t.Fatalf("limit above len must not cap, got %d", len(g.Hits))
	}
	if limitDHTHits(nil, 5) != nil {
		t.Fatal("nil response must stay nil")
	}
}

func TestClampSearchTimeout(t *testing.T) {
	def := 2 * time.Second
	for _, c := range []struct {
		ms   int
		want time.Duration
	}{
		{0, def}, {-5, def}, {1, time.Millisecond}, {1500, 1500 * time.Millisecond},
		{30000, maxSearchTimeout}, {30001, maxSearchTimeout}, {1 << 30, maxSearchTimeout},
	} {
		if got := clampSearchTimeout(c.ms, def); got != c.want {
			t.Errorf("clampSearchTimeout(%d) = %v, want %v", c.ms, got, c.want)
		}
	}
}

func TestDHTBlockMapsAllFields(t *testing.T) {
	resp := &dhtindex.LookupResponse{IndexersAsked: 4, IndexersResponded: 3, Hits: []dhtindex.LookupHit{{
		InfoHash: "ab", Name: "n", Seeders: 7, Size: 99, Files: 2, Sources: []string{"s1"}, Score: 0.5, BloomHit: true,
	}}}
	got := dhtBlock(resp, nil)
	want := &httpapi.DHTBlock{IndexersAsked: 4, IndexersResponded: 3, Hits: []httpapi.DHTHit{{
		InfoHash: "ab", Name: "n", Size: 99, Seeders: 7, Score: 0.5, BloomHit: true, Sources: []string{"s1"},
	}}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("dhtBlock = %+v, want %+v", got, want)
	}
	if b := dhtBlock(nil, nil); b.Hits == nil || len(b.Hits) != 0 || b.Error != "" {
		t.Fatalf("nil resp: %+v", b)
	}
	if b := dhtBlock(resp, errors.New("boom")); b.Error != "boom" || len(b.Hits) != 0 || b.Hits == nil {
		t.Fatalf("error resp: %+v", b)
	}
}

func TestSwarmBlockMapsAllFields(t *testing.T) {
	resp := &swarmsearch.QueryResponse{Asked: 5, Responded: 3, Rejected: 2, Hits: []swarmsearch.MergedHit{{
		InfoHash: "cd", Name: "m", Size: 12, Seeders: 4, Score: 800, Sources: []string{"1.2.3.4:5"},
	}}}
	got := swarmBlock(resp, nil)
	want := &httpapi.SwarmBlock{Asked: 5, Responded: 3, Rejected: 2, Hits: []httpapi.SwarmHit{{
		InfoHash: "cd", Name: "m", Size: 12, Seeders: 4, Score: 800, Sources: []string{"1.2.3.4:5"},
	}}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("swarmBlock = %+v, want %+v", got, want)
	}
	if b := swarmBlock(nil, nil); b.Hits == nil || len(b.Hits) != 0 {
		t.Fatalf("nil resp: %+v", b)
	}
	if b := swarmBlock(resp, errors.New("down")); b.Error != "down" || b.Asked != 0 {
		t.Fatalf("error resp: %+v", b)
	}
}

func TestLocalBlockMapsAllFields(t *testing.T) {
	resp := &indexer.SearchResponse{Total: 9, Hits: []indexer.SearchHit{{
		DocType: "content", InfoHash: "ef", Name: "x", SizeBytes: 3, FileIndex: 1, FilePath: "a/b",
		Mime: "text/plain", Extractor: "plain", Score: 1.5, SignedBy: "pk",
		Fragments: map[string][]string{"text": {"<mark>q</mark>"}},
	}}}
	got := localBlock(resp)
	want := httpapi.LocalBlock{Total: 9, Hits: []httpapi.LocalHit{{
		DocType: "content", InfoHash: "ef", Name: "x", SizeBytes: 3, FileIndex: 1, FilePath: "a/b",
		Mime: "text/plain", Extractor: "plain", Score: 1.5, SignedBy: "pk",
		Fragments: map[string][]string{"text": {"<mark>q</mark>"}},
	}}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("localBlock = %+v, want %+v", got, want)
	}
	if b := localBlock(nil); b.Hits == nil {
		t.Fatal("nil resp must give a non-nil Hits (JSON [] not null)")
	}
}

// TestControllerAdapterTorrentSnapshot drives a real engine (DHT off, no
// network): the DTO must carry every engine snapshot field, matched by name.
func TestControllerAdapterTorrentSnapshot(t *testing.T) {
	d, err := New(context.Background(), Options{
		Cfg: testConfig(t),
		Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	a := &controllerAdapter{eng: d.Eng}
	const ih = "0123456789abcdef0123456789abcdef01234567"
	if _, err := a.AddMagnetURI("magnet:?xt=urn:btih:" + ih); err != nil {
		t.Fatal(err)
	}
	snaps := a.TorrentSnapshots()
	if len(snaps) != 1 || snaps[0].InfoHash != ih {
		t.Fatalf("snapshots = %+v", snaps)
	}
	src := d.Eng.TorrentSnapshots()[0]
	sv, dv := reflect.ValueOf(src), reflect.ValueOf(snaps[0])
	for i := 0; i < sv.NumField(); i++ {
		name := sv.Type().Field(i).Name
		df := dv.FieldByName(name)
		if !df.IsValid() {
			t.Errorf("engine snapshot field %s has no DTO counterpart", name)
			continue
		}
		if !reflect.DeepEqual(sv.Field(i).Interface(), df.Interface()) {
			t.Errorf("field %s: engine %v, DTO %v", name, sv.Field(i).Interface(), df.Interface())
		}
	}
	if snaps[0].Status != "metadata" {
		t.Errorf("status = %q, want metadata (no peers, no info)", snaps[0].Status)
	}
}

func TestConfirmFlagRejectBadInfohash(t *testing.T) {
	d, err := New(context.Background(), Options{
		Cfg: testConfig(t),
		Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	for _, bad := range []string{"", "zz", "0123", "0123456789abcdef0123456789abcdef0123456789"} {
		if _, err := d.Confirm(bad); !errors.Is(err, httpapi.ErrBadInfohash) {
			t.Errorf("Confirm(%q) = %v, want ErrBadInfohash", bad, err)
		}
		if _, err := d.Flag(bad); !errors.Is(err, httpapi.ErrBadInfohash) {
			t.Errorf("Flag(%q) = %v, want ErrBadInfohash", bad, err)
		}
	}
	up := "0123456789ABCDEF0123456789ABCDEF01234567"
	if _, err := decodeInfohash(up); err != nil {
		t.Errorf("uppercase hex must decode: %v", err)
	}
}
