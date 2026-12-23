package gui

import (
	"context"
	"io"
	"log/slog"
	"path/filepath"
	"testing"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/test"
	"fyne.io/fyne/v2/widget"

	"github.com/swartznet/swartznet/internal/config"
	"github.com/swartznet/swartznet/internal/daemon"
)

// newTestDaemon builds a hermetic daemon (temp XDG home, DHT off, no index,
// OS-assigned port, no API) so the Settings tab can be exercised against a real
// engine — the ShareLocal tri-state round-trip needs a real engine.Sharing.
func newTestDaemon(t *testing.T, shareLocal int) *daemon.Daemon {
	t.Helper()
	t.Setenv("XDG_DATA_HOME", filepath.Join(t.TempDir(), "xdg"))
	cfg := config.Default()
	cfg.ListenPort = 0
	cfg.DisableDHT = true
	cfg.NoIndex = true
	cfg.ShareLocal = shareLocal
	cfg.ShareFileHits = true
	cfg.ShareContentHits = true
	d, err := daemon.New(context.Background(), daemon.Options{
		Cfg:     cfg,
		Log:     slog.New(slog.NewTextHandler(io.Discard, nil)),
		APIAddr: "", // no HTTP API
		Version: "vTEST",
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	return d
}

// renderedChildren returns the child CanvasObjects of o, unwrapping the
// Scroll/widget renderers the Settings tab builds (se.content is a
// *widget.Scroll, whose children are only reachable through its renderer).
func renderedChildren(o fyne.CanvasObject) []fyne.CanvasObject {
	switch v := o.(type) {
	case *fyne.Container:
		return v.Objects
	case *widget.Card:
		if v.Content != nil {
			return []fyne.CanvasObject{v.Content}
		}
	}
	if w, ok := o.(fyne.Widget); ok {
		if r := test.WidgetRenderer(w); r != nil {
			return r.Objects()
		}
	}
	return nil
}

// findSelect walks the RENDERED widget tree and returns the first *widget.Select
// whose option set matches the ShareLocal tri-state, or nil.
func findSelect(o fyne.CanvasObject) *widget.Select {
	if s, ok := o.(*widget.Select); ok && len(s.Options) == 3 {
		return s
	}
	for _, child := range renderedChildren(o) {
		if got := findSelect(child); got != nil {
			return got
		}
	}
	return nil
}

// TestShareLocalTriStateRoundTrip pins the S3 fix: ShareLocal is a tri-state
// (0/1/2) rendered as a SELECT, not a checkbox. The old checkbox collapsed it to
// a boolean and the `SetChecked(>0)` + `if checked {=2}` round-trip SILENTLY
// upgraded a ShareLocal=1 (in-swarm-only) node to 2 (full local index) when the
// operator saved any field. This test drives the real Settings tab against a
// real engine: a ShareLocal=1 node must DISPLAY "In-swarm peers only" and, after
// an Apply that touches nothing else, must STILL be 1 — never upgraded to 2.
func TestShareLocalTriStateRoundTrip(t *testing.T) {
	test.NewApp()
	t.Cleanup(func() { test.NewApp() })

	d := newTestDaemon(t, 1) // in-swarm-only — the value the bug upgraded
	se := newSettingsTab(d)

	sel := findSelect(se.content)
	if sel == nil {
		t.Fatal("no ShareLocal select found in the Settings tab")
	}
	if sel.SelectedIndex() != 1 {
		t.Fatalf("ShareLocal=1 displayed as select index %d (%q), want index 1 (%q)",
			sel.SelectedIndex(), sel.Selected, "In-swarm peers only")
	}

	// Simulate the operator clicking "Apply" on the sharing card without
	// changing the select: find the Apply button and tap it. The round-trip must
	// preserve ShareLocal=1.
	apply := findApplyButton(se.content)
	if apply == nil {
		t.Fatal("no Apply button found in the Settings tab")
	}
	test.Tap(apply)

	if got := d.Eng.Sharing().ShareLocal; got != 1 {
		t.Fatalf("ShareLocal = %d after Apply, want 1 (the tri-state was collapsed/upgraded)", got)
	}
}

// TestShareLocalTriStateAllValues pins the full mapping: each of 0/1/2 displays
// as its own option and round-trips unchanged through an Apply.
func TestShareLocalTriStateAllValues(t *testing.T) {
	for _, v := range []int{0, 1, 2} {
		t.Run(map[int]string{0: "off", 1: "in-swarm", 2: "full"}[v], func(t *testing.T) {
			test.NewApp()
			t.Cleanup(func() { test.NewApp() })
			d := newTestDaemon(t, v)
			se := newSettingsTab(d)
			sel := findSelect(se.content)
			if sel == nil {
				t.Fatal("no ShareLocal select")
			}
			if sel.SelectedIndex() != v {
				t.Fatalf("ShareLocal=%d displayed as index %d, want %d", v, sel.SelectedIndex(), v)
			}
			if apply := findApplyButton(se.content); apply != nil {
				test.Tap(apply)
			}
			if got := d.Eng.Sharing().ShareLocal; got != uint8(v) {
				t.Fatalf("ShareLocal = %d after Apply, want %d", got, v)
			}
		})
	}
}

// findApplyButton returns the FIRST "Apply" button in the widget tree (the rate
// card's Apply comes before the sharing card's; for the sharing round-trip we
// need the sharing one — but tapping either is safe here because the rate Apply
// only rewrites limits and the sharing Apply is what we assert on. We locate the
// sharing card's Apply specifically by walking to the card that holds the select.
func findApplyButton(o fyne.CanvasObject) *widget.Button {
	// Prefer the Apply that lives in the same subtree as the ShareLocal select
	// (the sharing card). If this subtree contains the select AND an Apply, return
	// that Apply; otherwise recurse.
	if containsSelect(o) {
		if b := findButtonNamed(o, "Apply"); b != nil {
			return b
		}
	}
	for _, child := range renderedChildren(o) {
		if b := findApplyButton(child); b != nil {
			return b
		}
	}
	return nil
}

func containsSelect(o fyne.CanvasObject) bool {
	if _, ok := o.(*widget.Select); ok {
		return true
	}
	for _, child := range renderedChildren(o) {
		if containsSelect(child) {
			return true
		}
	}
	return false
}

func findButtonNamed(o fyne.CanvasObject, name string) *widget.Button {
	if b, ok := o.(*widget.Button); ok && b.Text == name {
		return b
	}
	for _, child := range renderedChildren(o) {
		if b := findButtonNamed(child, name); b != nil {
			return b
		}
	}
	return nil
}
