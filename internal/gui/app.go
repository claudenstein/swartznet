package gui

import (
	"context"
	"fmt"
	"sync"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/app"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/driver/desktop"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"

	"github.com/swartznet/swartznet/internal/daemon"
)

// App is the Fyne GUI. It owns the window and the page poll goroutines but NOT
// the Daemon's subsystems — every action flows through the shared Daemon.
type App struct {
	fyne      fyne.App
	win       fyne.Window
	daemon    *daemon.Daemon
	cancel    context.CancelFunc
	version   string
	buildDate string
	closeOnce sync.Once

	dl  *downloadsTab
	sr  *searchTab
	st  *statusTab
	nav *navigation
}

// New constructs the GUI over an already-wired Daemon. version/buildDate come
// from the single build-stamped source (the cmd shim). Call Run to show it.
func New(d *daemon.Daemon, version, buildDate string) *App {
	return newWithApp(app.NewWithID("net.swartznet.gui"), d, version, buildDate)
}

// newWithApp builds the GUI on a given Fyne app, so tests can drive the whole
// window under Fyne's headless driver.
func newWithApp(fa fyne.App, d *daemon.Daemon, version, buildDate string) *App {
	fa.Settings().SetTheme(swartzTheme{})
	fa.SetIcon(AppIcon)

	win := fa.NewWindow("SwartzNet " + version)
	win.SetIcon(AppIcon)
	win.SetPadded(false)
	win.Resize(fyne.NewSize(1080, 700))

	ctx, cancel := context.WithCancel(context.Background())
	a := &App{fyne: fa, win: win, daemon: d, cancel: cancel, version: version, buildDate: buildDate}

	a.dl = newDownloadsTab(ctx, d)
	a.sr = newSearchTab(ctx, d)
	a.st = newStatusTab(ctx, d)
	cp := newCompanionTab(ctx, d)
	se := newSettingsTab(d)
	se.version, se.buildDate = version, buildDate

	// Wire each page's window resolver so dialogs raise on the main window.
	winFn := func() fyne.Window { return a.win }
	a.dl.win = winFn
	a.sr.win = winFn
	cp.win = winFn
	se.win = winFn

	a.nav = newNavigation(version, []navPage{
		{"Downloads", theme.DownloadIcon(), a.dl.content},
		{"Search", theme.SearchIcon(), a.sr.content},
		{"Status", theme.InfoIcon(), a.st.content},
		{"Companion", theme.AccountIcon(), cp.content},
		{"Settings", theme.SettingsIcon(), se.content},
	})
	a.nav.onShow = func(i int) {
		if i == pageSearch {
			win.Canvas().Focus(a.sr.queryEntry)
		}
	}
	a.dl.onRates = func(down, up int64) {
		a.nav.setRates(down, up)
		a.st.graph.push(down, up)
	}
	a.dl.refresh()

	a.installMenu()
	win.SetContent(a.nav.content)
	a.nav.show(pageDownloads)
	win.SetCloseIntercept(a.onClose)
	return a
}

// Page order in the sidebar.
const (
	pageDownloads = iota
	pageSearch
	pageStatus
	pageCompanion
	pageSettings
)

func (a *App) installMenu() {
	add := fyne.NewMenuItem("Add torrent…", func() {
		a.nav.show(pageDownloads)
		a.dl.showAddDialog()
	})
	add.Shortcut = &desktop.CustomShortcut{KeyName: fyne.KeyN, Modifier: fyne.KeyModifierShortcutDefault}
	create := fyne.NewMenuItem("Create torrent…", func() {
		a.nav.show(pageDownloads)
		a.dl.showCreateDialog()
	})
	quit := fyne.NewMenuItem("Quit", a.onClose)
	quit.IsQuit = true
	fileMenu := fyne.NewMenu("File", add, create, fyne.NewMenuItemSeparator(), quit)

	keys := []fyne.KeyName{fyne.Key1, fyne.Key2, fyne.Key3, fyne.Key4, fyne.Key5}
	viewMenu := fyne.NewMenu("View")
	for i, p := range a.nav.pages {
		item := fyne.NewMenuItem(p.title, func() { a.nav.show(i) })
		item.Shortcut = &desktop.CustomShortcut{KeyName: keys[i], Modifier: fyne.KeyModifierShortcutDefault}
		viewMenu.Items = append(viewMenu.Items, item)
	}
	helpMenu := fyne.NewMenu("Help",
		fyne.NewMenuItem("About SwartzNet", func() { ShowAbout(a.win, a.daemon, a.version, a.buildDate) }),
	)
	a.win.SetMainMenu(fyne.NewMainMenu(fileMenu, viewMenu, helpMenu))
}

// Run shows the window and blocks until it closes.
func (a *App) Run() {
	a.win.ShowAndRun()
}

// onClose cancels the GUI-local context (stopping the page poll goroutines),
// closes the Daemon (single lifecycle — the GUI owns it), and quits Fyne. The
// teardown can take seconds, so it runs off the UI thread with the window
// already hidden instead of leaving a frozen window on screen.
func (a *App) onClose() {
	a.closeOnce.Do(func() {
		a.cancel()
		a.win.Hide()
		go func() {
			if a.daemon != nil {
				_ = a.daemon.Close()
			}
			fyne.Do(a.fyne.Quit)
		}()
	})
}

type navPage struct {
	title   string
	icon    fyne.Resource
	content fyne.CanvasObject
}

// navigation is the sidebar plus the stack of pages it switches between.
type navigation struct {
	content fyne.CanvasObject
	pages   []navPage
	buttons []*widget.Button
	marks   []*canvas.Rectangle
	current int
	down    *widget.Label
	up      *widget.Label
	onShow  func(int)
}

const sidebarWidth = 184

func newNavigation(version string, pages []navPage) *navigation {
	n := &navigation{pages: pages, current: -1, down: captionLabel(""), up: captionLabel("")}

	logo := canvas.NewImageFromResource(AppIcon)
	logo.FillMode = canvas.ImageFillContain
	logo.CornerRadius = 7
	logo.SetMinSize(fyne.NewSize(30, 30))
	name := subheading("SwartzNet")
	name.Truncation = fyne.TextTruncateEllipsis
	brand := container.NewBorder(nil, nil, container.NewCenter(logo), nil, name)

	items := container.NewVBox()
	stack := container.NewStack()
	for i, p := range pages {
		b := widget.NewButtonWithIcon(p.title, p.icon, func() { n.show(i) })
		b.Alignment = widget.ButtonAlignLeading
		b.Importance = widget.LowImportance
		mark := canvas.NewRectangle(color0)
		mark.CornerRadius = 2
		n.buttons = append(n.buttons, b)
		n.marks = append(n.marks, mark)
		items.Add(container.NewBorder(nil, nil, inset(0, 6, minSize(3, 0, mark)), nil, b))
		p.content.Hide()
		stack.Add(p.content)
	}

	foot := container.NewVBox(
		widget.NewSeparator(),
		container.NewBorder(nil, nil, dot(colAmber), nil, n.down),
		container.NewBorder(nil, nil, dot(colMint), nil, n.up),
		captionLabel(version),
	)
	n.setRates(0, 0)

	side := container.NewStack(canvas.NewRectangle(colSidebar),
		inset(12, 14, container.NewBorder(container.NewVBox(brand, items), foot, nil, nil)))
	n.content = container.NewBorder(nil, nil, minSize(sidebarWidth, 0, side), nil, stack)
	return n
}

// show switches to page i. Pages stay constructed, so a search or a half-typed
// setting survives moving between them.
func (n *navigation) show(i int) {
	if i < 0 || i >= len(n.pages) || i == n.current {
		return
	}
	n.current = i
	for j, p := range n.pages {
		if j == i {
			p.content.Show()
			n.buttons[j].Importance = widget.MediumImportance
			n.marks[j].FillColor = colAmber
		} else {
			p.content.Hide()
			n.buttons[j].Importance = widget.LowImportance
			n.marks[j].FillColor = color0
		}
		n.buttons[j].Refresh()
		n.marks[j].Refresh()
	}
	if n.onShow != nil {
		n.onShow(i)
	}
}

func (n *navigation) setRates(down, up int64) {
	n.down.SetText(fmt.Sprintf("Down %s/s", humanBytes(down)))
	n.up.SetText(fmt.Sprintf("Up %s/s", humanBytes(up)))
}
