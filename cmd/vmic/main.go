// Command vmic is the desktop client: a single app that sends a microphone
// to another machine and receives one, appearing as a microphone through a
// virtual sound card.
//
// It starts as MyGo 1.0 asks (Spec 05 §1): the startup-safe calls before
// App.Run, everything that needs the runtime inside App.WhenReady.
package main

import (
	"log"
	"sync/atomic"

	"github.com/jiesmart/vmic/internal/i18n/locales"

	"github.com/egoist/mygo"

	mygoui "github.com/egoist/mygo/ui"

	"github.com/jiesmart/vmic/internal/app"
	"github.com/jiesmart/vmic/internal/config"
	"github.com/jiesmart/vmic/internal/ui"
)

func main() {
	mygo.App.SetName("VMic")
	// A second launch wakes the window already running instead of starting a
	// second sender or receiver.
	mygo.App.RequestSingleInstanceLock()

	store, err := app.OpenStore()
	if err != nil {
		// Without settings the app cannot know its role or language; failing
		// loudly beats starting with a silent, wrong state.
		log.Fatalf("vmic: %v", err)
	}
	cfg := store.Snapshot()

	// The appearance is a preference, so it applies before the first window
	// exists, as Theme.SetSource may be called before App.Run.
	mygo.Theme.SetSource(mygo.ThemeSource(themeSource(cfg.Theme)))

	// Startup Dock policy:
	// - Already configured (+ StartMinimizedToTray): launch directly in the
	//   menu bar as an accessory app with no Dock icon.
	// - Not yet configured (or start minimized disabled): show both the main
	//   window and the Dock icon.
	startInTray := cfg.ShouldStartInTray()
	if startInTray {
		mygo.App.SetActivationPolicy(mygo.ActivationPolicyAccessory)
	} else {
		mygo.App.SetActivationPolicy(mygo.ActivationPolicyRegular)
	}

	engine := app.NewEngine(store)

	var (
		model    *ui.Model
		mainWin  *mygo.Window
		trayCard *mygo.Window
		quitting atomic.Bool
	)

	mygo.App.WhenReady(func() {
		if len(appIconPNG) > 0 {
			_ = mygo.App.Dock.SetIcon(appIconPNG)
		}
		model = ui.NewModel(store, engine)
		engine.AttachModel(model)
		model.OnThemeChanged = func(theme string) {
			mygo.Theme.SetSource(mygo.ThemeSource(themeSource(theme)))
		}
		model.OnLocaleChosen = func(tag string) {
			mygo.App.SetLocale(tag)
			mygo.App.SetMenu(buildMenu(model))
		}
		model.OnHotkeyChanged = func(acc string) {
			engine.RegisterMuteHotkey(acc, model.ToggleMute)
		}
		model.OnQuit = func() {
			quitting.Store(true)
			mygo.App.Quit()
		}
		model.OnTrayStateChanged = func(conn string, muted bool) {
			engine.UpdateTrayIcon(conn, muted)
		}
		model.OnLaunchAtLoginChanged = func(on bool) {
			engine.SetLaunchAtLogin(on)
		}

		// The language must be chosen here, not before Run.
		//
		// On macOS MyGo keeps the app's language in its AppleLanguages defaults,
		// which only exist once the app is running: a SetLocale before Run is
		// overwritten by the system's own resolution when the first window is
		// made, which shows the saved language in the settings file and English
		// in the window. Setting it inside WhenReady, before the window is
		// created, is what makes the saved choice the one the window shows.
		if cfg.Locale != "" {
			mygo.App.SetLocale(cfg.Locale)
		}

		// The macOS menu bar: a VMic menu with the app's own commands, in the
		// app's language (Spec 05 §4.2's settings reach these too). MyGo adds
		// the standard Edit, Window and Help menus itself.
		mygo.App.SetMenu(buildMenu(model))

		// Startup audio and driver work: load the libraries, notice a crashed
		// run's leftover microphone switch, and pick up the devices.
		engine.Start()

		showMainWindow = func() {
			engine.HideTrayCard()
			mygo.App.Dock.Show()
			if mainWin != nil {
				mainWin.Show()
				mainWin.Focus()
			}
		}
		hideMainWindow := func() {
			if mainWin != nil {
				mainWin.Hide()
			}
			mygo.App.Dock.Hide()
		}
		// A takeover must reach the user wherever the app is: the dialog is
		// drawn inside the main window, so the window has to come forward first.
		model.OnRaiseWindow = showMainWindow

		mainWin = mygo.NewWindow(mygo.WindowOptions{
			Title:           "VMic",
			Width:           ui.MainWidth,
			Height:          ui.MainHeight,
			MinWidth:        420,
			MinHeight:       560,
			Hidden:          startInTray,
			StateKey:        "main",
			TitleBarStyle:   mygo.TitleBarHiddenInset,
			TitleBarHeight:  44,
			Transparent:     true,
			Vibrancy:        mygo.VibrancyGlass,
			BackgroundColor: "",
			Content:         mygoUIView(model.View),
		})

		tray, trayErr := mygo.NewTray(mygo.TrayOptions{
			Title:          "",
			Icon:           engine.TrayIcon(),
			IconIsTemplate: true,
		})
		if trayErr != nil {
			log.Printf("vmic: no menu bar icon: %v", trayErr)
		} else {
			_ = tray.SetIconSize(engine.TrayIcon(), true, 18, 18)
			tray.SetToolTip("VMic")
			tray.SetAccessibilityLabel("VMic")
			tray.OnClick(func() { engine.ToggleTrayCard() })
			engine.AttachTray(tray)
		}

		// The tray card is a flyout hanging from the icon, hidden until the
		// user asks for it.
		if tray != nil {
			trayCard = mygo.NewFlyout(mygo.FlyoutOptions{
				Tray:      tray,
				Placement: mygo.PlacementBottom,
				Width:     ui.TrayCardWidth,
				Height:    ui.TrayCardHeight,
				Focusable: true,
				Hidden:    true,
				Popover:   true,
				Vibrancy:  mygo.VibrancyGlass,
				Content:   mygoUIView(model.TrayView),
			})
			engine.AttachTrayCard(trayCard)
		}

		engine.RegisterMuteHotkey(model.HotkeyAccelerator(), model.ToggleMute)

		// Closing the main window hides BOTH the main window and the Dock icon
		// while keeping the menu bar icon alive — except when quitting.
		mygo.App.OnBeforeQuit(func(*mygo.QuitEvent) {
			quitting.Store(true)
		})
		mygo.App.OnQuitCanceled(func() {
			quitting.Store(false)
		})
		mainWin.OnClose(func(e *mygo.CloseEvent) {
			if quitting.Load() {
				return
			}
			e.PreventDefault()
			hideMainWindow()
		})
		mygo.App.OnActivate(func(hasVisibleWindows bool) {
			if !hasVisibleWindows && !quitting.Load() {
				showMainWindow()
			}
		})
		mygo.App.OnWindowAllClosed(func() {})
		mygo.App.OnWillQuit(func(*mygo.QuitEvent) {
			quitting.Store(true)
			engine.Shutdown()
		})
	})

	// The second launch of RequestSingleInstanceLock lands here.
	mygo.App.OnSecondInstance(func(args []string, workingDir string) {
		showMainWindow()
	})

	if err := mygo.App.Run(); err != nil {
		log.Fatal(err)
	}
}

// showMainWindow brings the main window forward. It is a variable because the
// menu is built before the window exists, and a menu item's callback outlives
// that ordering.
var showMainWindow = func() {}

// buildMenu is the app menu: the commands a menu bar is expected to have, each
// doing the same thing its in-window control does.
func buildMenu(model *ui.Model) *mygo.Menu {
	return mygo.NewMenu([]*mygo.MenuItem{
		{
			Label: "VMic",
			Submenu: []*mygo.MenuItem{
				{Label: locales.TrayOpenWindow(), Accelerator: "CmdOrCtrl+O", Click: func(*mygo.MenuItem, *mygo.Window) {
					showMainWindow()
				}},
				{Label: locales.TabSettings(), Accelerator: "CmdOrCtrl+,", Click: func(*mygo.MenuItem, *mygo.Window) {
					model.SelectPage(ui.PageSettings)
					showMainWindow()
				}},
				mygo.Separator(),
				// Toggling the microphone is the one command worth having while
				// the app is in the background, and it is the same action the
				// global shortcut runs.
				{Label: locales.TrayMute(), Accelerator: "CmdOrCtrl+Shift+M", Click: func(*mygo.MenuItem, *mygo.Window) {
					model.ToggleMute()
				}},
				mygo.Separator(),
				{Role: mygo.RoleHide},
				{Role: mygo.RoleHideOthers},
				mygo.Separator(),
				{Role: mygo.RoleQuit},
			},
		},
		{Label: locales.TabSender(), Submenu: []*mygo.MenuItem{
			{Label: locales.SenderConnect(), Accelerator: "CmdOrCtrl+Return", Click: func(*mygo.MenuItem, *mygo.Window) {
				model.SelectPage(ui.PageSender)
				model.Connect()
				showMainWindow()
			}},
			{Label: locales.SenderDisconnect(), Click: func(*mygo.MenuItem, *mygo.Window) {
				model.Disconnect()
			}},
		}},
		{Label: locales.TabReceiver(), Submenu: []*mygo.MenuItem{
			{Label: locales.ReceiverStartListening(), Click: func(*mygo.MenuItem, *mygo.Window) {
				model.SelectPage(ui.PageReceiver)
				model.StartListening()
				showMainWindow()
			}},
			{Label: locales.ReceiverDisconnect(), Click: func(*mygo.MenuItem, *mygo.Window) {
				model.Disconnect()
			}},
			{Label: locales.ReceiverNewPin(), Click: func(*mygo.MenuItem, *mygo.Window) {
				model.NewPin()
			}},
		}},
	})
}

// mygoUIView wraps a view function as MyGo's window content.
func mygoUIView(v func()) mygo.Content { return mygoui.View(v) }

// themeSource maps a saved appearance to mygo's source, as internal/ui does
// for the window.
func themeSource(theme string) string {
	switch theme {
	case config.ThemeLight:
		return "light"
	case config.ThemeDark:
		return "dark"
	default:
		return "system"
	}
}
