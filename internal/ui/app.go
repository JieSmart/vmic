package ui

import (
	"fmt"
	"math"
	"sync/atomic"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"github.com/jiesmart/vmic/internal/config"
	"github.com/jiesmart/vmic/internal/i18n/locales"
)

// CaptureContext records the main window's context the first time View runs,
// so the model can reach the main thread from audio and network goroutines.
func (m *Model) CaptureContext() {
	c := ui.Current()
	m.ctx.Store(c)
	m.startLevelTicker(c)
}

// CaptureTrayContext records the tray flyout's context separately so mounting
// the flyout never overwrites the main window's context.
func (m *Model) CaptureTrayContext() {
	c := ui.Current()
	m.trayCtx.Store(c)
	m.startLevelTicker(c)
}

// startLevelTicker moves the coalesced audio level into signals 30 times a
// second, as Spec 05 §1 asks; reading it per frame instead would repaint the
// meter on every captured block.
func (m *Model) startLevelTicker(c *ui.Context) {
	if !m.levelTicking.CompareAndSwap(false, true) {
		return
	}
	var tick func()
	tick = func() {
		m.levelPeak.Set(floatToUnit(m.readAtomic(&m.level.peak)))
		m.levelDB.Set(m.readAtomic(&m.level.db))
		c.After(levelTickInterval, tick)
	}
	c.After(levelTickInterval, tick)
}

// levelTickInterval is the meter's refresh period, 30fps.
const levelTickInterval = 33 * 1e6 // ns, 33ms

func (m *Model) readAtomic(v *atomic.Uint64) float64 {
	return math.Float64frombits(v.Load())
}

// floatToUnit keeps a level inside 0..1: a hot microphone can overshoot.
func floatToUnit(v float64) float64 {
	if math.IsNaN(v) || v < 0 {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
}

// tr wraps a locale accessor so any text binding refreshes live when the user
// flips between zh-CN and en-US.
func (m *Model) tr(fn func() string) func() string {
	return func() string {
		_ = m.locale.Get()
		return fn()
	}
}

// enableVibrancyRoot clears the opaque root background whenever the window has
// real OS vibrancy (macOS VibrancyGlass / Windows Acrylic), matching MyGo's
// official vibrancy guidance.
func (m *Model) enableVibrancyRoot(c *ui.Context) ui.Reader[bool] {
	vibrant := c.Vibrancy()
	c.Root().Style(s.Dynamic(func() s.Attr {
		if vibrant.Get() {
			return s.Background(s.Transparent)
		}
		return s.Attr{}
	}))
	return vibrant
}

// backdropAttr paints a soft Tahoe Liquid Glass aurora wash behind the glass
// cards: translucent when OS vibrancy is active, full soft gradient otherwise.
func (m *Model) backdropAttr(vibrant ui.Reader[bool]) s.Attr {
	return s.Dynamic(func() s.Attr {
		if vibrant.Get() {
			return gradWindowVibrant
		}
		return gradWindowSolid
	})
}

// View is the main window's root.
func (m *Model) View() {
	m.CaptureContext()
	m.applyTheme()
	c := ui.Current()
	vibrant := m.enableVibrancyRoot(c)

	ui.Column().Style(windowRoot, m.backdropAttr(vibrant)).Children(func() {
		m.header()
		ui.Show(func() bool { return m.lastError.Get() != "" }, func() {
			ui.Box().Style(s.Padding(0, PagePadding)).Children(func() {
				m.bannerRow()
			})
		})
		ui.ScrollView().Style(s.Of(s.Grow(1), s.Width(s.Fill))).Children(func() {
			ui.Column().Style(scrollBody).Children(func() {
				ui.DynamicOn(m.page.Get, func(p int) {
					switch p {
					case PageSender:
						m.senderPage()
					case PageSettings:
						m.settingsPage()
					default:
						m.receiverPage()
					}
				})
			})
		})
	})
	m.takeoverDialog()
	m.monitorWarningDialog()
}

func (m *Model) applyTheme() {
	if m.OnThemeChanged == nil {
		return
	}
	m.OnThemeChanged(m.theme.Peek())
}

// ---------------------------------------------------------------------------
// Reusable Liquid Glass primitives

// pillSegmented draws a capsule-shaped Liquid Glass segmented control whose
// selected option lifts on a luminous frosted pill.
func (m *Model) pillSegmented(selected *ui.Signal[int], labels []func() string, onChange func()) {
	ui.Row().Style(pillSegTrack).Material(glassTrack).Children(func() {
		for idx, labelFn := range labels {
			i := idx
			fn := labelFn
			ui.Row().
				Role(ui.RoleRadio).
				Focusable().
				Style(s.Dynamic(func() s.Attr {
					if selected.Get() == i {
						return pillSegActive
					}
					return pillSegIdle
				})).
				OnClick(func() {
					if selected.Peek() == i {
						return
					}
					selected.Set(i)
					if onChange != nil {
						onChange()
					}
				}).
				Children(func() {
					ui.Text(m.tr(fn))
				})
		}
	})
}

// glassBtn draws a frosted pill button with optional leading SVG icon.
func (m *Model) glassBtn(label func() string, icon *ui.SVG, extra s.Attr, disabled func() bool, onClick func()) ui.Element {
	el := ui.Row().
		Role(ui.RoleButton).
		Focusable().
		Style(s.Of(pillButton, extra)).
		Material(glassPill).
		OnClick(onClick)
	if disabled != nil {
		el.Disabled(disabled)
	}
	el.Children(func() {
		if icon != nil {
			ui.Icon(icon).Style(iconSm)
		}
		ui.Text(label)
	})
	return el
}

// gradientBtn draws a luminous capsule CTA button (blue, blue-to-emerald, or coral-red).
func (m *Model) gradientBtn(label func() string, icon *ui.SVG, grad s.Attr, extra s.Attr, disabled func() bool, onClick func()) ui.Element {
	el := ui.Row().
		Role(ui.RoleButton).
		Focusable().
		Style(s.Of(heroPillButton, extra), grad, s.Shadow(s.BoxShadow{Y: 3, Blur: 12, Color: cardShadow})).
		OnClick(onClick)
	if disabled != nil {
		el.Disabled(disabled)
	}
	el.Children(func() {
		if icon != nil {
			ui.Icon(icon).Style(s.Of(iconSm, s.TextColor(s.RGB(255, 255, 255))))
		}
		ui.Text(label).Style(primaryText)
	})
	return el
}

// toggleRow renders a macOS/iOS-style setting row: label on the LEFT,
// green Apple pill toggle switch on the RIGHT.
func (m *Model) toggleRow(on *ui.Signal[bool], labelFn func() string, disabled func() bool, onChange func(), trailing func()) {
	ui.Row().Style(rowAligned).Children(func() {
		ui.Row().Style(s.Of(s.Direction(s.Horizontal), s.Align(s.Center), s.Gap(8))).Children(func() {
			ui.Text(m.tr(labelFn)).Style(switchLabel)
			if trailing != nil {
				trailing()
			}
		})
		sw := ui.SwitchBase(on).
			Label(m.tr(labelFn)).
			Style(switchTrack, s.Dynamic(func() s.Attr {
				if on.Get() {
					return s.Of(s.Background(switchOnBg), s.Justify(s.End))
				}
				return s.Of(s.Background(switchOffBg), s.Justify(s.Start))
			})).
			OnChange(onChange)
		if disabled != nil {
			sw.Disabled(disabled)
		}
		sw.Children(func() {
			ui.Box().Style(switchKnob)
		})
	})
}

// glassInput styles a text input with a soft translucent capsule look.
func glassInputStyle(extra ...s.Attr) s.Attr {
	base := s.Of(
		s.Background(inputGlassBg),
		s.BorderWidth(1),
		s.BorderColor(inputEdge),
		s.Radius(11),
		s.Padding(6, 10),
	)
	if len(extra) == 0 {
		return base
	}
	all := make([]s.Attr, 0, len(extra)+1)
	all = append(all, base)
	all = append(all, extra...)
	return s.Of(all...)
}

// ---------------------------------------------------------------------------
// Header & banner

// header keeps balanced left/right columns so the pill segmented control sits
// dead-center with generous clearance from macOS traffic lights.
func (m *Model) header() {
	bar := ui.Current().TitleBar()
	ui.Row().DragWindow().Style(
		s.Of(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(8)),
		s.Dynamic(func() s.Attr {
			b := bar.Get()
			h := float32(b.Height)
			if h < 48 {
				h = 48
			}
			return s.Of(s.MinHeight(h), s.Padding(10, PagePadding, 4, PagePadding))
		}),
	).Children(func() {
		// Left slot clears macOS traffic lights cleanly.
		ui.Box().Style(s.Dynamic(func() s.Attr {
			w := float32(bar.Get().Left)
			if w < 72 {
				w = 72
			}
			return s.Of(s.Width(w), s.NoShrink(true))
		}))

		// Centered Liquid Glass segmented tabs.
		ui.Row().Style(s.Of(s.Grow(1), s.Justify(s.Center), s.Align(s.Center))).Children(func() {
			m.pillSegmented(
				m.page,
				[]func() string{locales.TabSender, locales.TabReceiver, locales.TabSettings},
				func() { m.onPageChosen() },
			)
		})

		// Right slot uses natural width so Theme + EN/中 pills never clip on 460px windows.
		ui.Row().Style(s.Of(s.Direction(s.Horizontal), s.Justify(s.End), s.Align(s.Center), s.Gap(5), s.NoShrink(true))).Children(func() {
			m.themeButton()
			m.localeButton()
		})
	})
}

func (m *Model) themeButton() {
	label := func() string {
		_ = m.locale.Get()
		switch m.theme.Get() {
		case config.ThemeLight:
			return locales.SettingsThemeLight()
		case config.ThemeDark:
			return locales.SettingsThemeDark()
		default:
			return locales.SettingsThemeSystem()
		}
	}
	ui.Row().
		Role(ui.RoleButton).
		Focusable().
		Style(s.Of(pillButton, s.Padding(5, 9), s.Radius(16))).
		Material(glassPill).
		OnClick(func() {
			switch m.theme.Peek() {
			case config.ThemeSystem:
				m.SetTheme(config.ThemeLight)
			case config.ThemeLight:
				m.SetTheme(config.ThemeDark)
			default:
				m.SetTheme(config.ThemeSystem)
			}
		}).
		Children(func() {
			ui.DynamicOn(m.theme.Get, func(t string) {
				switch t {
				case config.ThemeLight:
					ui.Icon(icoSun).Style(iconSm)
				case config.ThemeDark:
					ui.Icon(icoMoon).Style(iconSm)
				default:
					ui.Icon(icoAuto).Style(iconSm)
				}
			})
			ui.Text(label).Style(s.FontSize(11))
		})
}

func (m *Model) localeButton() {
	label := func() string {
		if m.locale.Get() == config.LocaleChinese {
			return "EN"
		}
		return "中"
	}
	m.glassBtn(label, nil, s.Of(s.Padding(5, 9), s.Radius(16), s.FontSize(11)), nil, func() {
		if m.locale.Peek() == config.LocaleChinese {
			m.SetLocale(config.LocaleEnglish)
		} else {
			m.SetLocale(config.LocaleChinese)
		}
	}).Label(m.tr(locales.SettingsLanguage))
}

func (m *Model) bannerRow() {
	ui.Row().Style(s.Dynamic(func() s.Attr {
		if m.bannerIsNotice.Get() {
			return noticeBanner
		}
		return errorBanner
	})).Material(glassCardStatic).Children(func() {
		ui.Text(m.lastError).Style(s.Grow(1))
		ui.Row().
			Role(ui.RoleButton).
			Focusable().
			Label(m.tr(locales.DialogDismiss)).
			Style(s.Of(s.Padding(4), s.Radius(10), s.Cursor(s.CursorPointer), s.Hover(s.Background(chipHover)))).
			OnClick(func() {
				m.lastError.Set("")
				m.bannerIsNotice.Set(false)
			}).
			Children(func() {
				ui.Icon(icoClose).Style(iconSm)
			})
	})
}

// statusDotColor returns the indicator color for the current connection state.
func (m *Model) statusDotColor() s.Color {
	switch m.conn.Get() {
	case ConnConnected:
		return dotActive
	case ConnConnecting, ConnReconnect, ConnTakeover:
		return dotWarn
	default:
		return dotIdle
	}
}

// telemetryStrip renders the top Liquid Glass status pill (status dot + peer
// on the left, live RTT / packet loss / bitrate on the right).
func (m *Model) telemetryStrip() {
	ui.Row().Style(telemetryPill).Material(glassCardStatic).Children(func() {
		ui.Row().Style(s.Of(s.Direction(s.Horizontal), s.Align(s.Center), s.Gap(8))).Children(func() {
			ui.Box().Style(statusDot, s.Background(m.statusDotColor))
			ui.Text(func() string {
				_ = m.locale.Get()
				st := stateLabel(m.conn.Get())
				if peer := m.peerName.Get(); peer != "" {
					return st + " · " + peer
				}
				return st
			}).Style(value)
		})
		ui.Text(func() string {
			if m.conn.Get() == ConnIdle {
				return ""
			}
			return formatTelemetry(m.rttMS.Get(), m.lossPct.Get(), m.bitrate.Get())
		}).Style(s.Of(monoText, s.TextColor(s.Palette.TextMuted)))
	})
}

// statusRow shows the role badge, status dot, and peer name / connection state.
func (m *Model) statusRow() {
	ui.Row().Style(s.Of(s.Direction(s.Horizontal), s.Align(s.Center), s.Gap(6))).Children(func() {
		ui.Text(func() string {
			_ = m.locale.Get()
			return roleLabel(m.role.Get())
		}).Style(pillChip)
		ui.Box().Style(statusDot, s.Background(m.statusDotColor))
		ui.Text(func() string {
			_ = m.locale.Get()
			if peer := m.peerName.Get(); peer != "" {
				return peer
			}
			return stateLabel(m.conn.Get())
		}).Style(value)
	})
}

// levelMeter draws the 30fps percentage-width gradient level bar without
// remaking nodes (keeps TestRenderBudgetOfTheLevelTicker strictly zero-node).
func (m *Model) levelMeter(extra s.Attr) {
	ui.Row().Style(s.Of(meterTrack, extra)).Children(func() {
		ui.Box().Style(
			s.Height(s.Fill),
			s.Radius(5),
			gradMeter,
			s.Opacity(func() float64 {
				if m.muted.Get() {
					return 0.28
				}
				return 1.0
			}),
			s.Width(func() s.Length {
				return s.Percent(float32(m.levelPeak.Get() * 100))
			}),
		)
	})
}

// ---------------------------------------------------------------------------
// Sender page

func (m *Model) senderPage() {
	ui.Column().Style(s.Of(s.Width(s.Fill), s.Direction(s.Vertical), s.Gap(SectionGap))).Children(func() {
		m.telemetryStrip()
		m.microphoneSection()
		m.senderConnectionSection()
		m.senderActionBar()
	})
}

func (m *Model) microphoneSection() {
	ui.Column().Style(card).Material(glassCard).Children(func() {
		ui.Row().Style(rowAligned).Children(func() {
			ui.Text(m.tr(locales.SenderAudioCard)).Style(sectionTitle)
			ui.Text(m.tr(locales.SenderMicrophone)).Style(tinyText)
		})

		names := func() []string {
			_ = m.locale.Get()
			devs := m.devices.Get()
			if len(devs) == 0 {
				return []string{locales.SenderNoDevices()}
			}
			out := make([]string, len(devs))
			for i, d := range devs {
				out[i] = d.Name
			}
			return out
		}
		ui.Row().Style(row).Children(func() {
			ui.Icon(icoMic).Style(s.Of(iconSm, s.TextColor(s.Palette.TextMuted)))
			ui.Select(m.deviceName, names).
				Label(m.tr(locales.SenderMicrophone)).
				Style(grow).
				OnChange(func() {
					name := m.deviceName.Peek()
					for _, d := range m.devices.Peek() {
						if d.Name == name {
							m.deviceID.Set(d.ID)
							m.persist()
							return
						}
					}
				})
			m.glassBtn(m.tr(locales.SenderRefreshDevices), icoRefresh, s.Padding(6, 10), nil, m.RefreshDevices)
		})

		// Live glowing emerald-to-mint level bar + tabular dBFS readout.
		ui.Row().Style(row).Children(func() {
			m.levelMeter(grow)
			ui.Text(func() string { return formatDB(m.levelDB.Get()) }).
				Style(s.Of(monoText, s.TextColor(s.Palette.TextMuted), s.MinWidth(56)))
		})

		ui.Row().Style(row).Children(func() {
			ui.Text(m.tr(locales.SenderGain)).Style(fieldLabel)
			ui.Slider(m.gain, 0, 200).
				Label(m.tr(locales.SenderGain)).
				Style(grow).
				OnChange(func() {
					if m.backend != nil {
						m.backend.SetGain(m.gain.Peek() / 100)
					}
					m.persist()
				})
			ui.Text(func() string { return fmt.Sprintf("%.0f%%", m.gain.Get()) }).
				Style(s.Of(monoText, s.TextColor(s.Palette.TextMuted), s.MinWidth(40)))
		})

		m.toggleRow(
			m.rnnoise,
			locales.SenderRNNoise,
			func() bool { return !m.rnnoiseUsable.Get() },
			func() {
				if m.backend != nil {
					m.backend.SetRNNoise(m.rnnoise.Peek())
				}
				m.persist()
			},
			nil,
		)
		ui.Show(func() bool { return !m.rnnoiseUsable.Get() && m.rnnoiseReason.Get() != "" }, func() {
			ui.Text(func() string {
				_ = m.locale.Get()
				return locales.SenderRNNoiseUnavailable(m.rnnoiseReason.Get())
			}).Style(tinyText)
		})

		m.toggleRow(
			m.vad,
			locales.SenderVAD,
			nil,
			func() {
				if m.backend != nil {
					m.backend.SetVAD(m.vad.Peek())
				}
				m.persist()
			},
			func() {
				ui.Text(func() string {
					kbps := m.opusBitrate.Get() / 1000
					if kbps <= 0 {
						kbps = 48
					}
					if m.opusDTX.Get() {
						return fmt.Sprintf("Opus %d kbps · DTX", kbps)
					}
					return fmt.Sprintf("Opus %d kbps", kbps)
				}).Style(pillChip)
			},
		)
	})
}

func (m *Model) senderConnectionSection() {
	ui.Column().Style(card).Material(glassCard).Children(func() {
		ui.Text(m.tr(locales.SenderTargetCard)).Style(sectionTitle)
		ui.Row().Style(s.Of(s.Width(s.Fill), s.Justify(s.Center))).Children(func() {
			m.pillSegmented(
				m.mode,
				[]func() string{locales.SenderModeLAN, locales.SenderModeRelay, locales.SenderModeOffline},
				func() { m.persist() },
			)
		})

		ui.Show(func() bool { return m.mode.Get() == ModeLAN }, func() {
			ui.Column().Style(s.Of(s.Gap(8), s.Width(s.Fill))).Children(func() {
				m.discoveredPeers()
				ui.Row().Style(row).Children(func() {
					ui.Text(m.tr(locales.SenderAddress)).Style(fieldLabel)
					ui.TextInput(m.address).
						Placeholder(m.tr(locales.SenderAddressPlaceholder)).
						Label(m.tr(locales.SenderAddress)).
						Style(glassInputStyle(grow))
				})
				m.pinField()
			})
		})
		ui.Show(func() bool { return m.mode.Get() == ModeRelay }, func() {
			ui.Column().Style(s.Of(s.Gap(8), s.Width(s.Fill))).Children(func() {
				ui.Row().Style(row).Children(func() {
					ui.Text(m.tr(locales.SenderRoom)).Style(fieldLabel)
					ui.TextInput(m.senderRoom).
						Label(m.tr(locales.SenderRoom)).
						Style(glassInputStyle(grow)).
						OnChange(m.persist)
				})
				m.pinField()
			})
		})
		ui.Show(func() bool { return m.mode.Get() == ModeOffline }, func() {
			ui.Column().Style(s.Of(s.Gap(8), s.Width(s.Fill))).Children(func() {
				ui.Row().Style(row).Children(func() {
					m.glassBtn(m.tr(locales.ReceiverOfflineGenerate), nil, s.Of(), nil, m.CreateOfflineOffer)
					ui.Show(func() bool { return m.offerCode.Get() != "" }, func() {
						m.glassBtn(func() string {
							_ = m.locale.Get()
							if m.copied.Get() == "offer" {
								return locales.ReceiverCopied()
							}
							return locales.ReceiverCopy()
						}, nil, s.Of(), nil, func() { m.copyText("offer", m.offerCode.Peek()) })
					})
				})
				ui.Show(func() bool { return m.offerCode.Get() != "" }, func() {
					ui.Text(m.offerCode).Style(monoText).Selectable()
				})
				ui.Row().Style(row).Children(func() {
					ui.Text(m.tr(locales.SenderAnswerPaste)).Style(fieldLabel)
					ui.TextInput(m.answer).
						Label(m.tr(locales.SenderAnswerPaste)).
						Style(glassInputStyle(grow))
				})
			})
		})
	})
}

// senderActionBar places equal-width Connect/Disconnect and Mute capsule
// buttons at the bottom of the Sender view.
func (m *Model) senderActionBar() {
	ui.Row().Style(s.Of(row, s.Gap(10))).Children(func() {
		ui.Show(func() bool { return m.conn.Get() == ConnIdle }, func() {
			m.gradientBtn(m.tr(locales.SenderConnect), nil, gradPrimary, grow, nil, m.Connect)
		})
		ui.Show(func() bool { return m.conn.Get() != ConnIdle }, func() {
			m.gradientBtn(m.tr(locales.SenderDisconnect), nil, gradDanger, grow, nil, m.Disconnect)
		})
		m.muteActionButton(grow)
	})
}

func (m *Model) pinField() {
	ui.Row().Style(rowAligned).Children(func() {
		ui.Text(m.tr(locales.SenderPin)).Style(fieldLabel)
		ui.TextInput(m.pin).
			Placeholder(m.tr(locales.SenderPinPlaceholder)).
			Label(m.tr(locales.SenderPin)).
			Style(glassInputStyle(monoText, s.Width(130)))
	})
}

func (m *Model) discoveredPeers() {
	ui.Column().Style(s.Of(s.Gap(6), s.Width(s.Fill))).Children(func() {
		ui.Text(m.tr(locales.SenderDiscovered)).Style(tinyText)
		ui.Show(func() bool { return len(m.lanPeers.Get()) == 0 }, func() {
			ui.Text(m.tr(locales.SenderNoDiscovered)).Style(mutedText)
		})
		ui.For(m.lanPeers, func(p DiscoveredPeer) string { return p.Key }, func(p DiscoveredPeer) {
			ui.Row().
				Role(ui.RoleButton).
				Focusable().
				Material(glassPill).
				Style(peerCard, s.Dynamic(func() s.Attr {
					if m.address.Get() == p.Addr {
						return s.BorderColor(peerBorder)
					}
					return s.BorderColor(peerIdleEdge)
				})).
				OnClick(func() {
					m.address.Set(p.Addr)
					m.persist()
				}).
				Children(func() {
					ui.Row().Style(s.Of(s.Direction(s.Horizontal), s.Align(s.Center), s.Gap(8))).Children(func() {
						ui.Icon(icoLaptop).Style(s.Of(iconSm, s.TextColor(s.Palette.TextMuted)))
						ui.Column().Style(s.Gap(1)).Children(func() {
							ui.Text(p.Name).Style(value)
							ui.Text(p.Addr).Style(tinyText)
						})
					})
					ui.Icon(icoLock).Style(s.Of(iconSm, s.TextColor(dotActive)))
				})
		})
	})
}

// ---------------------------------------------------------------------------
// Receiver page

func (m *Model) receiverPage() {
	ui.Column().Style(s.Of(s.Width(s.Fill), s.Direction(s.Vertical), s.Gap(SectionGap))).Children(func() {
		m.driverSection()
		m.roomSection()
		m.receiverSwitches()
		m.offlineSection()
	})
}

func (m *Model) driverSection() {
	ui.Column().Style(card).Material(glassCard).Children(func() {
		ui.Row().Style(rowAligned).Children(func() {
			ui.Row().Style(s.Of(s.Direction(s.Horizontal), s.Align(s.Center), s.Gap(8))).Children(func() {
				ui.Show(func() bool { return m.driver.Get().Installed }, func() {
					ui.Icon(icoCheck).Style(s.Of(iconSm, s.TextColor(dotActive)))
				})
				ui.Show(func() bool { return !m.driver.Get().Installed }, func() {
					ui.Box().Style(statusDot, s.Background(dotWarn))
				})
				ui.Text(func() string {
					_ = m.locale.Get()
					d := m.driver.Get()
					if d.Installed {
						name := d.DriverName
						if name == "" {
							name = locales.ReceiverDriver()
						}
						return name + " · " + locales.ReceiverDriverReady(fmt.Sprintf("%.1f", d.SampleRateHz/1000))
					}
					return locales.ReceiverDriver() + " · " + locales.ReceiverDriverMissing()
				}).Style(s.Dynamic(func() s.Attr {
					if m.driver.Get().Installed {
						return s.Of(value, s.TextColor(s.Palette.Success))
					}
					return s.Of(value, s.TextColor(s.Palette.Warning))
				}))
			})
			ui.Show(func() bool { return m.driver.Get().Installed }, func() {
				ui.Text(func() string {
					rate := m.driver.Get().SampleRateHz
					if rate <= 0 {
						rate = 48000
					}
					return fmt.Sprintf("%.0f kHz · 2ch", rate/1000)
				}).Style(pillChip)
			})
		})
		ui.Show(func() bool { return !m.driver.Get().Installed }, func() {
			ui.Show(func() bool { return m.driver.Get().Problem != "" }, func() {
				ui.Text(func() string { return m.driver.Get().Problem }).Style(tinyText)
			})
			ui.Row().Style(s.Of(row, s.Wrap(true))).Children(func() {
				ui.Show(func() bool { return m.driver.Get().CanAutoInstall }, func() {
					m.gradientBtn(
						func() string {
							_ = m.locale.Get()
							if m.driverBusy.Get() {
								return locales.ReceiverDriverInstalling()
							}
							return locales.ReceiverDriverInstall()
						},
						nil,
						gradPrimary,
						s.Of(s.Height(30), s.Padding(0, 14), s.Radius(15)),
						func() bool { return m.driverBusy.Get() },
						m.InstallDriver,
					)
				})
				ui.Show(func() bool { return !m.driver.Get().CanAutoInstall }, func() {
					m.glassBtn(m.tr(locales.ReceiverDriverDownload), nil, s.Of(), nil, m.OpenDriverDownloads)
					m.glassBtn(
						m.tr(locales.ReceiverDriverChoose),
						nil,
						s.Of(),
						func() bool { return m.driverBusy.Get() },
						m.ChooseDriverInstaller,
					)
				})
				m.glassBtn(m.tr(locales.ReceiverDriverRecheck), icoRefresh, s.Of(), nil, m.RefreshDriver)
			})
		})
	})
}

func (m *Model) roomSection() {
	ui.Column().Style(card).Material(glassCard).Children(func() {
		ui.Text(m.tr(locales.ReceiverRoomCard)).Style(sectionTitle)
		ui.Row().Style(row).Children(func() {
			ui.Text(m.tr(locales.ReceiverRoom)).Style(fieldLabel)
			ui.TextInput(m.room).
				Label(m.tr(locales.ReceiverRoom)).
				Style(glassInputStyle(grow)).
				OnChange(m.persist)
			m.glassBtn(func() string {
				_ = m.locale.Get()
				if m.copied.Get() == "room" {
					return locales.ReceiverCopied()
				}
				return locales.ReceiverCopy()
			}, nil, s.Of(), nil, func() { m.copyText("room", m.room.Peek()) })
		})
		ui.Row().Style(rowAligned).Children(func() {
			ui.Row().Style(s.Of(s.Direction(s.Horizontal), s.Align(s.Center), s.Gap(10))).Children(func() {
				ui.Text(m.tr(locales.ReceiverPin)).Style(fieldLabel)
				ui.Text(func() string { return formatPin(m.pin.Get()) }).Style(pinHero)
			})
			ui.Row().Style(s.Of(s.Direction(s.Horizontal), s.Align(s.Center), s.Gap(6))).Children(func() {
				m.glassBtn(func() string {
					_ = m.locale.Get()
					if m.copied.Get() == "pin" {
						return locales.ReceiverCopied()
					}
					return locales.ReceiverCopy()
				}, nil, s.Of(), nil, func() { m.copyText("pin", m.pin.Peek()) })
				m.glassBtn(m.tr(locales.ReceiverNewPin), nil, s.Of(), nil, m.NewPin)
			})
		})
		ui.Text(func() string {
			_ = m.locale.Get()
			if addr := m.listenAddr.Get(); addr != "" {
				return locales.ReceiverListenAddress(addr)
			}
			return locales.ReceiverNotListening()
		}).Style(tinyText)

		// Prominent full-width blue-to-emerald gradient capsule CTA.
		ui.Show(func() bool { return m.conn.Get() == ConnIdle }, func() {
			m.gradientBtn(m.tr(locales.ReceiverStartListening), nil, gradListening, s.Width(s.Fill), nil, m.StartListening)
		})
		ui.Show(func() bool { return m.conn.Get() != ConnIdle }, func() {
			m.gradientBtn(m.tr(locales.ReceiverStopListening), nil, gradListening, s.Width(s.Fill), nil, m.Disconnect)
		})
	})
}

func (m *Model) receiverSwitches() {
	ui.Column().Style(card).Material(glassCard).Children(func() {
		ui.Text(m.tr(locales.ReceiverRoutingCard)).Style(sectionTitle)
		m.toggleRow(
			m.autoSwitchMic,
			locales.ReceiverAutoSwitchMic,
			nil,
			func() {
				if m.backend != nil {
					m.backend.SetAutoSwitchMic(m.autoSwitchMic.Peek())
				}
				m.persist()
			},
			nil,
		)
		m.toggleRow(
			m.monitor,
			locales.ReceiverMonitor,
			func() bool {
				return m.conn.Get() != ConnConnected && m.conn.Get() != ConnReconnect
			},
			func() { m.SetMonitorEnabled(m.monitor.Peek()) },
			nil,
		)
		ui.Show(func() bool { return m.monitor.Get() }, func() {
			ui.Row().Style(row).Children(func() {
				ui.Text(m.tr(locales.ReceiverMonitorVolume)).Style(fieldLabel)
				ui.Slider(m.monitorVolume, 0, 100).
					Label(m.tr(locales.ReceiverMonitorVolume)).
					Style(grow).
					OnChange(func() {
						if m.backend != nil {
							m.backend.SetMonitor(true, m.monitorVolume.Peek()/100)
						}
						m.persist()
					})
				ui.Text(func() string { return fmt.Sprintf("%.0f%%", m.monitorVolume.Get()) }).
					Style(s.Of(monoText, s.TextColor(s.Palette.TextMuted), s.MinWidth(40)))
			})
		})
	})
}

func (m *Model) offlineSection() {
	ui.Column().Style(card).Material(glassCard).Children(func() {
		ui.Row().Style(rowAligned).Children(func() {
			ui.Text(m.tr(locales.ReceiverConnectedPeer)).Style(sectionTitle)
			ui.Show(func() bool { return m.conn.Get() != ConnIdle }, func() {
				m.glassBtn(m.tr(locales.ReceiverDisconnect), nil, s.Padding(4, 10), nil, m.Disconnect)
			})
		})
		ui.Show(func() bool { return m.peerName.Get() == "" }, func() {
			ui.Text(m.tr(locales.ReceiverNoPeer)).Style(mutedText)
		})
		ui.Show(func() bool { return m.peerName.Get() != "" }, func() {
			ui.Column().Style(s.Of(s.Gap(6), s.Width(s.Fill))).Children(func() {
				ui.Row().Style(rowAligned).Children(func() {
					ui.Row().Style(s.Of(s.Direction(s.Horizontal), s.Align(s.Center), s.Gap(6))).Children(func() {
						ui.Box().Style(statusDot, s.Background(m.statusDotColor))
						ui.Text(m.peerName).Style(value)
					})
					ui.Text(func() string {
						return formatTelemetry(m.rttMS.Get(), m.lossPct.Get(), m.bitrate.Get())
					}).Style(s.Of(monoText, s.TextColor(s.Palette.TextMuted)))
				})
				m.levelMeter(s.Width(s.Fill))
			})
		})
		ui.Divider()
		ui.Row().Style(row).Children(func() {
			ui.TextInput(m.offerCode).
				Placeholder(m.tr(locales.ReceiverOfflineAccept)).
				Label(m.tr(locales.ReceiverOfflineAccept)).
				Style(glassInputStyle(grow))
			m.glassBtn(m.tr(locales.ReceiverOfflineGenerate), nil, s.Of(), nil, m.AcceptOfflineOffer)
			ui.Show(func() bool { return m.answer.Get() != "" }, func() {
				m.glassBtn(func() string {
					_ = m.locale.Get()
					if m.copied.Get() == "answer" {
						return locales.ReceiverCopied()
					}
					return locales.ReceiverCopy()
				}, nil, s.Of(), nil, func() { m.copyText("answer", m.answer.Peek()) })
			})
		})
		ui.Show(func() bool { return m.answer.Get() != "" }, func() {
			ui.Text(m.tr(locales.ReceiverOfflineAnswer)).Style(tinyText)
			ui.Text(m.answer).Style(monoText).Selectable()
		})
	})
}

// ---------------------------------------------------------------------------
// Settings page

func (m *Model) settingsPage() {
	ui.Column().Style(s.Of(s.Width(s.Fill), s.Direction(s.Vertical), s.Gap(SectionGap))).Children(func() {
		ui.Column().Style(card).Material(glassCard).Children(func() {
			ui.Row().Style(row).Children(func() {
				ui.Text(m.tr(locales.SettingsHotkey)).Style(fieldLabel)
				ui.ShortcutRecorder(m.hotkey).
					Label(locales.SettingsHotkey()).
					Style(grow).
					OnChange(func() {
						m.SetHotkey(m.hotkey.Peek())
					})
				m.glassBtn(m.tr(locales.SettingsHotkeyClear), nil, s.Of(), nil, m.ClearHotkey)
			})
			m.toggleRow(m.launchAtLogin, locales.SettingsLaunchAtLogin, nil, func() {
				if m.OnLaunchAtLoginChanged != nil {
					m.OnLaunchAtLoginChanged(m.launchAtLogin.Peek())
				}
				m.persist()
			}, nil)
			m.toggleRow(m.startMinimized, locales.SettingsStartMinimized, nil, m.persist, nil)
			m.toggleRow(m.autoReconnect, locales.SettingsAutoReconnect, nil, m.persist, nil)
		})

		ui.Column().Style(card).Material(glassCard).Children(func() {
			ui.Text(m.tr(locales.SettingsRelay)).Style(sectionTitle)
			ui.TextInput(m.relayURL).
				Placeholder("wss://relay.example.com").
				Label(m.tr(locales.SettingsRelayURL)).
				Style(glassInputStyle(s.Width(s.Fill))).
				OnChange(m.persist)
			ui.TextInput(m.relayToken).
				Password(true).
				Placeholder(m.tr(locales.SettingsRelayToken)).
				Label(m.tr(locales.SettingsRelayToken)).
				Style(glassInputStyle(s.Width(s.Fill))).
				OnChange(m.persist)
			ui.TextInput(m.stunServers).
				Placeholder(m.tr(locales.SettingsSTUN)).
				Label(m.tr(locales.SettingsSTUN)).
				Style(glassInputStyle(s.Width(s.Fill))).
				OnChange(m.persist)
			ui.Row().Style(row).Children(func() {
				ui.TextInput(m.turnURL).
					Placeholder(m.tr(locales.SettingsTURN)).
					Label(m.tr(locales.SettingsTURN)).
					Style(glassInputStyle(grow)).
					OnChange(m.persist)
				ui.TextInput(m.turnUser).
					Placeholder(m.tr(locales.SettingsTURNUser)).
					Label(m.tr(locales.SettingsTURNUser)).
					Style(glassInputStyle(grow)).
					OnChange(m.persist)
			})
			ui.TextInput(m.turnPass).
				Password(true).
				Placeholder(m.tr(locales.SettingsTURNPass)).
				Label(m.tr(locales.SettingsTURNPass)).
				Style(glassInputStyle(s.Width(s.Fill))).
				OnChange(m.persist)
		})
	})
}

// ---------------------------------------------------------------------------
// Dialogs

func (m *Model) takeoverDialog() {
	ui.Dialog(m.takeoverOpen, func(panel ui.Element) {
		panel.Label(locales.TakeoverTitle())
		m.startTakeoverCountdown()
		ui.Column().Style(s.Of(s.Gap(12), s.Width(s.Fill), s.Padding(8), s.Align(s.Center))).Children(func() {
			ui.Row().Style(s.Of(s.Width(44), s.Height(44), s.Radius(22), s.Align(s.Center), s.Justify(s.Center)), gradAmberIcon).Children(func() {
				ui.Icon(icoWave).Style(s.Of(s.Width(22), s.Height(22), s.TextColor(s.RGB(255, 255, 255))))
			})
			ui.Text(m.tr(locales.TakeoverTitle)).Style(title)
			ui.Text(func() string {
				_ = m.locale.Get()
				p := m.takeover.Get()
				if p == nil {
					return ""
				}
				return locales.TakeoverBody(p.SenderName, p.Source)
			}).Style(mutedText)
			ui.Row().Style(row).Children(func() {
				ui.ProgressBar(func() float64 {
					return clamp(float64(m.takeoverLeft.Get())/float64(TakeoverSeconds), 0, 1)
				}).Style(s.Of(grow, s.Height(6), s.Radius(3)))
				ui.Text(func() string {
					_ = m.locale.Get()
					return locales.TakeoverCountdown(m.takeoverLeft.Get())
				}).Style(s.Of(monoText, s.TextColor(s.Palette.TextMuted)))
			})
			ui.Row().Style(s.Of(row, s.Gap(10))).Children(func() {
				m.glassBtn(m.tr(locales.TakeoverDeny), nil, s.Of(grow, s.Height(36), s.Radius(18)), nil, func() { m.AnswerTakeover(false) })
				m.gradientBtn(m.tr(locales.TakeoverAllow), nil, gradPrimary, s.Of(grow, s.Height(36), s.Radius(18)), nil, func() { m.AnswerTakeover(true) })
			})
		})
	})
}

// startTakeoverCountdown ticks one second at a time while the dialog shows and
// denies the request when it reaches zero, as Spec 05 §4.3 asks.
func (m *Model) startTakeoverCountdown() {
	c := ui.Current()
	ui.Effect(func() {
		if !m.takeoverOpen.Get() {
			return
		}
		remaining := m.takeoverLeft.Get()
		if remaining <= 0 {
			c.Post(func() { m.AnswerTakeover(false) })
			return
		}
		cancelled := false
		ui.OnCleanup(func() { cancelled = true })
		c.After(timeSecond, func() {
			if !cancelled && m.takeoverOpen.Peek() {
				m.takeoverLeft.Set(m.takeoverLeft.Peek() - 1)
			}
		})
	})
}

const timeSecond = 1e9

func (m *Model) monitorWarningDialog() {
	ui.AlertDialog(m.monitorWarnOpen,
		locales.MonitorWarningTitle(), locales.MonitorWarningBody(),
		ui.AlertButton{Label: locales.MonitorWarningCancel(), OnClick: m.CancelMonitor},
		ui.AlertButton{Label: locales.MonitorWarningConfirm(), OnClick: m.ConfirmMonitor},
	)
}

// muteActionButton draws the prominent Liquid Glass Mute/Unmute capsule used by
// both the sender bottom bar and the tray popover, shifting to coral-red when muted.
func (m *Model) muteActionButton(size s.Attr) {
	label := func() string {
		_ = m.locale.Get()
		if m.muted.Get() {
			return locales.TrayUnmute()
		}
		return locales.TrayMute()
	}
	ui.Row().
		Role(ui.RoleButton).
		Focusable().
		Style(s.Of(heroPillButton, size), s.Dynamic(func() s.Attr {
			if m.muted.Get() {
				return s.Of(gradDanger, s.TextColor(s.RGB(255, 255, 255)), s.Shadow(s.BoxShadow{Y: 3, Blur: 12, Color: cardShadow}))
			}
			return s.TextColor(s.Palette.Text)
		})).
		Material(glassPill).
		OnClick(m.ToggleMute).
		Children(func() {
			ui.Icon(icoMicOff).Style(iconSm)
			ui.Text(label)
			ui.Show(func() bool { return m.hotkey.Get().Accelerator() != "" }, func() {
				ui.Text(func() string {
					return formatShortcutGlyph(m.hotkey.Get().Accelerator())
				}).Style(keycapChip, s.Dynamic(func() s.Attr {
					if m.muted.Get() {
						return s.Of(s.Background(s.RGBA(255, 255, 255, 0.2)), s.TextColor(s.RGB(255, 255, 255)))
					}
					return s.TextColor(s.Palette.TextMuted)
				}))
			})
		})
}

// TrayView is the compact Liquid Glass card under the menu bar icon (Spec 05 §4.1).
func (m *Model) TrayView() {
	m.CaptureTrayContext()
	c := ui.Current()
	vibrant := m.enableVibrancyRoot(c)

	ui.Column().Style(trayRoot, s.Dynamic(func() s.Attr {
		// On macOS, FlyoutOptions{Popover: true} already renders native Liquid
		// Glass popover chrome; only paint our fallback gradient when vibrancy
		// is unavailable so we never double-box the popover.
		if vibrant.Get() {
			return s.Background(s.Transparent)
		}
		return gradWindowSolid
	})).Children(func() {
		// Top status row: role badge + dot + peer name | latency & loss.
		ui.Row().Style(rowAligned).Children(func() {
			m.statusRow()
			ui.Text(func() string {
				if m.conn.Get() == ConnIdle {
					return ""
				}
				return formatLevel(m.rttMS.Get(), m.lossPct.Get())
			}).Style(s.Of(monoText, s.TextColor(s.Palette.TextMuted)))
		})

		ui.Divider()

		// Live audio level strip + compact dBFS & bitrate readout.
		ui.Row().Style(row).Children(func() {
			m.levelMeter(grow)
			ui.Text(func() string {
				if kb := m.bitrate.Get(); kb > 0 {
					return fmt.Sprintf("%s · %dk", formatDB(m.levelDB.Get()), kb)
				}
				return formatDB(m.levelDB.Get())
			}).Style(s.Of(monoText, s.TextColor(s.Palette.TextMuted)))
		})

		// Full-width hero Mute/Unmute pill button.
		m.muteActionButton(s.Width(s.Fill))

		// Bottom utility bar: Connect/Disconnect | Open VMic | Quit.
		ui.Row().Style(s.Of(row, s.Gap(8))).Children(func() {
			ui.Show(func() bool { return m.conn.Get() == ConnIdle }, func() {
				m.glassBtn(m.tr(locales.TrayConnect), nil, s.Of(grow, s.Height(34), s.Radius(14)), nil, func() {
					m.SelectPage(PageSender)
					m.RaiseWindow()
				})
			})
			ui.Show(func() bool { return m.conn.Get() != ConnIdle }, func() {
				m.glassBtn(m.tr(locales.TrayDisconnect), nil, s.Of(grow, s.Height(34), s.Radius(14)), nil, m.Disconnect)
			})
			m.glassBtn(m.tr(locales.TrayOpenWindow), nil, s.Of(grow, s.Height(34), s.Radius(14)), nil, m.RaiseWindow)
			m.glassBtn(m.tr(locales.TrayQuitShort), icoPower, s.Of(s.Height(34), s.Radius(14), s.Padding(0, 11)), nil, m.Quit).
				Label(m.tr(locales.TrayQuit))
		})
	})
}
