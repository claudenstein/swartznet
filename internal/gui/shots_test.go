package gui

import (
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/test"

	"github.com/swartznet/swartznet/internal/dhtindex"
	"github.com/swartznet/swartznet/internal/engine"
	"github.com/swartznet/swartznet/internal/indexer"
	"github.com/swartznet/swartznet/internal/searchmux"
	"github.com/swartznet/swartznet/internal/swarmsearch"
)

// TestScreenshots renders every page offscreen to PNG with sample data, so a
// visual change can be reviewed without a display:
//
//	SWARTZNET_GUI_SHOTS=/some/dir go test ./internal/gui -run TestScreenshots
//
// Without the variable it still lays out and paints every page.
func TestScreenshots(t *testing.T) {
	dir := os.Getenv("SWARTZNET_GUI_SHOTS")
	a := newTestApp(t)
	shoot := func(name string) {
		img := a.win.Canvas().Capture()
		if b := img.Bounds(); b.Dx() < 900 || b.Dy() < 600 {
			t.Fatalf("%s rendered at %v", name, b)
		}
		if dir == "" {
			return
		}
		f, err := os.Create(filepath.Join(dir, name+".png"))
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		if err := png.Encode(f, img); err != nil {
			t.Fatal(err)
		}
	}
	shoot("downloads-empty")
	a.dl.show(sampleTorrents())
	a.dl.list.Select(1)
	shoot("downloads")

	a.nav.show(pageSearch)
	shoot("search-empty")
	a.sr.queryEntry.SetText("open access")
	a.sr.swarmChk.SetChecked(true)
	a.sr.dhtChk.SetChecked(true)
	a.sr.buildResults(sampleResults())
	shoot("search")

	a.nav.show(pageStatus)
	for i := range throughputSamples {
		wave := int64((i*37)%50 + i)
		a.st.graph.push(wave*40_000, wave*9_000+int64(i%7)*60_000)
	}
	a.nav.setRates(3_400_000, 820_000)
	shoot("status")
	a.nav.show(pageCompanion)
	shoot("companion")
	a.nav.show(pageSettings)
	shoot("settings")
	a.nav.show(pageDownloads)
	a.dl.confirmRemove()
	shoot("dialog-remove")
	a.win.Canvas().Overlays().Top().Hide()
	p := newFilesPanel(a.daemon.Eng, strings.Repeat("b", 40), nil)
	p.show([]engine.FileSnapshot{
		{DisplayPath: "talks/2008-eremo.txt", Length: 18_300, BytesCompleted: 18_300, Progress: 1, Priority: "high"},
		{Index: 1, DisplayPath: "papers/collected-papers-volume-1.pdf", Length: 88_000_000, BytesCompleted: 31_000_000, Progress: 0.35, Priority: "normal"},
		{Index: 2, DisplayPath: "video/keynote.mkv", Length: 610_000_000, Priority: "none"},
	}, nil)
	d := dialog.NewCustom("Files", "Close", p.content, a.win)
	d.Resize(fyne.NewSize(760, 520))
	d.Show()
	shoot("dialog-files")
}

// newTestApp builds the whole window over a real daemon with no network.
func newTestApp(t *testing.T) *App {
	t.Helper()
	fa := test.NewTempApp(t)
	a := newWithApp(fa, newTestDaemon(t, 1), "v0.0.0-test", "")
	a.cancel() // no polls: tests drive refreshes themselves
	time.Sleep(10 * time.Millisecond)
	a.win.Resize(fyne.NewSize(1080, 700))
	t.Cleanup(a.win.Close)
	return a
}

func sampleTorrents() []engine.TorrentSnapshot {
	return []engine.TorrentSnapshot{
		{InfoHash: strings.Repeat("a", 40), Name: "debian-13.1.0-amd64-DVD-1.iso", Size: 3_990_000_000, BytesCompleted: 3_990_000_000, Progress: 1, Files: 1, IndexedFiles: 1, Indexing: true, ActivePeers: 14, Status: "seeding", UploadRate: 820_000, SignedBy: strings.Repeat("9", 64), TrustedPub: true},
		{InfoHash: strings.Repeat("b", 40), Name: "Guerilla Open Access: collected papers, letters and talks, with a very long title that has to be cut", Size: 734_003_200, BytesCompleted: 311_000_000, BytesMissing: 423_003_200, Progress: 0.42, Files: 212, IndexedFiles: 88, Indexing: true, ActivePeers: 31, Status: "downloading", DownloadRate: 3_400_000, UploadRate: 120_000},
		{InfoHash: strings.Repeat("c", 40), Name: "wikipedia_es_all_nopic.zim", Size: 18_000_000_000, BytesCompleted: 4_100_000_000, BytesMissing: 13_900_000_000, Progress: 0.22, Files: 1, Status: "paused", Paused: true},
		{InfoHash: strings.Repeat("d", 40), Name: "Field recordings, Patagonia 1998", Size: 2_100_000_000, Files: 64, Status: "queued", Queued: true, Indexing: true},
		{InfoHash: strings.Repeat("e", 40), Status: "metadata", ActivePeers: 1},
	}
}

func sampleResults() searchmux.Result {
	return searchmux.Result{
		Local: &indexer.SearchResponse{Total: 2, Hits: []indexer.SearchHit{
			{DocType: "content", InfoHash: strings.Repeat("b", 40), Name: "Guerilla Open Access: collected papers", FilePath: "talks/2008-eremo.txt", FileSize: 18_300, Score: 2.41,
				Fragments: map[string][]string{"text": {"Information is power. But like all power, there are those who want to keep it for themselves. The <mark>Open</mark> <mark>Access</mark> movement has fought valiantly &amp; long"}}},
			{DocType: "torrent", InfoHash: strings.Repeat("f", 40), Name: "open-access-journals-2024", SizeBytes: 9_400_000_000, Score: 1.07, SignedBy: strings.Repeat("9", 64)},
		}},
		Swarm: &swarmsearch.QueryResponse{Asked: 9, Responded: 6, Hits: []swarmsearch.MergedHit{
			{InfoHash: strings.Repeat("1", 40), Name: "Open Access Handbook (epub, pdf)", Size: 48_000_000, Score: 910, Seeders: 23, Sources: []string{"p1", "p2"}},
		}},
		DHT: &dhtindex.LookupResponse{IndexersAsked: 5, IndexersResponded: 4, Hits: []dhtindex.LookupHit{
			{InfoHash: strings.Repeat("2", 40), Name: "arxiv-open-access-snapshot", Size: 112_000_000_000, Score: 0.83, Seeders: 7, Sources: []string{"i1"}, BloomHit: true},
		}},
	}
}
