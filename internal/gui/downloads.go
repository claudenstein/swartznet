package gui

import (
	"context"
	"fmt"
	"strings"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"

	"github.com/swartznet/swartznet/internal/daemon"
	"github.com/swartznet/swartznet/internal/engine"
)

const downloadsPollInterval = time.Second

// downloadsTab lists torrents (live progress/status/peers) and drives add /
// pause / resume / remove / indexing-toggle — every action through the engine.
type downloadsTab struct {
	content  fyne.CanvasObject
	d        *daemon.Daemon
	list     *widget.List
	snaps    []engine.TorrentSnapshot
	selected int
	// selectedIH is the INFOHASH captured at selection time. Actions resolve the
	// target by this, NOT by dl.selected as an index into dl.snaps: the snapshot
	// list is rebuilt every poll and (before the deterministic sort) could reorder,
	// so an index would silently point at a different torrent — pause/resume/remove
	// would then hit the wrong one. The infohash is stable.
	selectedIH string
	win        func() fyne.Window // resolves the window for dialogs (nil-safe)
}

func newDownloadsTab(ctx context.Context, d *daemon.Daemon) *downloadsTab {
	dl := &downloadsTab{d: d, selected: -1}
	dl.list = widget.NewList(
		func() int { return len(dl.snaps) },
		func() fyne.CanvasObject {
			return container.NewBorder(nil, nil,
				widget.NewLabel("name"), widget.NewLabel("status"),
				widget.NewProgressBar())
		},
		func(i widget.ListItemID, o fyne.CanvasObject) {
			if i < 0 || i >= len(dl.snaps) {
				return
			}
			s := dl.snaps[i]
			row := o.(*fyne.Container)
			name := row.Objects[1].(*widget.Label)
			status := row.Objects[2].(*widget.Label)
			bar := row.Objects[0].(*widget.ProgressBar)
			nm := s.Name
			if nm == "" {
				nm = short16(s.InfoHash)
			}
			name.SetText(nm)
			// Surface the indexing state + rates + trust the way the web UI does:
			// the row is the only place a user sees whether a torrent is being
			// indexed (and how far), so the Index/Unindex toggle has visible
			// effect. Rates and a trusted-publisher mark round out the row.
			line := fmt.Sprintf("%s  %s/%s  peers=%d",
				s.Status, humanBytes(s.BytesCompleted), humanBytes(s.Size), s.ActivePeers)
			if s.DownloadRate > 0 || s.UploadRate > 0 {
				line += fmt.Sprintf("  ↓%s/s ↑%s/s", humanBytes(s.DownloadRate), humanBytes(s.UploadRate))
			}
			if s.Indexing {
				line += fmt.Sprintf("  [idx %d/%d]", s.IndexedFiles, s.Files)
			} else if s.Files > 0 {
				line += "  [unindexed]"
			}
			if s.TrustedPub {
				line += "  ✓trusted"
			}
			status.SetText(line)
			bar.SetValue(s.Progress)
		},
	)
	dl.list.OnSelected = func(id widget.ListItemID) { dl.selectRow(id) }
	dl.list.OnUnselected = func(widget.ListItemID) {
		dl.selected = -1
		dl.selectedIH = ""
	}

	addBtn := widget.NewButtonWithIcon("Add magnet / .torrent", theme.ContentAddIcon(), dl.showAddDialog)
	createBtn := widget.NewButtonWithIcon("Create torrent", theme.DocumentCreateIcon(), dl.showCreateDialog)
	pauseBtn := widget.NewButtonWithIcon("Pause", theme.MediaPauseIcon(), func() { dl.act("pause") })
	resumeBtn := widget.NewButtonWithIcon("Resume", theme.MediaPlayIcon(), func() { dl.act("resume") })
	// Index/Unindex parity with the web UI + CLI (`swartznet index <ih> on|off`):
	// the GUI was the one surface missing the per-torrent indexing toggle.
	indexBtn := widget.NewButtonWithIcon("Index", theme.SearchIcon(), dl.toggleIndexing)
	removeBtn := widget.NewButtonWithIcon("Remove", theme.DeleteIcon(), dl.removeSelected)
	toolbar := container.NewHBox(addBtn, createBtn, pauseBtn, resumeBtn, indexBtn, removeBtn)

	dl.content = container.NewBorder(toolbar, nil, nil, nil, dl.list)
	dl.refresh()
	go dl.pollLoop(ctx)
	return dl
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
	if dl.d.Eng == nil || dl.d.Eng.IsClosed() {
		return
	}
	dl.snaps = dl.d.Eng.TorrentSnapshots()
	dl.list.Refresh()
}

// selectRow records the selection as the infohash of the row the user clicked,
// captured against the CURRENT snapshot list. Later actions resolve by this
// infohash, so a subsequent poll that reorders the list cannot redirect the
// action to a different torrent.
func (dl *downloadsTab) selectRow(id widget.ListItemID) {
	dl.selected = id
	if id >= 0 && int(id) < len(dl.snaps) {
		dl.selectedIH = dl.snaps[id].InfoHash
	}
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

func (dl *downloadsTab) removeSelected() {
	ih := dl.selectedInfoHash()
	if ih == "" {
		return
	}
	if err := dl.d.Eng.RemoveTorrent(ih); err != nil {
		dl.showErr(err)
		return
	}
	dl.selected = -1
	dl.selectedIH = ""
	dl.list.UnselectAll()
	dl.refresh()
}

// showAddDialog prompts for a magnet URI or a .torrent path and adds it.
func (dl *downloadsTab) showAddDialog() {
	entry := widget.NewEntry()
	entry.SetPlaceHolder("magnet:?xt=urn:btih:...  or  /path/to/file.torrent")
	form := dialog.NewForm("Add torrent", "Add", "Cancel",
		[]*widget.FormItem{widget.NewFormItem("Target", entry)},
		func(ok bool) {
			if !ok {
				return
			}
			target := strings.TrimSpace(entry.Text)
			if target == "" {
				return
			}
			go func() {
				var err error
				if strings.HasPrefix(target, "magnet:") {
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
		}, dl.window())
	form.Resize(fyne.NewSize(560, 160))
	form.Show()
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
