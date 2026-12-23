// Package gui is the native Fyne frontend. It is PURE PRESENTATION over the
// same internal/daemon.Daemon the CLI and web UI use: every action flows
// through the Daemon and its subsystems (engine, the shared searchmux.Mux via
// Daemon.Search, the shared Confirm/Flag path, companion). The GUI holds no
// independent lifecycle, reconciliation, or spam-signal logic.
package gui

import (
	"image/color"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/theme"
)

// Palette: an after-hours reading room. Deep indigo surfaces, one lamp-amber
// accent, and a fixed colour per search layer (Local / Swarm / DHT) that means
// the same thing wherever a layer is mentioned in the app.
var (
	colBackground = rgb(0x14162a)
	colSidebar    = rgb(0x0f1122)
	colSurface    = rgb(0x1c1f38)
	colRaised     = rgb(0x282c4c)
	colLine       = rgb(0x343960)
	colText       = rgb(0xe9eaf6)
	colMuted      = rgb(0xa3a8cb)
	colAmber      = rgb(0xffb84d)
	colMint       = rgb(0x4fd1b5)
	colViolet     = rgb(0xb79bff)
	colRed        = rgb(0xff7a87)

	color0 = color.NRGBA{} // fully transparent

	colLocal = colAmber
	colSwarm = colMint
	colDHT   = colViolet
)

// swartzTheme is a fixed dark theme (it ignores the requested variant). Colours
// and a few sizes are overridden; fonts and icons delegate to the default theme.
type swartzTheme struct{}

var _ fyne.Theme = swartzTheme{}

func rgb(hex uint32) color.NRGBA {
	return color.NRGBA{R: uint8(hex >> 16), G: uint8(hex >> 8), B: uint8(hex), A: 0xff}
}

// withAlpha returns c at the given opacity.
func withAlpha(c color.NRGBA, a uint8) color.NRGBA {
	c.A = a
	return c
}

func (swartzTheme) Color(name fyne.ThemeColorName, _ fyne.ThemeVariant) color.Color {
	switch name {
	case theme.ColorNameBackground:
		return colBackground
	case theme.ColorNameButton:
		return colRaised
	case theme.ColorNameDisabledButton:
		return colSurface
	case theme.ColorNameDisabled:
		return rgb(0x9095bd) // also the colour of muted labels, so it keeps 4.5:1
	case theme.ColorNameForeground:
		return colText
	case theme.ColorNameForegroundOnPrimary, theme.ColorNameForegroundOnWarning,
		theme.ColorNameForegroundOnSuccess, theme.ColorNameForegroundOnError:
		return colSidebar
	case theme.ColorNameHover:
		return withAlpha(colText, 0x12)
	case theme.ColorNamePressed:
		return withAlpha(colAmber, 0x40)
	case theme.ColorNameFocus:
		return withAlpha(colAmber, 0x55)
	case theme.ColorNameSelection:
		return rgb(0x20243f) // quieter than an unfilled piece, which must stay visible on it
	case theme.ColorNameInputBackground:
		return colSurface
	case theme.ColorNameInputBorder, theme.ColorNameSeparator:
		return colLine
	case theme.ColorNameMenuBackground, theme.ColorNameOverlayBackground:
		return rgb(0x21253f)
	case theme.ColorNamePlaceHolder:
		return colMuted
	case theme.ColorNamePrimary, theme.ColorNameHyperlink, theme.ColorNameWarning:
		return colAmber
	case theme.ColorNameScrollBar:
		return withAlpha(colMuted, 0x80)
	case theme.ColorNameSuccess:
		return colMint
	case theme.ColorNameError:
		return colRed
	default:
		return theme.DefaultTheme().Color(name, theme.VariantDark)
	}
}

func (swartzTheme) Size(n fyne.ThemeSizeName) float32 {
	switch n {
	case theme.SizeNameInputRadius, theme.SizeNameSelectionRadius:
		return 7
	case theme.SizeNameHeadingText:
		return 25
	case theme.SizeNameSubHeadingText:
		return 17
	case theme.SizeNameCaptionText:
		return 12
	default:
		return theme.DefaultTheme().Size(n)
	}
}

func (swartzTheme) Font(s fyne.TextStyle) fyne.Resource     { return theme.DefaultTheme().Font(s) }
func (swartzTheme) Icon(n fyne.ThemeIconName) fyne.Resource { return theme.DefaultTheme().Icon(n) }
