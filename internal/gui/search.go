package gui

import (
	"context"
	"fmt"
	"html"
	"image/color"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/layout"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"

	"github.com/swartznet/swartznet/internal/daemon"
	"github.com/swartznet/swartznet/internal/searchmux"
)

// searchTab renders the three-layer search. It NEVER fans out itself: it issues
// one Daemon.Search and renders the shared searchmux.Result as separate L/S/D
// sections. Confirm/Flag on a card route through the daemon's shared spam path.
type searchTab struct {
	content    fyne.CanvasObject
	d          *daemon.Daemon
	queryEntry *widget.Entry
	swarmChk   *widget.Check
	dhtChk     *widget.Check
	limitEntry *widget.Entry
	searchBtn  *widget.Button
	statusLbl  *widget.Label
	progress   *widget.ProgressBarInfinite
	resultBox  *fyne.Container
	scroll     *container.Scroll
	win        func() fyne.Window
	have       map[string]bool // infohashes already in the engine, per result set

	// afterSearch is a test seam invoked after results are rendered (nil in prod).
	afterSearch func()
}

func newSearchTab(_ context.Context, d *daemon.Daemon) *searchTab {
	st := &searchTab{d: d}
	st.queryEntry = widget.NewEntry()
	st.queryEntry.SetPlaceHolder("Search names and the text inside files")
	st.queryEntry.OnSubmitted = func(string) { st.runSearch() }
	st.searchBtn = widget.NewButtonWithIcon("Search", theme.SearchIcon(), st.runSearch)
	st.searchBtn.Importance = widget.HighImportance
	st.swarmChk = widget.NewCheck("Connected peers", nil)
	st.dhtChk = widget.NewCheck("DHT", nil)
	st.limitEntry = widget.NewEntry()
	st.limitEntry.SetPlaceHolder("20")
	st.limitEntry.SetText("20")
	st.statusLbl = mutedLabel("")
	st.statusLbl.Truncation = fyne.TextTruncateEllipsis
	st.statusLbl.Hide()
	st.progress = widget.NewProgressBarInfinite()
	st.progress.Stop()
	st.progress.Hide()
	st.resultBox = container.NewVBox(searchIntro())

	queryRow := container.NewBorder(nil, nil, nil, st.searchBtn, st.queryEntry)
	optionsRow := container.NewBorder(nil, nil,
		rowOf(
			flushLeft(mutedLabel("Look in")),
			container.NewHBox(dot(colLocal), widget.NewLabel("This computer")),
			container.NewHBox(dot(colSwarm), st.swarmChk),
			container.NewHBox(dot(colDHT), st.dhtChk),
		),
		rowOf(mutedLabel("Results per source"), minSize(64, 0, st.limitEntry)),
	)
	header := container.NewVBox(queryRow, optionsRow, st.progress, flushLeft(st.statusLbl))
	st.scroll = container.NewVScroll(st.resultBox)
	st.content = page("Search", nil, header, st.scroll)
	return st
}

func searchIntro() fyne.CanvasObject {
	return inset(0, 50, emptyState(theme.SearchIcon(), "Search three places at once",
		"Your own index is always searched. Tick peers or the DHT to ask the network too.", nil))
}

func parseSearchLimit(text string) int {
	text = strings.TrimSpace(text)
	if text == "" {
		return 20
	}
	n, err := strconv.Atoi(text)
	if err != nil || n <= 0 {
		return 20
	}
	return n
}

func (st *searchTab) runSearch() {
	q := strings.TrimSpace(st.queryEntry.Text)
	// Enter in the query field bypasses the disabled button, so check it here:
	// two searches in flight would race to render.
	if q == "" || st.searchBtn.Disabled() {
		return
	}
	limit := parseSearchLimit(st.limitEntry.Text)
	doSwarm, doDHT := st.swarmChk.Checked, st.dhtChk.Checked
	st.searchBtn.Disable()
	st.say("Searching…")
	st.progress.Show()
	st.progress.Start()
	st.resultBox.RemoveAll()

	go func() {
		// One deadline bounds the network layers; Daemon.Search fans out through
		// the SAME mux the web/CLI use — no GUI-private reconciliation.
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		res := st.d.Search(ctx, searchmux.Query{
			Text: q, Limit: limit, Swarm: doSwarm, DHT: doDHT, Highlight: true,
		})
		fyne.Do(func() {
			st.searchBtn.Enable()
			st.progress.Stop()
			st.progress.Hide()
			st.buildResults(res)
			if st.afterSearch != nil {
				st.afterSearch()
			}
		})
	}()
}

// buildResults renders each layer's native response as its own section: a header
// saying how that layer went (or its error), then its cards. Layers are never
// merged.
func (st *searchTab) buildResults(res searchmux.Result) {
	st.resultBox.RemoveAll()
	st.have = st.torrentSet()

	// Layer L.
	switch {
	case res.LocalErr != nil:
		st.addSection("This computer", res.LocalErr.Error(), colLocal)
	case res.Local != nil:
		st.addSection("This computer", matches(int(res.Local.Total)), colLocal)
		for _, h := range res.Local.Hits {
			c := &hitCard{layer: colLocal, name: h.Name, infohash: h.InfoHash}
			size := h.SizeBytes
			if h.DocType == "content" {
				size = h.FileSize
				if c.name == "" {
					c.name = h.FilePath
				} else if h.FilePath != "" {
					c.details = append(c.details, h.FilePath)
				}
			}
			if size > 0 {
				c.details = append(c.details, humanBytes(size))
			}
			if h.SignedBy != "" {
				c.details = append(c.details, "signed by "+short8(h.SignedBy))
			}
			c.details = append(c.details, fmt.Sprintf("score %.2f", h.Score))
			c.excerpt = bestExcerpt(h.Fragments)
			st.addHitCard(c)
		}
	}

	// Layer S — render based on what was actually QUERIED (res.Swarm/SwarmErr),
	// NOT the live checkbox: the user may toggle the box during the multi-second
	// swarm fan-out, and gating on the live state would silently drop hits that
	// were already fetched. res.Swarm is nil when the layer wasn't queried, so the
	// switch renders it only when it ran.
	switch {
	case res.SwarmErr != nil:
		st.addSection("Connected peers", res.SwarmErr.Error(), colSwarm)
	case res.Swarm != nil:
		st.addSection("Connected peers", fmt.Sprintf("%s, %d of %d peers answered",
			matches(len(res.Swarm.Hits)), res.Swarm.Responded, res.Swarm.Asked), colSwarm)
		for _, h := range res.Swarm.Hits {
			st.addHitCard(&hitCard{layer: colSwarm, name: h.Name, infohash: h.InfoHash,
				details: networkDetails(h.Size, h.Seeders, len(h.Sources), fmt.Sprintf("score %d", h.Score))})
		}
	}

	// Layer D — likewise gated on res.DHT/DHTErr, not the live checkbox.
	switch {
	case res.DHTErr != nil:
		st.addSection("DHT", res.DHTErr.Error(), colDHT)
	case res.DHT != nil:
		st.addSection("DHT", fmt.Sprintf("%s, %d of %d indexers answered",
			matches(len(res.DHT.Hits)), res.DHT.IndexersResponded, res.DHT.IndexersAsked), colDHT)
		for _, h := range res.DHT.Hits {
			details := networkDetails(h.Size, h.Seeders, len(h.Sources), fmt.Sprintf("score %.2f", h.Score))
			if h.BloomHit {
				details = append([]string{"known good"}, details...)
			}
			st.addHitCard(&hitCard{layer: colDHT, name: h.Name, infohash: h.InfoHash, details: details})
		}
	}

	st.say("")
	st.resultBox.Refresh()
	st.scroll.ScrollToTop()
}

// say shows one line of feedback under the query, and gives the space back when
// there is nothing to report.
func (st *searchTab) say(msg string) {
	st.statusLbl.SetText(msg)
	if msg == "" {
		st.statusLbl.Hide()
	} else {
		st.statusLbl.Show()
	}
}

// torrentSet is the infohashes already in the engine, so their cards do not
// offer a download that would do nothing.
func (st *searchTab) torrentSet() map[string]bool {
	if st.d == nil || st.d.Eng == nil || st.d.Eng.IsClosed() {
		return nil
	}
	set := map[string]bool{}
	for _, s := range st.d.Eng.TorrentSnapshots() {
		set[s.InfoHash] = true
	}
	return set
}

func networkDetails(size int64, seeders, sources int, score string) []string {
	var out []string
	if size > 0 {
		out = append(out, humanBytes(size))
	}
	return append(out, plural(seeders, "seeder"), plural(sources, "source"), score)
}

// addSection starts a layer's results: its colour, its name, and how it went.
func (st *searchTab) addSection(title, note string, c color.Color) {
	n := mutedLabel(note)
	n.Truncation = fyne.TextTruncateEllipsis
	st.resultBox.Add(container.NewBorder(nil, nil,
		container.NewHBox(dot(c), subheading(title)), nil, n))
}

// hitCard is one search result.
type hitCard struct {
	widget.BaseWidget
	layer          color.NRGBA
	name, infohash string
	details        []string
	excerpt        string
	root           fyne.CanvasObject
}

func (c *hitCard) CreateRenderer() fyne.WidgetRenderer { return widget.NewSimpleRenderer(c.root) }

// addHitCard renders one hit with its actions. Confirm and Flag route through
// the daemon's SHARED spam path (identical to the web UI / CLI).
func (st *searchTab) addHitCard(c *hitCard) {
	if c.name == "" {
		c.name = c.infohash
	}
	ih, name := c.infohash, c.name

	title := widget.NewLabelWithStyle(c.name, fyne.TextAlignLeading, fyne.TextStyle{Bold: true})
	title.Truncation = fyne.TextTruncateEllipsis
	text := container.New(layout.NewCustomPaddedVBoxLayout(-8), title,
		captionLabel(strings.Join(append(c.details, short16(ih)), "  ·  ")))
	if c.excerpt != "" {
		text.Add(excerptText(c.excerpt))
	}

	actions := container.NewHBox()
	// Any hit can be missing from this node, local ones too: the index also holds
	// what followed publishers share.
	get := widget.NewButtonWithIcon("Download", theme.DownloadIcon(), nil)
	get.OnTapped = func() { st.download(ih, name, get) }
	if st.have[strings.ToLower(ih)] {
		get.SetText("Added")
		get.Disable()
	}
	actions.Add(get)
	good := widget.NewButtonWithIcon("Good", theme.ConfirmIcon(), func() { st.confirm(ih) })
	spam := widget.NewButtonWithIcon("Spam", theme.WarningIcon(), func() { st.flag(ih) })
	good.Importance, spam.Importance = widget.LowImportance, widget.LowImportance
	actions.Add(good)
	actions.Add(spam)

	edge := canvas.NewRectangle(c.layer)
	edge.CornerRadius = 2
	c.root = surface(container.NewBorder(nil, nil,
		minSize(4, 0, edge), container.NewCenter(actions), text))
	c.ExtendBaseWidget(c)
	st.resultBox.Add(c)
}

// bestExcerpt picks the matched text to show: the file's own text first, then
// any other field in a fixed order.
func bestExcerpt(frags map[string][]string) string {
	if f := frags["text"]; len(f) > 0 {
		return f[0]
	}
	keys := make([]string, 0, len(frags))
	for k := range frags {
		if k != "name" && len(frags[k]) > 0 { // the name is already the title
			keys = append(keys, k)
		}
	}
	if len(keys) == 0 {
		return ""
	}
	sort.Strings(keys)
	return frags[keys[0]][0]
}

// excerptText renders a Bleve HTML fragment, with matches in the accent colour.
// The fragment is escaped text plus <mark> wrappers; it is never parsed as HTML
// or Markdown, so file content cannot inject anything.
func excerptText(frag string) fyne.CanvasObject {
	rt := widget.NewRichText(excerptSegments(frag)...)
	rt.Wrapping = fyne.TextWrapWord
	return rt
}

func excerptSegments(frag string) []widget.RichTextSegment {
	style := widget.RichTextStyle{Inline: true, SizeName: theme.SizeNameCaptionText,
		ColorName: theme.ColorNamePlaceHolder}
	hit := style
	hit.ColorName = theme.ColorNamePrimary
	hit.TextStyle.Bold = true

	var segs []widget.RichTextSegment
	add := func(s string, st widget.RichTextStyle) {
		s = html.UnescapeString(s)
		// Line breaks inside a match excerpt would tear the inline run apart.
		s = strings.NewReplacer("\r", "", "\n", " ", "\t", " ").Replace(s)
		if s != "" {
			segs = append(segs, &widget.TextSegment{Text: s, Style: st})
		}
	}
	for {
		before, rest, ok := strings.Cut(frag, "<mark>")
		add(before, style)
		if !ok {
			return segs
		}
		match, after, _ := strings.Cut(rest, "</mark>")
		add(match, hit)
		frag = after
	}
}

// download adds a network hit to the engine by infohash.
func (st *searchTab) download(ih, name string, b *widget.Button) {
	b.Disable()
	go func() {
		_, err := st.d.Eng.AddMagnet(magnetFor(ih, name))
		fyne.Do(func() {
			if err != nil {
				b.Enable()
				if st.win != nil {
					dialog.ShowError(err, st.win())
				}
				return
			}
			b.SetText("Added")
			st.say(fmt.Sprintf("Added %s to Downloads", name))
		})
	}()
}

func magnetFor(ih, name string) string {
	m := "magnet:?xt=urn:btih:" + ih
	if name != "" && name != ih {
		m += "&dn=" + url.QueryEscape(name)
	}
	return m
}

func (st *searchTab) confirm(ih string) {
	go func() {
		res, err := st.d.Confirm(ih)
		msg := "Marked as good: " + short16(ih)
		if err != nil {
			msg = "Could not mark as good: " + err.Error()
		} else if res.IndexersConfirmed > 0 {
			msg += fmt.Sprintf(" (raised the score of %s)", plural(res.IndexersConfirmed, "indexer"))
		}
		fyne.Do(func() { st.say(msg) })
	}()
}

func (st *searchTab) flag(ih string) {
	go func() {
		res, err := st.d.Flag(ih)
		var msg string
		switch {
		case err != nil:
			msg = "Could not mark as spam: " + err.Error()
		case res.IndexersFlagged > 0:
			msg = fmt.Sprintf("Marked as spam: %s (lowered the score of %s)", short16(ih), plural(res.IndexersFlagged, "indexer"))
		default:
			msg = fmt.Sprintf("Marked as spam: %s (no reputations changed: %s)", short16(ih), res.Attribution)
		}
		fyne.Do(func() { st.say(msg) })
	}()
}
