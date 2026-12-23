package indexer

import (
	"errors"
	"math"
	"path/filepath"
	"testing"
)

const (
	ihA = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	ihB = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
)

func filterIndex(t *testing.T) *Index {
	t.Helper()
	idx, err := Open(filepath.Join(t.TempDir(), "idx"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = idx.Close() })
	for ih, name := range map[string]string{ihA: "ubuntu alpha", ihB: "ubuntu beta"} {
		if err := idx.IndexTorrent(TorrentDoc{InfoHash: ih, Name: name}); err != nil {
			t.Fatal(err)
		}
	}
	return idx
}

func TestSearchInfoHashesFilter(t *testing.T) {
	t.Parallel()
	idx := filterIndex(t)
	for name, c := range map[string]struct {
		q    string
		only []string
		want int
	}{
		"nil is unrestricted":        {"ubuntu", nil, 2},
		"empty matches nothing":      {"ubuntu", []string{}, 0},
		"one":                        {"ubuntu", []string{ihA}, 1},
		"upper case":                 {"ubuntu", []string{"AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"}, 1},
		"both":                       {"ubuntu", []string{ihA, ihB}, 2},
		"filter alone is not a hit":  {"nothere", []string{ihA}, 0},
		"query cannot escape it":     {"ubuntu infohash:" + ihB, []string{ihA}, 1},
		"negation cannot escape it":  {"-alpha", []string{ihA}, 0},
		"match-all cannot escape it": {"*", []string{ihA}, 1},
	} {
		r, err := idx.Search(SearchRequest{Query: c.q, InfoHashes: c.only})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if len(r.Hits) != c.want || int(r.Total) != c.want {
			t.Errorf("%s: %d hits, total %d, want %d", name, len(r.Hits), r.Total, c.want)
		}
		for _, h := range r.Hits {
			if len(c.only) == 1 && h.InfoHash != ihA {
				t.Errorf("%s: leaked %s", name, h.InfoHash)
			}
		}
	}
	if _, err := idx.Search(SearchRequest{InfoHashes: []string{ihA}}); err == nil {
		t.Error("a filter without a query must be rejected")
	}
}

// A fault of the index itself is not the caller's mistake: it must not be typed
// ErrBadQuery (the API would answer 400 and hide a server problem).
func TestSearchIndexFaultIsNotBadQuery(t *testing.T) {
	t.Parallel()
	idx := filterIndex(t)
	_ = idx.bleve.Close()                 // the store dies under us while the wrapper stays open
	t.Cleanup(func() { idx.bleve = nil }) // runs before idx.Close: bleve panics on a second Close
	_, err := idx.Search(SearchRequest{Query: "ubuntu"})
	if err == nil || errors.Is(err, ErrBadQuery) {
		t.Fatalf("err = %v, want a non-ErrBadQuery failure", err)
	}
	// A broken query on the same broken index is still the caller's mistake.
	if _, err := idx.Search(SearchRequest{Query: "/[/"}); !errors.Is(err, ErrBadQuery) {
		t.Fatalf("err = %v, want ErrBadQuery", err)
	}
}

// The filter narrows the result without changing any score.
func TestSearchInfoHashesFilterKeepsScores(t *testing.T) {
	t.Parallel()
	idx := filterIndex(t)
	score := func(only []string) float64 {
		r, err := idx.Search(SearchRequest{Query: "ubuntu alpha", InfoHashes: only})
		if err != nil {
			t.Fatal(err)
		}
		for _, h := range r.Hits {
			if h.InfoHash == ihA {
				return h.Score
			}
		}
		t.Fatal("hit missing")
		return 0
	}
	if free, filtered := score(nil), score([]string{ihA}); math.Abs(free-filtered) > 1e-9 {
		t.Fatalf("score %v without the filter, %v with it", free, filtered)
	}
}
