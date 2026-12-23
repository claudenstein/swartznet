package gui

import (
	"errors"
	"strings"
	"testing"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/test"
	"fyne.io/fyne/v2/widget"

	"github.com/swartznet/swartznet/internal/dhtindex"
	"github.com/swartznet/swartznet/internal/indexer"
	"github.com/swartznet/swartznet/internal/searchmux"
	"github.com/swartznet/swartznet/internal/swarmsearch"
)

// newTestSearchTab builds a search tab under the Fyne test driver with no
// daemon (buildResults never touches it).
func newTestSearchTab(t *testing.T) *searchTab {
	t.Helper()
	test.NewApp()
	t.Cleanup(func() { test.NewApp() })
	return newSearchTab(t.Context(), nil)
}

func cardCount(st *searchTab) int {
	n := 0
	for _, o := range st.resultBox.Objects {
		if _, ok := o.(*hitCard); ok {
			n++
		}
	}
	return n
}

// resultText joins every label rendered in the results area.
func resultText(st *searchTab) string {
	var out []string
	var walk func(fyne.CanvasObject)
	walk = func(o fyne.CanvasObject) {
		if l, ok := o.(*widget.Label); ok {
			out = append(out, l.Text)
			return
		}
		for _, c := range renderedChildren(o) {
			walk(c)
		}
	}
	walk(st.resultBox)
	return strings.Join(out, "\n")
}

// TestSearchRendersPerLayerCards is the DoD surface: buildResults renders one
// card per hit across all three native response types, never merging them, and
// heads each layer with how it went.
func TestSearchRendersPerLayerCards(t *testing.T) {
	st := newTestSearchTab(t)
	st.swarmChk.SetChecked(true)
	st.dhtChk.SetChecked(true)

	res := searchmux.Result{
		Local: &indexer.SearchResponse{Total: 2, Hits: []indexer.SearchHit{
			{DocType: "torrent", InfoHash: strings.Repeat("a", 40), Name: "ubuntu", Score: 1.5, SizeBytes: 4096, SignedBy: strings.Repeat("b", 64)},
			{DocType: "content", InfoHash: strings.Repeat("a", 40), FilePath: "notes.txt", Score: 0.9},
		}},
		Swarm: &swarmsearch.QueryResponse{Asked: 3, Responded: 2, Hits: []swarmsearch.MergedHit{
			{InfoHash: strings.Repeat("c", 40), Name: "debian", Score: 50, Seeders: 7, Sources: []string{"p1"}},
		}},
		DHT: &dhtindex.LookupResponse{IndexersAsked: 2, IndexersResponded: 1, Hits: []dhtindex.LookupHit{
			{InfoHash: strings.Repeat("d", 40), Name: "fedora", Score: 0.7, Seeders: 3, Sources: []string{"i1"}},
		}},
	}
	st.buildResults(res)

	if got := cardCount(st); got != 4 { // 2 local + 1 swarm + 1 dht
		t.Fatalf("card count = %d, want 4 (2L+1S+1D)", got)
	}
	status := resultText(st)
	for _, want := range []string{"This computer", "2 matches", "Connected peers", "1 match, 2 of 3 peers answered", "DHT", "1 match, 1 of 2 indexers answered"} {
		if !strings.Contains(status, want) {
			t.Errorf("status %q missing %q", status, want)
		}
	}
}

// TestSearchLayerErrorRendersInline: a Layer-D error renders inline in the
// section, never as a fatal panic — presentation mirrors §5.9.
func TestSearchLayerErrorRendersInline(t *testing.T) {
	st := newTestSearchTab(t)
	st.dhtChk.SetChecked(true)
	st.buildResults(searchmux.Result{
		Local:  &indexer.SearchResponse{Total: 0, Hits: nil},
		DHTErr: errors.New("dht unreachable"),
	})
	if !strings.Contains(resultText(st), "dht unreachable") {
		t.Errorf("status = %q, want inline DHT error", resultText(st))
	}
}

// TestSearchLayersRenderWhatWasQueried pins the round-9 LOW fix: rendering
// follows the Result (res.Swarm/res.DHT), which runSearch leaves nil for a layer
// it did not query — so an un-queried layer is not rendered — but a layer that WAS
// queried renders even if the user toggled its checkbox off mid-search (before the
// fix, gating on the live checkbox silently dropped already-fetched hits).
func TestSearchLayersRenderWhatWasQueried(t *testing.T) {
	// Not queried → nil Swarm/DHT blocks → only the local card renders.
	st := newTestSearchTab(t) // swarm + dht unchecked
	st.buildResults(searchmux.Result{
		Local: &indexer.SearchResponse{Total: 1, Hits: []indexer.SearchHit{{DocType: "torrent", InfoHash: strings.Repeat("a", 40), Name: "x"}}},
		// Swarm/DHT deliberately nil: runSearch never populates them when unchecked.
	})
	if cardCount(st) != 1 {
		t.Errorf("un-queried swarm/dht layers rendered: %d cards, want 1", cardCount(st))
	}
	if strings.Contains(resultText(st), "Connected peers") || strings.Contains(resultText(st), "DHT") {
		t.Errorf("status shows un-queried layers: %q", resultText(st))
	}

	// Queried (res populated) but the checkbox is now OFF (user toggled it during
	// the multi-second fan-out): the fetched hits must STILL render.
	st2 := newTestSearchTab(t)
	st2.swarmChk.SetChecked(false)
	st2.dhtChk.SetChecked(false)
	st2.buildResults(searchmux.Result{
		Local: &indexer.SearchResponse{Total: 0, Hits: nil},
		Swarm: &swarmsearch.QueryResponse{Asked: 2, Responded: 1, Hits: []swarmsearch.MergedHit{{InfoHash: strings.Repeat("c", 40), Name: "debian"}}},
		DHT:   &dhtindex.LookupResponse{IndexersAsked: 1, IndexersResponded: 1, Hits: []dhtindex.LookupHit{{InfoHash: strings.Repeat("d", 40), Name: "fedora"}}},
	})
	if cardCount(st2) != 2 { // 1 swarm + 1 dht
		t.Errorf("toggling a checkbox off mid-search dropped fetched hits: %d cards, want 2", cardCount(st2))
	}
	if !strings.Contains(resultText(st2), "1 of 2 peers answered") || !strings.Contains(resultText(st2), "1 of 1 indexers answered") {
		t.Errorf("status dropped fetched layers after a toggle: %q", resultText(st2))
	}
}

// TestAboutLicenseIsApache pins the §6 fix: first-party license is Apache-2.0,
// not MIT.
func TestAboutLicenseIsApache(t *testing.T) {
	if !strings.Contains(licenseLine, "Apache-2.0") {
		t.Errorf("license %q must state Apache-2.0 for first-party code", licenseLine)
	}
	if strings.Contains(licenseLine, "MIT") {
		t.Errorf("license %q must NOT claim MIT (the §6 defect)", licenseLine)
	}
}

func TestParseSearchLimit(t *testing.T) {
	cases := map[string]int{"": 20, "  ": 20, "0": 20, "-5": 20, "abc": 20, "7": 7, " 15 ": 15}
	for in, want := range cases {
		if got := parseSearchLimit(in); got != want {
			t.Errorf("parseSearchLimit(%q) = %d, want %d", in, got, want)
		}
	}
}
