package gui

import (
	"image/color"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/layout"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
)

// This file holds the small set of visual parts every page is built from, so
// spacing, colour and type stay consistent across pages.

// minSizeLayout stacks its children and enforces a minimum size.
type minSizeLayout struct{ min fyne.Size }

func (l minSizeLayout) MinSize(objs []fyne.CanvasObject) fyne.Size {
	m := l.min
	for _, o := range objs {
		m = m.Max(o.MinSize())
	}
	return m
}

func (l minSizeLayout) Layout(objs []fyne.CanvasObject, s fyne.Size) {
	for _, o := range objs {
		o.Move(fyne.NewPos(0, 0))
		o.Resize(s)
	}
}

func minSize(w, h float32, objs ...fyne.CanvasObject) *fyne.Container {
	return container.New(minSizeLayout{fyne.NewSize(w, h)}, objs...)
}

// inset pads o by the given horizontal and vertical amounts.
func inset(h, v float32, o fyne.CanvasObject) *fyne.Container {
	return container.New(layout.NewCustomPaddedLayout(v, v, h, h), o)
}

// flushLeft cancels a label's inner padding, so text lines up with the buttons
// and panels above and below it.
func flushLeft(o fyne.CanvasObject) *fyne.Container {
	return container.New(layout.NewCustomPaddedLayout(0, 0, -8, 0), o)
}

// stackOf is a vertical run of panels.
func stackOf(objs ...fyne.CanvasObject) *fyne.Container {
	return container.New(layout.NewCustomPaddedVBoxLayout(10), objs...)
}

func rowOf(objs ...fyne.CanvasObject) *fyne.Container {
	return container.New(layout.NewCustomPaddedHBoxLayout(8), objs...)
}

// surface draws o on a rounded panel.
func surface(o fyne.CanvasObject) *fyne.Container {
	bg := canvas.NewRectangle(colSurface)
	bg.CornerRadius = 10
	return container.NewStack(bg, inset(16, 8, o))
}

// section is a titled panel with an optional explanatory line.
func section(title, note string, body fyne.CanvasObject) *fyne.Container {
	head := container.New(layout.NewCustomPaddedVBoxLayout(-10), subheading(title))
	if note != "" {
		n := mutedLabel(note)
		n.Wrapping = fyne.TextWrapWord
		head.Add(n)
	}
	return surface(container.NewVBox(flushLeft(head), body))
}

// page is the common page frame: heading, one-line summary, actions, content.
func page(title string, summary *widget.Label, actions, body fyne.CanvasObject) fyne.CanvasObject {
	h := widget.NewLabelWithStyle(title, fyne.TextAlignLeading, fyne.TextStyle{Bold: true})
	h.SizeName = theme.SizeNameHeadingText
	head := container.New(layout.NewCustomPaddedVBoxLayout(-8), h)
	if summary != nil {
		head.Add(summary)
	}
	top := container.NewVBox(flushLeft(head))
	if actions != nil {
		top.Add(actions)
	}
	return inset(20, 12, container.NewBorder(inset(0, 4, top), nil, nil, nil, body))
}

func subheading(text string) *widget.Label {
	l := widget.NewLabelWithStyle(text, fyne.TextAlignLeading, fyne.TextStyle{Bold: true})
	l.SizeName = theme.SizeNameSubHeadingText
	return l
}

func mutedLabel(text string) *widget.Label {
	l := widget.NewLabel(text)
	l.Importance = widget.LowImportance
	return l
}

// captionLabel is a muted, small, single-line label that truncates rather than
// forcing the window wider.
func captionLabel(text string) *widget.Label {
	l := mutedLabel(text)
	l.SizeName = theme.SizeNameCaptionText
	l.Truncation = fyne.TextTruncateEllipsis
	return l
}

func dot(c color.Color) fyne.CanvasObject {
	return container.NewCenter(minSize(9, 9, canvas.NewCircle(c)))
}

// emptyState tells the user what a blank page is for and how to start.
func emptyState(icon fyne.Resource, title, hint string, action fyne.CanvasObject) *fyne.Container {
	img := canvas.NewImageFromResource(theme.NewColoredResource(icon, theme.ColorNamePrimary))
	img.FillMode = canvas.ImageFillContain
	img.SetMinSize(fyne.NewSize(44, 44))
	t := subheading(title)
	t.Alignment = fyne.TextAlignCenter
	h := mutedLabel(hint)
	h.Alignment = fyne.TextAlignCenter
	box := container.NewVBox(img, t, h)
	if action != nil {
		box.Add(container.NewCenter(action))
	}
	return container.NewCenter(box)
}

// statTile is one headline number with its caption.
type statTile struct {
	widget.BaseWidget
	value  *canvas.Text
	detail *widget.Label
	root   fyne.CanvasObject
}

func newStatTile(caption string, accent color.Color) *statTile {
	t := &statTile{value: canvas.NewText("–", accent), detail: captionLabel("")}
	t.value.TextSize = 25
	t.value.TextStyle.Bold = true
	t.root = surface(container.New(layout.NewCustomPaddedVBoxLayout(-4),
		flushLeft(captionLabel(caption)), t.value, flushLeft(t.detail)))
	t.ExtendBaseWidget(t)
	return t
}

func (t *statTile) CreateRenderer() fyne.WidgetRenderer { return widget.NewSimpleRenderer(t.root) }

func (t *statTile) set(value, detail string) {
	if t.value.Text != value {
		t.value.Text = value
		t.value.Refresh()
	}
	if t.detail.Text != detail {
		t.detail.SetText(detail)
	}
}

// pieceBar draws progress as a run of pieces, the way a torrent is actually
// assembled. It shows overall progress only, not which pieces are held.
type pieceBar struct {
	widget.BaseWidget
	progress float64
	fill     color.Color
}

const (
	pieceBarCells  = 48
	pieceBarHeight = 7
)

func newPieceBar() *pieceBar {
	b := &pieceBar{fill: colAmber}
	b.ExtendBaseWidget(b)
	return b
}

func (b *pieceBar) set(progress float64, fill color.Color) {
	if b.progress == progress && b.fill == fill {
		return
	}
	b.progress, b.fill = progress, fill
	b.Refresh()
}

// filledCells returns how many of n cells to light. Any progress lights at
// least one cell, and the last one is lit only when the download is complete.
func filledCells(progress float64, n int) int {
	switch {
	case !(progress > 0): // also catches NaN
		return 0
	case progress >= 1:
		return n
	}
	return min(max(int(progress*float64(n)), 1), n-1)
}

func (b *pieceBar) CreateRenderer() fyne.WidgetRenderer {
	r := &pieceBarRenderer{b: b}
	for range pieceBarCells {
		c := canvas.NewRectangle(colRaised)
		c.CornerRadius = 2
		r.cells = append(r.cells, c)
		r.objs = append(r.objs, c)
	}
	r.paint()
	return r
}

type pieceBarRenderer struct {
	b     *pieceBar
	cells []*canvas.Rectangle
	objs  []fyne.CanvasObject
}

func (r *pieceBarRenderer) paint() {
	n := filledCells(r.b.progress, len(r.cells))
	for i, c := range r.cells {
		want := color.Color(colRaised)
		if i < n {
			want = r.b.fill
		}
		if c.FillColor != want {
			c.FillColor = want
			c.Refresh()
		}
	}
}

func (r *pieceBarRenderer) Layout(s fyne.Size) {
	const gap = 2
	pitch := (s.Width + gap) / float32(len(r.cells))
	for i, c := range r.cells {
		c.Move(fyne.NewPos(float32(i)*pitch, (s.Height-pieceBarHeight)/2))
		c.Resize(fyne.NewSize(max(pitch-gap, 1), pieceBarHeight))
	}
}

func (r *pieceBarRenderer) MinSize() fyne.Size           { return fyne.NewSize(140, pieceBarHeight+4) }
func (r *pieceBarRenderer) Refresh()                     { r.paint() }
func (r *pieceBarRenderer) Objects() []fyne.CanvasObject { return r.objs }
func (r *pieceBarRenderer) Destroy()                     {}

// throughput is a mirrored history graph: download grows up from the centre
// line and upload grows down from it, on one shared scale.
type throughput struct {
	widget.BaseWidget
	down, up []int64
	scale    *widget.Label // says how fast a full-height bar is
}

const throughputSamples = 90

func newThroughput() *throughput {
	t := &throughput{scale: captionText("")}
	t.ExtendBaseWidget(t)
	return t
}

func (t *throughput) push(down, up int64) {
	t.down = appendCapped(t.down, down, throughputSamples)
	t.up = appendCapped(t.up, up, throughputSamples)
	t.scale.SetText("Peak " + humanBytes(t.peak()) + "/s")
	t.Refresh()
}

func appendCapped(s []int64, v int64, n int) []int64 {
	s = append(s, max(v, 0))
	if len(s) > n {
		s = append(s[:0], s[len(s)-n:]...)
	}
	return s
}

// peak is the largest rate in the visible window, never below 1 KiB/s so an
// idle node does not magnify protocol chatter into a full-height graph.
func (t *throughput) peak() int64 {
	p := int64(1024)
	for i := range t.down {
		p = max(p, t.down[i], t.up[i])
	}
	return p
}

func (t *throughput) CreateRenderer() fyne.WidgetRenderer {
	r := &throughputRenderer{t: t, axis: canvas.NewRectangle(colLine)}
	r.objs = append(r.objs, r.axis)
	for range throughputSamples {
		d, u := canvas.NewRectangle(colAmber), canvas.NewRectangle(colMint)
		r.down, r.up = append(r.down, d), append(r.up, u)
		r.objs = append(r.objs, d, u)
	}
	return r
}

type throughputRenderer struct {
	t        *throughput
	axis     *canvas.Rectangle
	down, up []*canvas.Rectangle
	objs     []fyne.CanvasObject
}

func (r *throughputRenderer) Layout(s fyne.Size) {
	mid := s.Height / 2
	r.axis.Move(fyne.NewPos(0, mid-0.5))
	r.axis.Resize(fyne.NewSize(s.Width, 1))
	pitch := s.Width / throughputSamples
	peak := float32(r.t.peak())
	first := throughputSamples - len(r.t.down) // newest sample sits at the right edge
	for i := range r.down {
		var d, u float32
		if j := i - first; j >= 0 {
			d = float32(r.t.down[j]) / peak * (mid - 2)
			u = float32(r.t.up[j]) / peak * (mid - 2)
		}
		x, w := float32(i)*pitch, max(pitch-1.5, 1)
		r.down[i].Move(fyne.NewPos(x, mid-1-d))
		r.down[i].Resize(fyne.NewSize(w, d))
		r.up[i].Move(fyne.NewPos(x, mid+1))
		r.up[i].Resize(fyne.NewSize(w, u))
	}
}

func (r *throughputRenderer) MinSize() fyne.Size { return fyne.NewSize(200, 96) }
func (r *throughputRenderer) Refresh() {
	r.Layout(r.t.Size())
	canvas.Refresh(r.t)
}
func (r *throughputRenderer) Objects() []fyne.CanvasObject { return r.objs }
func (r *throughputRenderer) Destroy()                     {}
