package gui

import (
	"errors"
	"math"
	"strings"
	"testing"
	"time"

	"fyne.io/fyne/v2/test"
	"fyne.io/fyne/v2/widget"

	"github.com/swartznet/swartznet/internal/companion"
	"github.com/swartznet/swartznet/internal/engine"
)

// A typo in a limit used to parse as 0, which removed the limit. It must now
// change nothing and say which field is wrong.
func TestSettingsRejectsBadLimitsWithoutChangingAny(t *testing.T) {
	test.NewTempApp(t)
	d := newTestDaemon(t, 1)
	d.Eng.SetUploadLimitBytesPerSec(50 * 1024)
	d.Eng.SetDownloadLimitBytesPerSec(200 * 1024)
	d.Eng.SetMaxActiveDownloads(4)
	se := newSettingsTab(d)
	if se.ulEntry.Text != "50" || se.dlEntry.Text != "200" || se.maxEntry.Text != "4" {
		t.Fatalf("fields = %q %q %q", se.ulEntry.Text, se.dlEntry.Text, se.maxEntry.Text)
	}

	se.ulEntry.SetText("75")  // valid, but must not be applied on its own
	se.dlEntry.SetText("2OO") // letters O
	se.applyLimits()
	if ul, dl := d.Eng.UploadLimitBytesPerSec(), d.Eng.DownloadLimitBytesPerSec(); ul != 50*1024 || dl != 200*1024 {
		t.Fatalf("limits changed to %d / %d after a bad input", ul, dl)
	}
	if !strings.Contains(se.ratesNote.Text, "Download limit") {
		t.Errorf("message %q does not name the wrong field", se.ratesNote.Text)
	}

	se.dlEntry.SetText("")
	se.maxEntry.SetText("2")
	se.applyLimits()
	if ul, dl, n := d.Eng.UploadLimitBytesPerSec(), d.Eng.DownloadLimitBytesPerSec(), d.Eng.MaxActiveDownloads(); ul != 75*1024 || dl != 0 || n != 2 {
		t.Fatalf("applied %d / %d / %d, want 76800 / 0 / 2", ul, dl, n)
	}
}

func TestLimitFieldRoundTrip(t *testing.T) {
	for _, bps := range []int64{0, 1, 1023, 1024, 1500, 999_999, 123_456_789} {
		got, err := parseKiB(formatKiB(bps))
		if err != nil || got != bps {
			t.Errorf("%d B/s came back as %d (%v)", bps, got, err)
		}
	}
	if got, _ := parseKiB("0.0001"); got != 1 {
		t.Errorf("a tiny limit became %d; 0 would mean no limit", got)
	}
	for _, bad := range []string{"-1", "abc", "NaN", "Inf", "1e30"} {
		if _, err := parseKiB(bad); err == nil {
			t.Errorf("parseKiB(%q) accepted", bad)
		}
	}
	for _, bad := range []string{"-1", "1.5", "x"} {
		if _, err := parseCount(bad); err == nil {
			t.Errorf("parseCount(%q) accepted", bad)
		}
	}
}

// The highlight must move with the selected torrent, so what looks selected is
// what the buttons act on; and it must clear when that torrent is gone.
func TestDownloadsHighlightFollowsTorrent(t *testing.T) {
	a := newTestApp(t)
	dl := a.dl
	b, c := strings.Repeat("b", 40), strings.Repeat("c", 40)
	dl.show([]engine.TorrentSnapshot{{InfoHash: b, Files: 1}, {InfoHash: c, Files: 1, Paused: true}})
	dl.list.Select(0)

	dl.show([]engine.TorrentSnapshot{{InfoHash: strings.Repeat("a", 40)}, {InfoHash: b, Files: 1}, {InfoHash: c}})
	if dl.selected != 1 || dl.selectedIH != b {
		t.Fatalf("selection = row %d %q, want row 1 %q", dl.selected, dl.selectedIH, b)
	}
	if dl.pauseBtn.Disabled() || !dl.resumeBtn.Disabled() {
		t.Error("a running torrent should offer Pause and not Resume")
	}

	dl.show([]engine.TorrentSnapshot{{InfoHash: c}})
	if dl.selected != -1 || dl.selectedIH != "" || !dl.removeBtn.Disabled() {
		t.Errorf("selection survived removal: row %d %q", dl.selected, dl.selectedIH)
	}
}

// Remove is one click away from Pause, so it must ask first.
func TestRemoveAsksFirst(t *testing.T) {
	a := newTestApp(t)
	_, raw := mustBuildSingleFileTorrent(t, "keep.bin", []byte("keep me"))
	h, err := a.daemon.Eng.AddTorrentBytes(raw)
	if err != nil {
		t.Fatal(err)
	}
	a.dl.refresh()
	a.dl.list.Select(snapshotIndexOf(a.dl, h.InfoHashHex()))
	count := func() int { return len(a.daemon.Eng.TorrentSnapshots()) }

	test.Tap(a.dl.removeBtn)
	if count() != 1 {
		t.Fatal("Remove acted before the user confirmed")
	}
	pop := a.win.Canvas().Overlays().Top()
	if pop == nil {
		t.Fatal("no confirmation shown")
	}
	test.Tap(findButtonNamed(pop, "Cancel"))
	if count() != 1 {
		t.Fatal("Cancel removed the torrent")
	}
	test.Tap(a.dl.removeBtn)
	test.Tap(findButtonNamed(a.win.Canvas().Overlays().Top(), "Remove"))
	if count() != 0 {
		t.Fatal("confirmed Remove did nothing")
	}
}

func TestFollowRowsAreStable(t *testing.T) {
	following := map[[32]byte]string{{3}: "zeta", {1}: "alpha", {2}: "alpha", {4}: ""}
	sync := func(p [32]byte) companion.SyncResult {
		if p == [32]byte{3} {
			return companion.SyncResult{Err: errors.New("no route")}
		}
		return companion.SyncResult{TorrentsImported: 1, ContentImported: 2}
	}
	for range 20 { // map order is random: one pass proves nothing
		rows := followRows(following, sync)
		var got []byte
		for _, r := range rows {
			got = append(got, r.pub[0])
		}
		if string(got) != "\x04\x01\x02\x03" {
			t.Fatalf("order = %v", got)
		}
		if !rows[3].failed || !strings.Contains(rows[3].note, "no route") {
			t.Fatalf("sync error not shown: %+v", rows[3])
		}
		if !strings.Contains(rows[1].note, "1 torrent and 2 text parts") {
			t.Fatalf("note = %q", rows[1].note)
		}
	}
}

func TestNavigationShowsOnePage(t *testing.T) {
	a := newTestApp(t)
	for i := range a.nav.pages {
		test.Tap(a.nav.buttons[i])
		for j, p := range a.nav.pages {
			if p.content.Visible() != (i == j) {
				t.Errorf("on page %d, page %d visible = %v", i, j, p.content.Visible())
			}
		}
	}
	a.nav.show(99) // out of range is ignored
	if a.nav.current != pageSettings {
		t.Errorf("current = %d", a.nav.current)
	}
}

func TestProgressNeverRoundsUpToDone(t *testing.T) {
	for _, c := range []struct {
		p     float64
		cells int
		text  string
	}{{0, 0, "0%"}, {0.0001, 1, "0%"}, {0.5, 24, "50%"}, {0.9999, 47, "99%"}, {1, 48, "100%"}, {math.NaN(), 0, ""}} {
		if got := filledCells(c.p, 48); got != c.cells {
			t.Errorf("filledCells(%v) = %d, want %d", c.p, got, c.cells)
		}
		if c.text != "" && percent(c.p) != c.text {
			t.Errorf("percent(%v) = %q, want %q", c.p, percent(c.p), c.text)
		}
	}
}

func TestThroughputKeepsNewestSamples(t *testing.T) {
	test.NewTempApp(t)
	g := newThroughput()
	for i := range throughputSamples + 25 {
		g.push(int64(i), -5)
	}
	if len(g.down) != throughputSamples || g.down[0] != 25 || g.up[0] != 0 {
		t.Errorf("len=%d first=%d up=%d", len(g.down), g.down[0], g.up[0])
	}
	if g.peak() != 1024 {
		t.Errorf("idle peak = %d, want the 1 KiB/s floor", g.peak())
	}
}

// File text reaches the page as escaped HTML with <mark> around matches. Only
// those marks are styling; anything else must stay visible as plain text.
func TestExcerptSegments(t *testing.T) {
	var got []string
	for _, s := range excerptSegments("a &lt;b&gt; <mark>hit</mark> [x](http://e)\nend <mark>cut") {
		seg := s.(*widget.TextSegment)
		mark := ""
		if seg.Style.TextStyle.Bold {
			mark = "*"
		}
		got = append(got, mark+seg.Text)
	}
	if want := "a <b> |*hit| [x](http://e) end |*cut"; strings.Join(got, "|") != want {
		t.Errorf("got %q, want %q", strings.Join(got, "|"), want)
	}
}

// Every hit offers a download, except one the engine already has.
func TestSearchDownloadButton(t *testing.T) {
	a := newTestApp(t)
	_, raw := mustBuildSingleFileTorrent(t, "have.bin", []byte("already here"))
	h, err := a.daemon.Eng.AddTorrentBytes(raw)
	if err != nil {
		t.Fatal(err)
	}
	res := sampleResults()
	res.Swarm.Hits[0].InfoHash = h.InfoHashHex()
	a.sr.buildResults(res)
	var labels []string
	for _, o := range a.sr.resultBox.Objects {
		if c, ok := o.(*hitCard); ok {
			switch {
			case findButtonNamed(c, "Download") != nil:
				labels = append(labels, "Download")
			case findButtonNamed(c, "Added") != nil && findButtonNamed(c, "Added").Disabled():
				labels = append(labels, "Added")
			}
		}
	}
	if got := strings.Join(labels, " "); got != "Download Download Added Download" {
		t.Errorf("buttons = %q", got)
	}
	if m := magnetFor("ab", "x & y"); m != "magnet:?xt=urn:btih:ab&dn=x+%26+y" {
		t.Errorf("magnet = %q", m)
	}
}

// Rows must fit the window: a long name is cut, never pushed past the edge.
func TestPagesFitSmallWindow(t *testing.T) {
	a := newTestApp(t)
	a.dl.show(sampleTorrents())
	a.dl.list.Select(1)
	a.sr.buildResults(sampleResults())
	if m := a.nav.content.MinSize(); m.Width > 1080 || m.Height > 700 {
		t.Errorf("window cannot shrink below %v", m)
	}
}

func TestHumanDuration(t *testing.T) {
	for in, want := range map[int64]string{-1: "0s", 59: "59s", 200: "3m 20s", 7500: "2h 5m", 90000: "1d 1h"} {
		if got := humanDuration(in); got != want {
			t.Errorf("humanDuration(%d) = %q, want %q", in, got, want)
		}
	}
}

// Changing a priority must reach the engine for that file only, and rebinding a
// recycled row to another file must not change anything.
func TestFilesPanelSetsPriority(t *testing.T) {
	a := newTestApp(t)
	eng := a.daemon.Eng
	_, raw := mustBuildSingleFileTorrent(t, "one.bin", []byte("priorities"))
	h, err := eng.AddTorrentBytes(raw)
	if err != nil {
		t.Fatal(err)
	}
	ih := h.InfoHashHex()
	p := newFilesPanel(eng, ih, func(err error) { t.Error(err) })
	if len(p.files) != 1 {
		t.Fatalf("files = %d", len(p.files))
	}
	var calls []string
	row := newFileRow()
	row.set(engine.FileSnapshot{Priority: "none"}, func(v string) { calls = append(calls, v) })
	row.set(engine.FileSnapshot{Priority: "high"}, func(v string) { calls = append(calls, v) })
	if len(calls) != 0 {
		t.Fatalf("rebinding a row changed priorities: %v", calls)
	}
	row.prio.SetSelected("Skip")
	if len(calls) != 1 || calls[0] != "none" {
		t.Fatalf("choosing Skip sent %v", calls)
	}

	p.setAll("none")
	deadline := time.Now().Add(3 * time.Second)
	for {
		files, err := eng.TorrentFiles(ih)
		if err != nil {
			t.Fatal(err)
		}
		if files[0].Priority == "none" {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("priority = %q after Skip all", files[0].Priority)
		}
		time.Sleep(5 * time.Millisecond)
	}
}
