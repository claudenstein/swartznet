package gui

import (
	"bytes"
	"context"
	"encoding/hex"
	"fmt"
	"sort"
	"strings"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/layout"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"

	"github.com/swartznet/swartznet/internal/companion"
	"github.com/swartznet/swartznet/internal/daemon"
)

const companionPollInterval = 3 * time.Second

// companionTab renders the companion publisher status + follow list, driving
// follow / unfollow / refresh through the daemon's companion workers.
type companionTab struct {
	content fyne.CanvasObject
	d       *daemon.Daemon
	pubLbl  *widget.Label
	pubErr  *widget.Label
	copyBtn *widget.Button
	repub   *widget.Button
	follow  *widget.Button
	follows *fyne.Container
	shown   string // what the follow list currently shows, to skip no-op rebuilds
	win     func() fyne.Window
}

func newCompanionTab(ctx context.Context, d *daemon.Daemon) *companionTab {
	cp := &companionTab{d: d}
	cp.pubLbl = widget.NewLabel("")
	cp.pubLbl.Wrapping = fyne.TextWrapBreak
	cp.pubErr = widget.NewLabel("")
	cp.pubErr.Importance = widget.DangerImportance
	cp.pubErr.Wrapping = fyne.TextWrapWord
	cp.pubErr.Hide()
	cp.copyBtn = widget.NewButtonWithIcon("Copy my key", theme.ContentCopyIcon(), func() {
		if cp.d.CompPub != nil {
			copyText(cp.d.CompPub.Status().PubKeyHex)
		}
	})
	cp.follows = container.NewVBox()

	cp.follow = widget.NewButtonWithIcon("Follow a publisher", theme.ContentAddIcon(), cp.showFollowDialog)
	cp.follow.Importance = widget.HighImportance
	cp.repub = widget.NewButtonWithIcon("Publish now", theme.ViewRefreshIcon(), cp.refreshNow)

	body := stackOf(
		section("Your index", "Anyone who follows your key can search what you share.",
			container.NewVBox(flushLeft(cp.pubLbl), flushLeft(cp.pubErr), container.NewHBox(cp.copyBtn, cp.repub))),
		section("Following", "Their indexes are added to your local search.", flushLeft(cp.follows)),
	)
	intro := mutedLabel("Share your index with others, and search theirs offline")
	cp.content = page("Companion", intro, container.NewHBox(cp.follow), container.NewVScroll(body))
	cp.refresh()
	go cp.pollLoop(ctx)
	return cp
}

func copyText(s string) {
	if app := fyne.CurrentApp(); app != nil {
		app.Clipboard().SetContent(s)
	}
}

func (cp *companionTab) pollLoop(ctx context.Context) {
	t := time.NewTicker(companionPollInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			// Same teardown guard as the other pages: a tick queued just before
			// onClose must not touch workers that are being stopped.
			fyne.Do(func() {
				if ctx.Err() == nil {
					cp.refresh()
				}
			})
		}
	}
}

func (cp *companionTab) refresh() {
	cp.refreshPublisher()
	cp.refreshFollows()
}

func (cp *companionTab) refreshPublisher() {
	on := cp.d != nil && cp.d.CompPub != nil
	setEnabled(cp.copyBtn, on)
	setEnabled(cp.repub, on)
	if !on {
		cp.pubLbl.SetText("Not publishing. This needs the DHT and an identity key.")
		cp.pubErr.Hide()
		return
	}
	s := cp.d.CompPub.Status()
	when := "Not published yet"
	if !s.LastRefresh.IsZero() {
		when = fmt.Sprintf("Published %s, last at %s", times(s.PublishedCount), s.LastRefresh.Local().Format("15:04 on 2 Jan"))
	}
	cp.pubLbl.SetText(s.PubKeyHex + "\n" + when)
	if s.LastError != "" {
		cp.pubErr.SetText("Last attempt failed: " + s.LastError)
		cp.pubErr.Show()
	} else {
		cp.pubErr.Hide()
	}
}

func times(n int) string {
	if n == 1 {
		return "once"
	}
	return fmt.Sprintf("%d times", n)
}

// followRow is one followed publisher, ready to paint.
type followRow struct {
	pub         [32]byte
	title, note string
	failed      bool
}

// followRows turns the worker's map into a stable order (by label, then key):
// ranging the map directly reshuffled the list on every poll.
func followRows(following map[[32]byte]string, lastSync func([32]byte) companion.SyncResult) []followRow {
	rows := make([]followRow, 0, len(following))
	for pub, label := range following {
		key := hex.EncodeToString(pub[:])
		r := followRow{pub: pub, title: label, note: key}
		if label == "" {
			r.title = short16(key)
		}
		if res := lastSync(pub); res.Err != nil {
			r.note += "\nLast sync failed: " + res.Err.Error()
			r.failed = true
		} else {
			r.note += fmt.Sprintf("\n%s and %s imported at last sync",
				plural(res.TorrentsImported, "torrent"), plural(res.ContentImported, "text part"))
		}
		rows = append(rows, r)
	}
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].title != rows[j].title {
			return rows[i].title < rows[j].title
		}
		return bytes.Compare(rows[i].pub[:], rows[j].pub[:]) < 0
	})
	return rows
}

func (cp *companionTab) refreshFollows() {
	if cp.d == nil || cp.d.CompSub == nil {
		setEnabled(cp.follow, false)
		cp.showFollows("off", mutedLabel("Following is off. It needs the DHT and the local index."))
		return
	}
	setEnabled(cp.follow, true)
	rows := followRows(cp.d.CompSub.Following(), cp.d.CompSub.LastSync)
	if len(rows) == 0 {
		cp.showFollows("none", mutedLabel("You are not following anyone. Ask a publisher for their key to start."))
		return
	}
	objs := make([]fyne.CanvasObject, 0, len(rows))
	for _, r := range rows {
		note := captionLabel(r.note)
		if r.failed {
			note.Importance = widget.DangerImportance
		}
		title := widget.NewLabelWithStyle(r.title, fyne.TextAlignLeading, fyne.TextStyle{Bold: true})
		title.Truncation = fyne.TextTruncateEllipsis
		stop := widget.NewButton("Unfollow", func() { cp.unfollow(r.pub) })
		objs = append(objs, container.NewBorder(nil, nil, nil, container.NewCenter(stop),
			container.New(layout.NewCustomPaddedVBoxLayout(-8), title, note)))
	}
	cp.showFollows(fmt.Sprintf("%v", rows), objs...)
}

// showFollows swaps the list only when its content changed, so a poll cannot
// replace a button while it is being pressed.
func (cp *companionTab) showFollows(key string, objs ...fyne.CanvasObject) {
	if cp.shown == key {
		return
	}
	cp.shown = key
	cp.follows.Objects = objs
	cp.follows.Refresh()
}

// unfollow goes through the PERSISTING daemon path, like follow.
func (cp *companionTab) unfollow(pub [32]byte) {
	if err := cp.d.UnfollowPublisher(pub); err != nil {
		cp.showErr(err)
	}
	cp.refresh()
}

func (cp *companionTab) showFollowDialog() {
	if cp.d.CompSub == nil {
		cp.showErr(fmt.Errorf("companion subscriber not started"))
		return
	}
	pkEntry := widget.NewEntry()
	pkEntry.SetPlaceHolder("64-character publisher key")
	labelEntry := widget.NewEntry()
	labelEntry.SetPlaceHolder("optional, only you see it")
	form := dialog.NewForm("Follow a publisher", "Follow", "Cancel", []*widget.FormItem{
		widget.NewFormItem("Key", pkEntry),
		widget.NewFormItem("Name", labelEntry),
	}, func(ok bool) {
		if !ok {
			return
		}
		pkHex := strings.ToLower(strings.TrimSpace(pkEntry.Text))
		raw, err := hex.DecodeString(pkHex)
		if err != nil || len(raw) != 32 {
			cp.showErr(fmt.Errorf("a publisher key is 64 characters, using only 0-9 and a-f"))
			return
		}
		var pub [32]byte
		copy(pub[:], raw)
		// Route through the PERSISTING daemon path (writes the follow file), so a
		// GUI follow survives a restart — CompSub.Follow alone is in-memory only.
		if err := cp.d.FollowPublisher(pub, strings.TrimSpace(labelEntry.Text)); err != nil {
			cp.showErr(err)
			return
		}
		cp.refresh()
	}, cp.window())
	form.Resize(fyne.NewSize(620, 230))
	form.Show()
}

func (cp *companionTab) refreshNow() {
	if cp.d.CompPub == nil {
		cp.showErr(fmt.Errorf("companion publisher not started"))
		return
	}
	go func() {
		err := cp.d.CompPub.RefreshNow()
		fyne.Do(func() {
			if err != nil {
				cp.showErr(err)
			}
			cp.refresh()
		})
	}()
}

func (cp *companionTab) window() fyne.Window {
	if cp.win != nil {
		return cp.win()
	}
	return nil
}

func (cp *companionTab) showErr(err error) {
	if w := cp.window(); w != nil {
		dialog.ShowError(err, w)
	}
}
