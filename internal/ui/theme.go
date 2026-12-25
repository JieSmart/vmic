package ui

import (
	"github.com/egoist/mygo/plugins/glass"
	"github.com/egoist/mygo/style"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// The layout constants of the two windows, in DIPs.
// Portrait 460×620 matches the Nano Banana Liquid Glass design sheet.
const (
	TrayCardWidth  = 320
	TrayCardHeight = 196
	MainWidth      = 460
	MainHeight     = 620
	PagePadding    = 16
	SectionGap     = 11
)

// Vector icons drawn crisply at any DPI.
func svgIcon(shapes string) *ui.SVG {
	return ui.MustParseSVG([]byte(
		`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round">` +
			shapes + `</svg>`,
	))
}

var (
	icoMic      = svgIcon(`<rect x="5.5" y="1.8" width="5" height="8" rx="2.5"/><path d="M3.2 7.8a4.8 4.8 0 0 0 9.6 0"/><path d="M8 12.6v2M5.5 14.6h5"/>`)
	icoMicOff   = svgIcon(`<rect x="5.5" y="1.8" width="5" height="8" rx="2.5"/><path d="M3.2 7.8a4.8 4.8 0 0 0 9.6 0"/><path d="M8 12.6v2M2.2 2.2l11.6 11.6"/>`)
	icoRefresh  = svgIcon(`<path d="M13.2 8a5.2 5.2 0 1 1-1.3-3.4"/><path d="M13.2 2.4v2.6h-2.6"/>`)
	icoLock     = svgIcon(`<rect x="3.5" y="7" width="9" height="6.8" rx="1.8"/><path d="M5.5 7V5a2.5 2.5 0 0 1 5 0v2"/>`)
	icoLaptop   = svgIcon(`<rect x="2.5" y="3" width="11" height="7.5" rx="1.4"/><path d="M1.2 12.6h13.6"/>`)
	icoCheck    = svgIcon(`<circle cx="8" cy="8" r="6"/><path d="M5.4 8.2l1.8 1.8 3.6-3.8"/>`)
	icoSun      = svgIcon(`<circle cx="8" cy="8" r="2.8"/><path d="M8 1.6v1.4M8 13v1.4M1.6 8H3M13 8h1.4M3.5 3.5l1 1M11.5 11.5l1 1M12.5 3.5l-1 1M4.5 11.5l-1 1"/>`)
	icoMoon     = svgIcon(`<path d="M12.8 9.8A5.4 5.4 0 0 1 6.2 3.2a5.4 5.4 0 1 0 6.6 6.6z"/>`)
	icoAuto     = svgIcon(`<circle cx="8" cy="8" r="5.6"/><path d="M8 2.4v11.2"/>`)
	icoWave     = svgIcon(`<path d="M2.5 8v0M5.2 5.5v5M8 3v10M10.8 5.5v5M13.5 8v0"/>`)
	icoPower    = svgIcon(`<path d="M8 2.2v5.4"/><path d="M4.6 4.2a5.2 5.2 0 1 0 6.8 0"/>`)
	icoClose    = svgIcon(`<path d="M4 4l8 8M12 4l-8 8"/>`)
)

// Styles are bundles made once, as MyGo asks: a bundle shared between
// elements allocates nothing per frame, and later attributes win.
var (
	// windowRoot fills the window over macOS VibrancyGlass with a soft luminous
	// ambient tint so every glass card refracts depth instead of flat gray.
	windowRoot = s.Of(
		s.Width(s.Fill), s.Height(s.Fill),
		s.Direction(s.Vertical),
		s.Gap(6),
		s.PaddingBottom(10),
	)

	// scrollBody holds the stacked glass cards inside ScrollView.
	scrollBody = s.Of(
		s.Width(s.Fill),
		s.Direction(s.Vertical),
		s.Gap(SectionGap),
		s.Padding(2, PagePadding, 10, PagePadding),
	)

	// card is one translucent Liquid Glass card (relies on Glass's optical rim
	// rather than a heavy opaque gray border).
	card = s.Of(
		s.Width(s.Fill),
		s.Direction(s.Vertical),
		s.Gap(8),
		s.Padding(12, 16),
		s.Radius(18),
		s.Shadow(s.BoxShadow{Y: 3, Blur: 14, Color: cardShadow}),
	)

	// telemetryPill is the sleek status bar above the Sender cards.
	telemetryPill = s.Of(
		s.Width(s.Fill),
		s.Direction(s.Horizontal),
		s.Align(s.Center),
		s.Justify(s.SpaceBetween),
		s.Gap(8),
		s.Padding(9, 14),
		s.Radius(16),
		s.Shadow(s.BoxShadow{Y: 2, Blur: 10, Color: cardShadow}),
	)

	// sectionTitle is the subtle heading at the top of a glass card.
	sectionTitle = s.Of(s.FontSize(12), s.FontWeight(s.Semibold), s.TextColor(s.Palette.TextMuted))

	// fieldLabel names one row's control.
	fieldLabel = s.Of(s.FontSize(12), s.TextColor(s.Palette.TextMuted), s.NoShrink(true))

	// row is a horizontal line of controls.
	row = s.Of(s.Direction(s.Horizontal), s.Align(s.Center), s.Gap(8), s.Width(s.Fill))

	// rowAligned places its controls at the two ends of the row.
	rowAligned = s.Of(s.Direction(s.Horizontal), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(8), s.Width(s.Fill))

	// grow lets a control take the room left in its row.
	grow = s.Of(s.Grow(1))

	// title is the prominent heading used in dialogs.
	title = s.Of(s.FontSize(16), s.FontWeight(s.Semibold))

	// value is prominent primary text, such as a peer name or connection state.
	value = s.Of(s.FontSize(13), s.FontWeight(s.Medium))

	// switchLabel is the left-aligned label of a toggle row.
	switchLabel = s.Of(s.FontSize(13), s.TextColor(s.Palette.Text))

	// mutedText is secondary information.
	mutedText = s.Of(s.FontSize(12), s.TextColor(s.Palette.TextMuted))

	// tinyText is compact metadata (stats, helper captions).
	tinyText = s.Of(s.FontSize(11), s.TextColor(s.Palette.TextMuted))

	// monoText is aligned tabular digits for telemetry and addresses.
	monoText = s.Of(s.Font("ui-monospace"), s.FontSize(12))

	// pinHero displays the 6-digit pairing PIN ("839 412") in crisp tabular numerals.
	pinHero = s.Of(s.FontSize(20), s.FontWeight(s.Semibold), s.FontFeatures("tnum"))

	// pillChip is a soft frosted pill badge for role, Opus codec, or sample rate.
	pillChip = s.Of(
		s.Padding(3, 10), s.Radius(10),
		s.FontSize(11), s.FontWeight(s.Medium),
		s.Background(chipFill),
		s.TextColor(s.Palette.TextMuted),
	)

	// statusDot is a crisp 8×8 indicator dot.
	statusDot = s.Of(s.Width(8), s.Height(8), s.Radius(4), s.NoShrink(true))

	// banner warns or informs above the page content without blocking.
	banner = s.Of(
		s.Width(s.Fill), s.Padding(8, 12), s.Radius(14),
		s.FontSize(12),
		s.Align(s.Center), s.Gap(8),
	)

	// errorBanner tints the banner for errors.
	errorBanner = s.Of(banner, s.Background(dangerSoft), s.TextColor(s.Palette.Danger))

	// noticeBanner tints the banner for non-fatal notices.
	noticeBanner = s.Of(banner, s.Background(chipFill), s.TextColor(s.Palette.Text))

	// pillSegTrack is the frosted capsule wrapping segmented tabs.
	pillSegTrack = s.Of(
		s.Direction(s.Horizontal),
		s.Align(s.Center),
		s.Padding(3),
		s.Gap(2),
		s.Radius(18),
	)

	// pillSegItem is one segment button inside a pill segmented bar.
	pillSegItem = s.Of(
		s.Padding(5, 13),
		s.Radius(15),
		s.Align(s.Center),
		s.Justify(s.Center),
		s.Cursor(s.CursorPointer),
		s.FontSize(12),
		s.FontWeight(s.Medium),
	)

	// pillSegActive elevates the selected segment inside the glass track.
	pillSegActive = s.Of(
		pillSegItem,
		s.Background(segActiveFill),
		s.TextColor(s.Palette.Text),
		s.Shadow(s.BoxShadow{Y: 1, Blur: 4, Color: cardShadow}),
	)

	// pillSegIdle is an unselected segment.
	pillSegIdle = s.Of(
		pillSegItem,
		s.TextColor(s.Palette.TextMuted),
		s.Hover(s.Background(chipHover)),
	)

	// pillButton is a frosted Liquid Glass pill button (Copy, Refresh, Deny, etc.).
	pillButton = s.Of(
		s.Direction(s.Horizontal),
		s.Align(s.Center),
		s.Justify(s.Center),
		s.Gap(5),
		s.Padding(6, 12),
		s.Radius(15),
		s.Cursor(s.CursorPointer),
		s.FontSize(12),
		s.FontWeight(s.Medium),
		s.TextColor(s.Palette.Text),
		s.NoShrink(true),
		s.Hover(s.Background(chipHover)),
		s.Pressed(s.Opacity(0.82)),
		s.Disabled(s.Opacity(0.45)),
	)

	// heroPillButton is a prominent full-height (38pt) capsule action button.
	heroPillButton = s.Of(
		s.Direction(s.Horizontal),
		s.Align(s.Center),
		s.Justify(s.Center),
		s.Gap(6),
		s.Height(38),
		s.Padding(0, 16),
		s.Radius(19),
		s.Cursor(s.CursorPointer),
		s.FontSize(13),
		s.FontWeight(s.Semibold),
		s.Hover(s.Opacity(0.92)),
		s.Pressed(s.Opacity(0.82)),
		s.Disabled(s.Opacity(0.45)),
	)

	// primaryText is crisp white text over gradient/tinted hero buttons.
	primaryText = s.Of(s.FontSize(13), s.FontWeight(s.Semibold), s.TextColor(s.RGB(255, 255, 255)))

	// meterTrack is the 30fps horizontal level meter track.
	meterTrack = s.Of(s.Width(s.Fill), s.Height(9), s.Radius(5), s.Background(levelTrack))

	// switchTrack is an Apple-style 42×24 toggle pill.
	switchTrack = s.Of(
		s.Direction(s.Horizontal),
		s.Align(s.Center),
		s.Width(42), s.Height(24),
		s.Radius(12),
		s.Padding(2),
		s.NoShrink(true),
		s.Cursor(s.CursorPointer),
		s.Disabled(s.Opacity(0.42)),
	)

	// switchKnob is the 20×20 circular white thumb inside a toggle.
	switchKnob = s.Of(
		s.Width(20), s.Height(20),
		s.Radius(10),
		s.Background(s.RGB(255, 255, 255)),
		s.Shadow(s.BoxShadow{Y: 1, Blur: 3, Color: s.RGBA(0, 0, 0, 0.25)}),
	)

	// peerCard is one discovered LAN receiver pill.
	peerCard = s.Of(
		s.Width(s.Fill),
		s.Direction(s.Horizontal),
		s.Align(s.Center),
		s.Justify(s.SpaceBetween),
		s.Gap(8),
		s.Padding(9, 12),
		s.Radius(14),
		s.BorderWidth(1),
		s.Cursor(s.CursorPointer),
		s.Hover(s.Background(chipHover)),
	)

	// iconSm is a 14×14 inline SVG icon.
	iconSm = s.Of(s.Width(14), s.Height(14), s.NoShrink(true))

	// trayRoot is the compact 320×196 popover layout over macOS native NSPopover.
	trayRoot = s.Of(
		s.Width(s.Fill), s.Height(s.Fill),
		s.Direction(s.Vertical),
		s.Gap(11),
		s.Padding(14, 16),
	)

	// keycapChip is a subtle keyboard shortcut pill inside the Mute button.
	keycapChip = s.Of(
		s.Padding(2, 7),
		s.Radius(7),
		s.FontSize(11),
		s.FontWeight(s.Medium),
		s.Background(chipFill),
	)
)

// Liquid Glass materials.
var (
	glassCard       = glass.Glass{Interactive: true, Clarity: 0.15}
	glassCardStatic = glass.Glass{Clarity: 0.15}
	glassTrack      = glass.Glass{Clarity: 0.25}
	glassPill       = glass.Glass{Interactive: true, Clarity: 0.2}
	glassPanel      = glass.Glass{Clarity: 0.12}
)

// Gradient fills matching our Nano Banana macOS Tahoe Liquid Glass mockups.
var (
	gradWindowVibrant = ui.GradientFill(ui.LinearGradient{
		From:  themed(s.Hex("#cde4ff4d"), s.Hex("#1428475c")),
		To:    themed(s.Hex("#dfd4ff4d"), s.Hex("#24193d5c")),
		Angle: 145,
		Oklab: true,
	})
	gradWindowSolid = ui.GradientFill(ui.LinearGradient{
		From:  themed(s.Hex("#dbeafa"), s.Hex("#111c30")),
		To:    themed(s.Hex("#eae3fa"), s.Hex("#1d1730")),
		Angle: 145,
		Oklab: true,
	})

	gradPrimary   = ui.GradientFill(ui.LinearGradient{From: s.Hex("#1d84ff"), To: s.Hex("#0a6eff"), Angle: 90, Oklab: true})
	gradListening = ui.GradientFill(ui.LinearGradient{From: s.Hex("#1f8dff"), To: s.Hex("#28c973"), Angle: 90, Oklab: true})
	gradDanger    = ui.GradientFill(ui.LinearGradient{From: s.Hex("#ff6f66"), To: s.Hex("#f04d46"), Angle: 90, Oklab: true})
	gradMeter     = ui.GradientFill(ui.LinearGradient{From: s.Hex("#26b385"), To: s.Hex("#58e6a1"), Angle: 90, Oklab: true})
	gradAmberIcon = ui.GradientFill(ui.LinearGradient{From: s.Hex("#ffbe5c"), To: s.Hex("#ff8a3d"), Angle: 135, Oklab: true})
)

// themeSource maps the settings value to mygo's appearance source.
func themeSource(theme string) (src string) {
	switch theme {
	case "light":
		return "light"
	case "dark":
		return "dark"
	default:
		return "system"
	}
}

// themed returns a color that follows the system/app appearance automatically.
func themed(light, dark style.Color) style.Color {
	return s.LightDark(light, dark)
}

var (
	levelTrack    = themed(s.Hex("#00000016"), s.Hex("#ffffff20"))
	dotIdle       = themed(s.Hex("#8e8e93"), s.Hex("#636366"))
	dotActive     = themed(s.Hex("#34c759"), s.Hex("#30d158"))
	dotWarn       = themed(s.Hex("#ff9500"), s.Hex("#ff9f0a"))
	switchOnBg    = themed(s.Hex("#34c759"), s.Hex("#30d158"))
	switchOffBg   = themed(s.Hex("#00000022"), s.Hex("#ffffff26"))
	cardShadow    = themed(s.Hex("#1c355814"), s.Hex("#00000038"))
	segActiveFill = themed(s.Hex("#ffffffcc"), s.Hex("#ffffff29"))
	chipFill      = themed(s.Hex("#0000000d"), s.Hex("#ffffff16"))
	chipHover     = themed(s.Hex("#ffffff55"), s.Hex("#ffffff1c"))
	peerBorder    = themed(s.Hex("#34c75988"), s.Hex("#30d15888"))
	peerIdleEdge  = themed(s.Hex("#ffffff66"), s.Hex("#ffffff1a"))
	dangerSoft    = themed(s.Hex("#ff3b301c"), s.Hex("#ff453a28"))
	inputGlassBg  = themed(s.Hex("#ffffff72"), s.Hex("#ffffff12"))
	inputEdge     = themed(s.Hex("#00000012"), s.Hex("#ffffff1a"))
)
