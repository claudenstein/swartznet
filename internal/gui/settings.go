package gui

import (
	"strconv"
	"strings"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/widget"

	"github.com/swartznet/swartznet/contracts/ltepwire"
	"github.com/swartznet/swartznet/internal/daemon"
)

// licenseLine is the first-party license shown in About. SwartzNet code is
// Apache-2.0 (the legacy §6 defect claimed "MIT"); the MPL-2.0 anacrolix engine
// dependency is noted separately.
const licenseLine = "Apache-2.0 (SwartzNet) · engine anacrolix/torrent: MPL-2.0"

// settingsTab exposes rate limits, the sharing/capabilities prefs, and the
// About/version dialog. No poll loop — settings are read once and on save.
type settingsTab struct {
	content fyne.CanvasObject
	d       *daemon.Daemon
	win     func() fyne.Window
}

func newSettingsTab(d *daemon.Daemon) *settingsTab {
	se := &settingsTab{d: d}

	ulEntry := widget.NewEntry()
	dlEntry := widget.NewEntry()
	maxEntry := widget.NewEntry()
	if e := d.Eng; e != nil {
		ulEntry.SetText(strconv.FormatInt(e.UploadLimitBytesPerSec(), 10))
		dlEntry.SetText(strconv.FormatInt(e.DownloadLimitBytesPerSec(), 10))
		maxEntry.SetText(strconv.Itoa(e.MaxActiveDownloads()))
	}
	saveRates := widget.NewButton("Apply", func() {
		if e := d.Eng; e != nil {
			e.SetUploadLimitBytesPerSec(parseInt64(ulEntry.Text))
			e.SetDownloadLimitBytesPerSec(parseInt64(dlEntry.Text))
			e.SetMaxActiveDownloads(int(parseInt64(maxEntry.Text)))
		}
	})
	rates := widget.NewCard("Rate limits & queue", "0 = unlimited", container.NewVBox(
		labeledRow("Upload B/s", ulEntry),
		labeledRow("Download B/s", dlEntry),
		labeledRow("Max active downloads", maxEntry),
		saveRates,
	))

	// Sharing prefs (the operator half of the sn_search capability mask).
	//
	// ShareLocal is a TRI-STATE (0=off, 1=in-swarm-only, 2=full local index), so
	// it is a select — NOT a checkbox. A checkbox collapses it to a boolean and
	// the old `SetChecked(s.ShareLocal > 0)` + `if checked { =2 }` round-trip
	// SILENTLY upgraded a ShareLocal=1 (in-swarm-only) node to 2 (full local
	// index) the moment the operator saved ANY field in this card — a privacy
	// change they never chose. The select mirrors the web UI's three-way option
	// and preserves the exact value.
	shareOptions := []string{
		"Off — don't answer",
		"In-swarm peers only",
		"Full local index",
	}
	shareLocal := widget.NewSelect(shareOptions, nil)
	fileHits := widget.NewCheck("Share file hits", nil)
	contentHits := widget.NewCheck("Share content hits", nil)
	if e := d.Eng; e != nil {
		s := e.Sharing()
		shareLocal.SetSelectedIndex(shareLocalIndex(int(s.ShareLocal)))
		fileHits.SetChecked(s.FileHits)
		contentHits.SetChecked(s.ContentHits)
	}
	saveShare := widget.NewButton("Apply", func() {
		if e := d.Eng; e != nil {
			s := ltepwire.Sharing{FileHits: fileHits.Checked, ContentHits: contentHits.Checked}
			s.ShareLocal = uint8(shareLocalIndexValue(shareLocal.SelectedIndex()))
			e.SetSharing(s)
		}
	})
	sharing := widget.NewCard("Sharing (sn_search)", "", container.NewVBox(
		labeledRowWidget("Answer local-index queries", shareLocal),
		fileHits, contentHits, saveShare,
	))

	aboutBtn := widget.NewButton("About SwartzNet", func() {
		if w := se.window(); w != nil {
			ShowAbout(w, se.d, "", "")
		}
	})

	se.content = container.NewVScroll(container.NewVBox(rates, sharing, aboutBtn))
	return se
}

// ShowAbout renders the About dialog with the corrected first-party license.
// version/buildDate come from the single build-stamped source (main.go); an
// empty buildDate renders "(dev build)".
func ShowAbout(w fyne.Window, d *daemon.Daemon, version, buildDate string) {
	if buildDate == "" {
		buildDate = "(dev build)"
	}
	pubKey, port, api := "unknown", "unknown", "disabled"
	if d != nil && d.Identity != nil {
		pubKey = d.Identity.PublicKeyHex()
	}
	if d != nil && d.Eng != nil {
		if p := d.Eng.LocalPort(); p > 0 {
			port = strconv.Itoa(p)
		}
	}
	if d != nil && d.API != nil {
		if a := d.API.Addr(); a != "" {
			api = a
		}
	}
	items := []*widget.FormItem{
		widget.NewFormItem("Version", widget.NewLabel(orDash(version))),
		widget.NewFormItem("Built", widget.NewLabel(buildDate)),
		widget.NewFormItem("Identity", identityRow(pubKey)),
		widget.NewFormItem("BitTorrent port", widget.NewLabel(port)),
		widget.NewFormItem("HTTP API", widget.NewLabel(api)),
		widget.NewFormItem("License", widget.NewLabel(licenseLine)),
	}
	dialog.ShowForm("About SwartzNet", "Close", "", items, func(bool) {}, w)
}

// identityRow shows the node's publisher pubkey (wrapped so all 64 hex chars are
// visible) with a Copy button, so the operator can copy their publisher id. When
// no identity is loaded it is a plain label.
func identityRow(pubKey string) fyne.CanvasObject {
	lbl := widget.NewLabel(pubKey)
	lbl.Wrapping = fyne.TextWrapBreak
	if pubKey == "" || pubKey == "unknown" {
		return lbl
	}
	copyBtn := widget.NewButton("Copy", func() {
		if app := fyne.CurrentApp(); app != nil {
			app.Clipboard().SetContent(pubKey)
		}
	})
	copyBtn.Importance = widget.LowImportance
	return container.NewBorder(nil, nil, nil, copyBtn, lbl)
}

func labeledRow(label string, e *widget.Entry) fyne.CanvasObject {
	return container.NewBorder(nil, nil, widget.NewLabel(label), nil, e)
}

// labeledRowWidget is labeledRow for a non-Entry control (e.g. a Select), so a
// labelled select can sit in the same row layout as the Entry-based rows.
func labeledRowWidget(label string, c fyne.CanvasObject) fyne.CanvasObject {
	return container.NewBorder(nil, nil, widget.NewLabel(label), nil, c)
}

// shareLocalIndex maps a ShareLocal value (0/1/2) to the index of its option in
// shareOptions, clamping out-of-range values to "Off" (index 0) so a malformed
// config never leaves the select unselected.
func shareLocalIndex(v int) int {
	if v < 0 || v > 2 {
		return 0
	}
	return v
}

// shareLocalIndexValue is the inverse of shareLocalIndex: the ShareLocal value a
// select index corresponds to. An out-of-range index (should not happen — the
// select only offers 3 options) maps to 0 (Off), the safe default.
func shareLocalIndexValue(idx int) int {
	if idx < 0 || idx > 2 {
		return 0
	}
	return idx
}

func parseInt64(s string) int64 {
	n, err := strconv.ParseInt(strings.TrimSpace(s), 10, 64)
	if err != nil || n < 0 {
		return 0
	}
	return n
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

func (se *settingsTab) window() fyne.Window {
	if se.win != nil {
		return se.win()
	}
	return nil
}
