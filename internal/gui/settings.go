package gui

import (
	"errors"
	"math"
	"strconv"
	"strings"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/layout"
	"fyne.io/fyne/v2/theme"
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
	content            fyne.CanvasObject
	d                  *daemon.Daemon
	win                func() fyne.Window
	version, buildDate string

	ulEntry, dlEntry, maxEntry *widget.Entry
	ratesNote, shareNote       *widget.Label
}

func newSettingsTab(d *daemon.Daemon) *settingsTab {
	se := &settingsTab{d: d, ratesNote: widget.NewLabel(""), shareNote: widget.NewLabel("")}
	se.ratesNote.Wrapping = fyne.TextWrapWord

	se.ulEntry, se.dlEntry, se.maxEntry = widget.NewEntry(), widget.NewEntry(), widget.NewEntry()
	for _, e := range []*widget.Entry{se.ulEntry, se.dlEntry, se.maxEntry} {
		e.SetPlaceHolder("No limit")
	}
	se.loadLimits()
	rates := section("Speed and queue", "Leave a field empty for no limit.", container.NewVBox(
		container.New(layout.NewFormLayout(),
			flushLeft(widget.NewLabel("Upload limit, KiB/s")), se.ulEntry,
			flushLeft(widget.NewLabel("Download limit, KiB/s")), se.dlEntry,
			flushLeft(widget.NewLabel("Downloads at once")), se.maxEntry),
		container.NewBorder(nil, nil, widget.NewButton("Apply", se.applyLimits), nil, se.ratesNote),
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
		"Nothing",
		"Only torrents in common (not answered yet)", // swarmsearch fails closed on 1
		"Everything in my index",
	}
	shareLocal := widget.NewSelect(shareOptions, nil)
	fileHits := widget.NewCheck("Include matching file names", nil)
	contentHits := widget.NewCheck("Include matches inside files", nil)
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
			note(se.shareNote, "Applied.", widget.SuccessImportance)
		}
	})
	sharing := section("What other peers can search", "Decide how your node answers search requests from peers.", container.NewVBox(
		labeledRowWidget("Answer with", shareLocal),
		fileHits, contentHits,
		container.NewBorder(nil, nil, saveShare, nil, se.shareNote),
	))

	aboutBtn := widget.NewButtonWithIcon("About SwartzNet", theme.InfoIcon(), func() {
		if w := se.window(); w != nil {
			ShowAbout(w, se.d, se.version, se.buildDate)
		}
	})

	se.content = page("Settings", mutedLabel("Changes last until you quit SwartzNet"), nil,
		container.NewVScroll(stackOf(rates, sharing, container.NewHBox(aboutBtn))))
	return se
}

func note(l *widget.Label, text string, imp widget.Importance) {
	l.Importance = imp
	l.SetText(text)
}

// loadLimits fills the fields from the limits the engine is really using.
func (se *settingsTab) loadLimits() {
	if se.d == nil || se.d.Eng == nil {
		return
	}
	e := se.d.Eng
	se.ulEntry.SetText(formatKiB(e.UploadLimitBytesPerSec()))
	se.dlEntry.SetText(formatKiB(e.DownloadLimitBytesPerSec()))
	se.maxEntry.SetText("")
	if n := e.MaxActiveDownloads(); n > 0 {
		se.maxEntry.SetText(strconv.Itoa(n))
	}
}

// applyLimits validates all three fields before changing anything: a typo used
// to be read as 0, which silently removed the limit.
func (se *settingsTab) applyLimits() {
	if se.d == nil || se.d.Eng == nil {
		return
	}
	ul, err1 := parseKiB(se.ulEntry.Text)
	dl, err2 := parseKiB(se.dlEntry.Text)
	n, err3 := parseCount(se.maxEntry.Text)
	for _, f := range []struct {
		name string
		err  error
	}{{"Upload limit", err1}, {"Download limit", err2}, {"Downloads at once", err3}} {
		if f.err != nil {
			note(se.ratesNote, f.name+" "+f.err.Error()+". Nothing was changed.", widget.DangerImportance)
			return
		}
	}
	e := se.d.Eng
	e.SetUploadLimitBytesPerSec(ul)
	e.SetDownloadLimitBytesPerSec(dl)
	e.SetMaxActiveDownloads(n)
	se.loadLimits()
	note(se.ratesNote, "Applied.", widget.SuccessImportance)
}

// formatKiB renders a byte rate in KiB, or "" for no limit. It is exact, so an
// Apply that touches nothing keeps a limit set in bytes from the CLI or web UI.
func formatKiB(bps int64) string {
	if bps <= 0 {
		return ""
	}
	return strconv.FormatFloat(float64(bps)/1024, 'f', -1, 64)
}

// parseKiB is the inverse of formatKiB. Empty and 0 mean no limit.
func parseKiB(s string) (int64, error) {
	if s = strings.TrimSpace(s); s == "" {
		return 0, nil
	}
	v, err := strconv.ParseFloat(s, 64)
	if err != nil || !(v >= 0) || v > 1<<40 {
		return 0, errors.New("must be a number, like 500")
	}
	// Round up, so a tiny non-zero limit never becomes 0, which means no limit.
	return int64(math.Ceil(v * 1024)), nil
}

func parseCount(s string) (int, error) {
	if s = strings.TrimSpace(s); s == "" {
		return 0, nil
	}
	n, err := strconv.Atoi(s)
	if err != nil || n < 0 {
		return 0, errors.New("must be a whole number, like 3")
	}
	return n, nil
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
		copyText(pubKey)
	})
	copyBtn.Importance = widget.LowImportance
	return container.NewBorder(nil, nil, nil, copyBtn, lbl)
}

// labeledRowWidget puts a label to the left of a control.
func labeledRowWidget(label string, c fyne.CanvasObject) fyne.CanvasObject {
	return container.NewBorder(nil, nil, flushLeft(widget.NewLabel(label)), nil, c)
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
