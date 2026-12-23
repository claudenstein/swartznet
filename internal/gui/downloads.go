package gui

import (
	"context"
	"fmt"
	"image/color"
	"strings"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/layout"
	"fyne.io/fyne/v2/storage"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"

	"github.com/swartznet/swartznet/internal/daemon"
	"github.com/swartznet/swartznet/internal/engine"
)

const downloadsPollInterval = time.Second

// downloadsTab lists torrents (live progress/status/peers) and drives add /
// pause / resume / remove / indexing-toggle — every action through the engine.
type downloadsTab struct {
	ctx      context.Context // ends when the window closes
	content  fyne.CanvasObject
	d        *daemon.Daemon
	list     *widget.List
	snaps    []engine.TorrentSnapshot
	selected int
	// selectedIH is the INFOHASH captured at selection time. Actions resolve the
	// target by this, NOT by dl.selected as an index into dl.snaps: the snapshot
	// list is rebuilt every poll, so a torrent added or removed above the selected
	// row shifts every index and an action would hit the wrong one. The infohash
	// is stable; refresh moves the highlight to follow it.
	selectedIH string
	win        func() fyne.Window   // resolves the window for dialogs (nil-safe)
	onRates    func(down, up int64) // total rates, once per refresh (nil-safe)

	summary                                            *widget.Label
	toolbar, empty                                     *fyne.Container
	pauseBtn, resumeBtn, indexBtn, filesBtn, removeBtn *widget.Button
}

func newDownloadsTab(ctx context.Context, d *daemon.Daemon) *downloadsTab {
	dl := &downloadsTab{ctx: ctx, d: d, selected: -1, summary: mutedLabel("")}
	dl.list = widget.NewList(
		func() int { return len(dl.snaps) },
		func() fyne.CanvasObject { return newTorrentRow() },
		func(i widget.ListItemID, o fyne.CanvasObject) {
			if i >= 0 && i < len(dl.snaps) {
				o.(*torrentRow).set(dl.snaps[i])
			}
		},
	)
	dl.list.HideSeparators = true
	dl.list.OnSelected = func(id widget.ListItemID) { dl.selectRow(id) }
	dl.list.OnUnselected = func(widget.ListItemID) {
		dl.selected = -1
		dl.selectedIH = ""
		dl.updateActions()
	}

	addBtn := widget.NewButtonWithIcon("Add torrent", theme.ContentAddIcon(), dl.showAddDialog)
	addBtn.Importance = widget.HighImportance
	createBtn := widget.NewButtonWithIcon("Create torrent", theme.DocumentCreateIcon(), dl.showCreateDialog)
	dl.pauseBtn = widget.NewButtonWithIcon("Pause", theme.MediaPauseIcon(), func() { dl.act("pause") })
	dl.resumeBtn = widget.NewButtonWithIcon("Resume", theme.MediaPlayIcon(), func() { dl.act("resume") })
	// Index/Unindex parity with the web UI + CLI (`swartznet index <ih> on|off`).
	dl.indexBtn = widget.NewButtonWithIcon("Index", theme.SearchIcon(), dl.toggleIndexing)
	dl.filesBtn = widget.NewButtonWithIcon("Files", theme.ListIcon(), dl.showFilesDialog)
	dl.removeBtn = widget.NewButtonWithIcon("Remove", theme.DeleteIcon(), dl.confirmRemove)
	dl.toolbar = container.NewBorder(nil, nil, rowOf(addBtn, createBtn),
		rowOf(dl.pauseBtn, dl.resumeBtn, dl.filesBtn, dl.indexBtn, dl.removeBtn))

	dl.empty = emptyState(theme.DownloadIcon(), "Nothing here yet",
		"Add a magnet link or a .torrent file, or share something of your own.", nil)
	dl.content = page("Downloads", dl.summary, dl.toolbar, container.NewStack(dl.list, dl.empty))
	dl.refresh()
	dl.updateActions()
	go dl.pollLoop(ctx)
	return dl
}

// torrentRow is one download: a status-coloured edge, the name, the piece bar,
// and a line of details that truncates instead of overlapping.
type torrentRow struct {
	widget.BaseWidget
	edge                  *canvas.Rectangle
	name, state, info, xf *widget.Label
	bar                   *pieceBar
	root                  fyne.CanvasObject
}

func newTorrentRow() *torrentRow {
	r := &torrentRow{edge: canvas.NewRectangle(colMuted), bar: newPieceBar()}
	r.edge.CornerRadius = 2
	r.name = widget.NewLabelWithStyle("", fyne.TextAlignLeading, fyne.TextStyle{Bold: true})
	r.name.Truncation = fyne.TextTruncateEllipsis
	r.state = widget.NewLabelWithStyle("", fyne.TextAlignTrailing, fyne.TextStyle{})
	r.info = captionLabel("")
	r.xf = mutedLabel("")
	r.xf.Alignment = fyne.TextAlignTrailing
	r.xf.SizeName = theme.SizeNameCaptionText
	tight := layout.NewCustomPaddedVBoxLayout(-8)
	r.root = container.NewBorder(nil, nil, inset(4, 10, minSize(4, 0, r.edge)), nil,
		container.New(tight,
			container.NewBorder(nil, nil, nil, minSize(190, 0, r.state), r.name),
			inset(8, 4, r.bar),
			container.NewBorder(nil, nil, nil, minSize(290, 0, r.xf), r.info),
		))
	r.ExtendBaseWidget(r)
	return r
}

func (r *torrentRow) CreateRenderer() fyne.WidgetRenderer { return widget.NewSimpleRenderer(r.root) }

func (r *torrentRow) set(s engine.TorrentSnapshot) {
	name := s.Name
	if name == "" {
		name = short16(s.InfoHash)
	}
	label, col := torrentState(s.Status)
	r.name.SetText(name)
	r.state.SetText(fmt.Sprintf("%s  %s", label, percent(s.Progress)))
	r.info.SetText(torrentInfo(s))
	r.xf.SetText(torrentTransfer(s))
	r.bar.set(s.Progress, col)
	if r.edge.FillColor != color.Color(col) {
		r.edge.FillColor = col
		r.edge.Refresh()
	}
}

// torrentState maps an engine status to its display name and colour.
func torrentState(status string) (string, color.NRGBA) {
	switch status {
	case "downloading":
		return "Downloading", colAmber
	case "seeding":
		return "Seeding", colMint
	case "paused":
		return "Paused", colMuted
	case "queued":
		return "Queued", colMuted
	case "metadata":
		return "Fetching details", colViolet
	default:
		return status, colMuted
	}
}

// percent rounds down, so an unfinished torrent never reads "100%".
func percent(p float64) string {
	if p >= 1 {
		return "100%"
	}
	return fmt.Sprintf("%d%%", max(int(p*100), 0))
}

// torrentInfo is the row's detail line: size, peers, indexing state (the only
// place a user sees whether a torrent is being indexed) and publisher.
func torrentInfo(s engine.TorrentSnapshot) string {
	size := humanBytes(s.Size)
	if s.BytesCompleted < s.Size {
		size = humanBytes(s.BytesCompleted) + " of " + size
	}
	parts := []string{size, plural(s.ActivePeers, "peer")}
	if s.Size == 0 { // a magnet has no size until its details arrive
		parts = parts[1:]
	}
	switch {
	case s.Indexing && s.Files > 0:
		parts = append(parts, fmt.Sprintf("indexed %d/%d files", s.IndexedFiles, s.Files))
	case s.Files > 0:
		parts = append(parts, "not indexed")
	}
	switch {
	case s.TrustedPub:
		parts = append(parts, "trusted publisher")
	case s.SignedBy != "":
		parts = append(parts, "signed by "+short8(s.SignedBy))
	}
	return strings.Join(parts, "  ·  ")
}

// torrentTransfer is the row's live rate and time left, empty when idle.
func torrentTransfer(s engine.TorrentSnapshot) string {
	var parts []string
	if s.DownloadRate > 0 {
		parts = append(parts, "↓ "+humanBytes(s.DownloadRate)+"/s")
	}
	if s.UploadRate > 0 {
		parts = append(parts, "↑ "+humanBytes(s.UploadRate)+"/s")
	}
	if s.Status == "downloading" && s.DownloadRate > 0 && s.BytesMissing > 0 {
		parts = append(parts, humanDuration(s.BytesMissing/s.DownloadRate)+" left")
	}
	return strings.Join(parts, "   ")
}

func (dl *downloadsTab) pollLoop(ctx context.Context) {
	t := time.NewTicker(downloadsPollInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			// A tick that fired just before onClose cancelled ctx can still
			// queue this refresh; re-check ctx INSIDE the UI callback (and the
			// engine-closed guard below) so a late callback never touches the
			// daemon mid-teardown or posts to a drained Fyne queue after Quit.
			fyne.Do(func() {
				if ctx.Err() != nil {
					return
				}
				dl.refresh()
			})
		}
	}
}

func (dl *downloadsTab) refresh() {
	if dl.d == nil || dl.d.Eng == nil || dl.d.Eng.IsClosed() {
		return
	}
	dl.show(dl.d.Eng.TorrentSnapshots())
}

// show renders a snapshot list and keeps the highlight on the torrent the user
// selected, wherever its row moved to.
func (dl *downloadsTab) show(snaps []engine.TorrentSnapshot) {
	dl.snaps = snaps
	var down, up int64
	active := 0
	row := -1
	for i, s := range snaps {
		down += s.DownloadRate
		up += s.UploadRate
		if s.Status == "downloading" {
			active++
		}
		if s.InfoHash == dl.selectedIH {
			row = i
		}
	}
	switch {
	case dl.selectedIH == "":
	case row < 0:
		dl.list.UnselectAll()
		dl.selected, dl.selectedIH = -1, ""
	case row != dl.selected:
		dl.list.Select(row)
	}
	dl.list.Refresh()
	if len(snaps) == 0 {
		dl.empty.Show()
	} else {
		dl.empty.Hide()
	}
	dl.summary.SetText(fmt.Sprintf("%s, %d downloading", plural(len(snaps), "torrent"), active))
	dl.updateActions()
	if dl.onRates != nil {
		dl.onRates(down, up)
	}
}

// updateActions enables only the actions that apply to the selected torrent.
func (dl *downloadsTab) updateActions() {
	if dl.pauseBtn == nil {
		return // still under construction
	}
	var sel *engine.TorrentSnapshot
	for i := range dl.snaps {
		if dl.selectedIH != "" && dl.snaps[i].InfoHash == dl.selectedIH {
			sel = &dl.snaps[i]
		}
	}
	setEnabled(dl.pauseBtn, sel != nil && !sel.Paused)
	setEnabled(dl.resumeBtn, sel != nil && sel.Paused)
	setEnabled(dl.indexBtn, sel != nil)
	setEnabled(dl.filesBtn, sel != nil)
	setEnabled(dl.removeBtn, sel != nil)
	label := "Index"
	if sel != nil && sel.Indexing {
		label = "Stop indexing"
	}
	if dl.indexBtn.Text != label {
		dl.indexBtn.SetText(label)
		dl.toolbar.Refresh() // the button changed width
	}
}

func setEnabled(b *widget.Button, on bool) {
	if on == !b.Disabled() {
		return
	}
	if on {
		b.Enable()
	} else {
		b.Disable()
	}
}

// selectRow records the selection as the infohash of the row the user clicked,
// captured against the CURRENT snapshot list. Later actions resolve by this
// infohash, so a subsequent poll that reorders the list cannot redirect the
// action to a different torrent.
func (dl *downloadsTab) selectRow(id widget.ListItemID) {
	dl.selected = id
	if id >= 0 && id < len(dl.snaps) {
		dl.selectedIH = dl.snaps[id].InfoHash
	}
	dl.updateActions()
}

// selectedInfoHash returns the infohash captured when the user selected a row,
// or "". It deliberately does NOT re-resolve dl.selected against dl.snaps — that
// index is unstable across the per-poll rebuild of the list.
func (dl *downloadsTab) selectedInfoHash() string {
	return dl.selectedIH
}

func (dl *downloadsTab) act(action string) {
	ih := dl.selectedInfoHash()
	if ih == "" {
		return
	}
	var err error
	switch action {
	case "pause":
		err = dl.d.Eng.PauseTorrent(ih)
	case "resume":
		err = dl.d.Eng.ResumeTorrent(ih)
	}
	if err != nil {
		dl.showErr(err)
		return
	}
	dl.refresh()
}

// toggleIndexing flips per-torrent indexing for the selected torrent (the GUI
// counterpart of the web UI's Index/Unindex and `swartznet index <ih> on|off`).
// It routes through the engine's shared SetTorrentIndexing path, so the change
// persists and the row's [idx n/m] marker updates on the next poll.
func (dl *downloadsTab) toggleIndexing() {
	ih := dl.selectedInfoHash()
	if ih == "" {
		return
	}
	// Resolve the CURRENT indexing state from the live snapshot (the selection is
	// by infohash, so this is race-free against the per-poll list rebuild).
	enabled := false
	for _, s := range dl.snaps {
		if s.InfoHash == ih {
			enabled = !s.Indexing
			break
		}
	}
	if err := dl.d.Eng.SetTorrentIndexing(ih, enabled); err != nil {
		dl.showErr(err)
		return
	}
	dl.refresh()
}

// confirmRemove asks before removing, and says what happens to the files.
func (dl *downloadsTab) confirmRemove() {
	ih := dl.selectedInfoHash()
	w := dl.window()
	if ih == "" || w == nil {
		return
	}
	name := short16(ih)
	for _, s := range dl.snaps {
		if s.InfoHash == ih && s.Name != "" {
			name = s.Name
		}
	}
	msg := widget.NewLabel(fmt.Sprintf("Remove %q from the list?\nThe downloaded files stay on disk.", name))
	msg.Wrapping = fyne.TextWrapWord
	c := dialog.NewCustomConfirm("Remove torrent", "Remove", "Cancel", msg, func(ok bool) {
		if ok {
			dl.remove(ih)
		}
	}, w)
	c.SetConfirmImportance(widget.DangerImportance)
	c.Resize(fyne.NewSize(460, 180))
	c.Show()
}

func (dl *downloadsTab) remove(ih string) {
	if err := dl.d.Eng.RemoveTorrent(ih); err != nil {
		dl.showErr(err)
		return
	}
	dl.refresh() // drops the selection if it was this torrent
}

// showAddDialog prompts for a magnet URI or a .torrent path and adds it.
func (dl *downloadsTab) showAddDialog() {
	win := dl.window()
	if win == nil {
		return
	}
	entry := widget.NewEntry()
	entry.SetPlaceHolder("magnet:?xt=urn:btih:…  or  /path/to/file.torrent")
	pick := widget.NewButtonWithIcon("Choose file…", theme.FolderOpenIcon(), func() {
		open := dialog.NewFileOpen(func(rc fyne.URIReadCloser, err error) {
			if err != nil || rc == nil {
				return
			}
			defer rc.Close()
			entry.SetText(rc.URI().Path())
		}, win)
		open.SetFilter(storage.NewExtensionFileFilter([]string{".torrent"}))
		open.Show()
	})
	form := dialog.NewCustomConfirm("Add torrent", "Add", "Cancel",
		container.NewVBox(mutedLabel("Paste a magnet link or choose a .torrent file."),
			container.NewBorder(nil, nil, nil, pick, entry)),
		func(ok bool) {
			if target := strings.TrimSpace(entry.Text); ok && target != "" {
				dl.add(target)
			}
		}, win)
	form.Resize(fyne.NewSize(620, 190))
	form.Show()
	win.Canvas().Focus(entry)
}

// add hands a magnet URI or .torrent path to the engine off the UI thread.
func (dl *downloadsTab) add(target string) {
	go func() {
		var err error
		if strings.HasPrefix(strings.ToLower(target), "magnet:") {
			_, err = dl.d.Eng.AddMagnet(target)
		} else {
			_, err = dl.d.Eng.AddTorrentFile(target)
		}
		fyne.Do(func() {
			if err != nil {
				dl.showErr(err)
				return
			}
			dl.refresh()
		})
	}()
}

func (dl *downloadsTab) window() fyne.Window {
	if dl.win != nil {
		return dl.win()
	}
	return nil
}

func (dl *downloadsTab) showErr(err error) {
	if w := dl.window(); w != nil {
		dialog.ShowError(err, w)
	}
}
