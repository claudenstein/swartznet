package gui

import (
	"context"
	"fmt"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/layout"
	"fyne.io/fyne/v2/widget"

	"github.com/swartznet/swartznet/internal/engine"
)

const filesPollInterval = 2 * time.Second

// Display names for the engine's file priorities, in menu order.
var (
	priorityNames  = []string{"Skip", "Normal", "High"}
	priorityValues = []string{"none", "normal", "high"}
)

func priorityName(value string) string {
	for i, v := range priorityValues {
		if v == value {
			return priorityNames[i]
		}
	}
	return "Normal"
}

// filesPanel lists one torrent's files and lets the user choose which to get.
type filesPanel struct {
	content fyne.CanvasObject
	eng     *engine.Engine
	ih      string
	files   []engine.FileSnapshot
	list    *widget.List
	summary *widget.Label
	onErr   func(error)
}

// fileRow is a recycled list row; set rebinds it to a file.
type fileRow struct {
	widget.BaseWidget
	name, size *widget.Label
	bar        *pieceBar
	prio       *widget.Select
	root       fyne.CanvasObject
}

func newFileRow() *fileRow {
	r := &fileRow{name: widget.NewLabel(""), size: captionLabel(""), bar: newPieceBar()}
	r.name.Truncation = fyne.TextTruncateEllipsis
	r.prio = widget.NewSelect(priorityNames, nil)
	r.root = container.NewBorder(nil, nil, nil, container.NewCenter(minSize(120, 0, r.prio)),
		container.New(layout.NewCustomPaddedVBoxLayout(-8), r.name, inset(8, 4, r.bar), r.size))
	r.ExtendBaseWidget(r)
	return r
}

func (r *fileRow) CreateRenderer() fyne.WidgetRenderer { return widget.NewSimpleRenderer(r.root) }

func (r *fileRow) set(f engine.FileSnapshot, onPriority func(value string)) {
	r.name.SetText(f.DisplayPath)
	r.size.SetText(fmt.Sprintf("%s of %s, %s", humanBytes(f.BytesCompleted), humanBytes(f.Length), percent(f.Progress)))
	col := colAmber
	switch {
	case f.Progress >= 1:
		col = colMint
	case f.Priority == "none":
		col = colMuted
	}
	r.bar.set(f.Progress, col)
	// Detach the handler first: rebinding a recycled row must not look like the
	// user changing the new file's priority.
	r.prio.OnChanged = nil
	r.prio.SetSelected(priorityName(f.Priority))
	r.prio.OnChanged = func(string) {
		if i := r.prio.SelectedIndex(); i >= 0 {
			onPriority(priorityValues[i])
		}
	}
}

func newFilesPanel(eng *engine.Engine, ih string, onErr func(error)) *filesPanel {
	p := &filesPanel{eng: eng, ih: ih, onErr: onErr, summary: mutedLabel("")}
	p.list = widget.NewList(
		func() int { return len(p.files) },
		func() fyne.CanvasObject { return newFileRow() },
		func(i widget.ListItemID, o fyne.CanvasObject) {
			if i < 0 || i >= len(p.files) {
				return
			}
			f := p.files[i]
			o.(*fileRow).set(f, func(v string) { p.setPriority(v, f.Index) })
		},
	)
	p.list.HideSeparators = true
	top := container.NewBorder(nil, nil, p.summary, rowOf(
		widget.NewButton("Download all", func() { p.setAll("normal") }),
		widget.NewButton("Skip all", func() { p.setAll("none") }),
	))
	p.content = container.NewBorder(top, nil, nil, nil, p.list)
	files, err := eng.TorrentFiles(ih)
	p.show(files, err)
	return p
}

func (p *filesPanel) show(files []engine.FileSnapshot, err error) {
	if err != nil {
		p.summary.SetText("Files are not available: " + err.Error())
		return
	}
	p.files = files
	skipped := 0
	for _, f := range files {
		if f.Priority == "none" {
			skipped++
		}
	}
	switch {
	case len(files) == 0:
		p.summary.SetText("Waiting for the file list from peers")
	case skipped == 0:
		p.summary.SetText(plural(len(files), "file"))
	default:
		p.summary.SetText(fmt.Sprintf("%s, %d skipped", plural(len(files), "file"), skipped))
	}
	p.list.Refresh()
}

func (p *filesPanel) setAll(value string) {
	idx := make([]int, 0, len(p.files))
	for _, f := range p.files {
		if f.Priority != value {
			idx = append(idx, f.Index)
		}
	}
	p.setPriority(value, idx...)
}

// setPriority applies value to the given files off the UI thread, then shows
// what the engine really holds.
func (p *filesPanel) setPriority(value string, idx ...int) {
	go func() {
		var err error
		for _, i := range idx {
			if err = p.eng.SetFilePriority(p.ih, i, value); err != nil {
				break
			}
		}
		files, ferr := p.eng.TorrentFiles(p.ih)
		fyne.Do(func() {
			if err != nil && p.onErr != nil {
				p.onErr(err)
			}
			p.show(files, ferr)
		})
	}()
}

// poll refreshes the panel until ctx ends. Listing a torrent with very many
// files is slow, so it runs off the UI thread.
func (p *filesPanel) poll(ctx context.Context) {
	t := time.NewTicker(filesPollInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if p.eng.IsClosed() {
				return
			}
			files, err := p.eng.TorrentFiles(p.ih)
			fyne.Do(func() {
				if ctx.Err() == nil {
					p.show(files, err)
				}
			})
		}
	}
}

func (dl *downloadsTab) showFilesDialog() {
	ih, w := dl.selectedInfoHash(), dl.window()
	if ih == "" || w == nil {
		return
	}
	p := newFilesPanel(dl.d.Eng, ih, dl.showErr)
	ctx, cancel := context.WithCancel(dl.ctx)
	d := dialog.NewCustom("Files", "Close", p.content, w)
	d.SetOnClosed(cancel)
	d.Resize(fyne.NewSize(760, 520))
	d.Show()
	go p.poll(ctx)
}
