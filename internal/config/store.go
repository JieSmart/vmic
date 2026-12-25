// Package config persists VMic's user settings and the crash-recovery marker
// that remembers the microphone VMic took over.
//
// Everything here is boundary code: files on disk that another build of the
// app, an older version, or the user's text editor may have written. It
// validates once on load and hands the rest of the app a plain struct.
package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// FileName is the settings file inside PathUserData.
const FileName = "config.json"

// RestoreFileName is the marker written while VMic owns the system default
// input device, so a crash does not leave the user's microphone switched.
const RestoreFileName = "restore_input.json"

// Roles.
const (
	RoleSender   = "sender"
	RoleReceiver = "receiver"
)

// Theme and locale values understood by the UI.
const (
	ThemeSystem = "system"
	ThemeLight  = "light"
	ThemeDark   = "dark"

	LocaleChinese = "zh-CN"
	LocaleEnglish = "en-US"
)

// Target modes of the sender: what it connects to.
const (
	TargetLAN     = "lan"
	TargetRelay   = "relay"
	TargetOffline = "offline"
)

// Defaults. Kept in one place so Store and the UI agree.
const (
	DefaultRoom         = "studio-1"
	DefaultPin          = "482910"
	DefaultOpusBitrate  = 48000
	DefaultGain         = 1.0
	DefaultMonitorLevel = 0.5
	DefaultHotkey       = "CmdOrCtrl+Shift+M"
)

// Sender holds the transmit-side settings.
type Sender struct {
	InputDeviceID  string  `json:"input_device_id"`
	InputGain      float64 `json:"input_gain"`
	RNNoise        bool    `json:"rnnoise"`
	VAD            bool    `json:"vad"`
	OpusBitrateBPS int     `json:"opus_bitrate_bps"`
	OpusDTX        bool    `json:"opus_dtx"`
	LastTargetMode string  `json:"last_target_mode"`
	LastTargetAddr string  `json:"last_target_addr"`
	LastRoom       string  `json:"last_room"`
}

// Receiver holds the receive-side settings.
type Receiver struct {
	Room                 string  `json:"room"`
	Pin                  string  `json:"pin"`
	AutoSwitchDefaultMic bool    `json:"auto_switch_default_mic"`
	MonitorVolume        float64 `json:"monitor_volume"`
	MonitorWarningAcked  bool    `json:"monitor_warning_acked"`
}

// Network holds relay, STUN and TURN overrides.
type Network struct {
	RelayURL       string   `json:"relay_url"`
	RelayToken     string   `json:"relay_token"`
	CustomSTUNURLs []string `json:"custom_stun_urls"`
	CustomTURNURL  string   `json:"custom_turn_url"`
	CustomTURNUser string   `json:"custom_turn_user"`
	CustomTURNPass string   `json:"custom_turn_pass"`
}

// Config is the whole settings file. Its JSON shape is specified by
// docs/specs/05-ui-ux-and-i18n.md §5.
type Config struct {
	Version              int      `json:"version"`
	ClientInstanceID     string   `json:"client_instance_id"`
	Configured           bool     `json:"configured,omitempty"`
	Role                 string   `json:"role"`
	Theme                string   `json:"theme"`
	Locale               string   `json:"locale"`
	LaunchAtLogin        bool     `json:"launch_at_login"`
	StartMinimizedToTray bool     `json:"start_minimized_to_tray"`
	GlobalMuteHotkey     string   `json:"global_mute_hotkey"`
	AutoReconnect        bool     `json:"auto_reconnect"`
	Sender               Sender   `json:"sender"`
	Receiver             Receiver `json:"receiver"`
	Network              Network  `json:"network"`
}

// ShouldStartInTray reports whether launch should stay strictly in the menu
// bar (no Dock icon, main window hidden): only once the user has configured
// VMic at least once and kept StartMinimizedToTray enabled.
func (c Config) ShouldStartInTray() bool {
	return c.Configured && c.StartMinimizedToTray
}

// CurrentVersion is the schema version this build writes.
const CurrentVersion = 1

// Default returns the settings of a first launch.
func Default() *Config {
	return &Config{
		Version:              CurrentVersion,
		ClientInstanceID:     NewInstanceID(),
		Role:                 RoleReceiver,
		Theme:                ThemeSystem,
		Locale:               LocaleChinese,
		LaunchAtLogin:        false,
		StartMinimizedToTray: true,
		GlobalMuteHotkey:     DefaultHotkey,
		AutoReconnect:        true,
		Sender: Sender{
			InputDeviceID:  "",
			InputGain:      DefaultGain,
			RNNoise:        true,
			VAD:            false,
			OpusBitrateBPS: DefaultOpusBitrate,
			OpusDTX:        true,
			LastTargetMode: TargetLAN,
			LastTargetAddr: "",
			LastRoom:       "",
		},
		Receiver: Receiver{
			Room:                 DefaultRoom,
			Pin:                  DefaultPin,
			AutoSwitchDefaultMic: true,
			MonitorVolume:        DefaultMonitorLevel,
			MonitorWarningAcked:  false,
		},
		Network: Network{
			RelayURL:       "",
			RelayToken:     "",
			CustomSTUNURLs: []string{"stun:stun.l.google.com:19302"},
			CustomTURNURL:  "",
			CustomTURNUser: "",
			CustomTURNPass: "",
		},
	}
}

// RestoreInput is the crash-recovery marker for the default input device.
type RestoreInput struct {
	// PreviousUID is the persistent CoreAudio device UID (macOS) or endpoint
	// ID (Windows) that was the default before VMic switched it.
	PreviousUID string `json:"previous_uid"`
	// PreviousName is shown to the user when the device is gone.
	PreviousName string `json:"previous_name"`
	// SwitchedAt is when VMic took over, for diagnostics.
	SwitchedAt time.Time `json:"switched_at"`
}

// Validate repairs values a hand-edited or older file left out of range, and
// reports whether anything changed so the caller can persist the fix.
func (c *Config) Validate() bool {
	fixed := false
	fixStr := func(p *string, allowed []string, def string) {
		for _, a := range allowed {
			if *p == a {
				return
			}
		}
		*p = def
		fixed = true
	}
	fixStr(&c.Role, []string{RoleSender, RoleReceiver}, RoleReceiver)
	fixStr(&c.Theme, []string{ThemeSystem, ThemeLight, ThemeDark}, ThemeSystem)
	fixStr(&c.Locale, []string{LocaleChinese, LocaleEnglish}, LocaleChinese)
	fixStr(&c.Sender.LastTargetMode, []string{TargetLAN, TargetRelay, TargetOffline}, TargetLAN)

	if c.Version != CurrentVersion {
		c.Version = CurrentVersion
		fixed = true
	}
	if c.ClientInstanceID == "" {
		c.ClientInstanceID = NewInstanceID()
		fixed = true
	}
	if c.GlobalMuteHotkey == "" {
		c.GlobalMuteHotkey = DefaultHotkey
		fixed = true
	}
	if c.Sender.InputGain < 0 || c.Sender.InputGain > 2 {
		c.Sender.InputGain = DefaultGain
		fixed = true
	}
	if c.Sender.OpusBitrateBPS < 32000 || c.Sender.OpusBitrateBPS > 64000 {
		c.Sender.OpusBitrateBPS = DefaultOpusBitrate
		fixed = true
	}
	if c.Receiver.Room == "" {
		c.Receiver.Room = DefaultRoom
		fixed = true
	}
	if !validPin(c.Receiver.Pin) {
		c.Receiver.Pin = DefaultPin
		fixed = true
	}
	if c.Receiver.MonitorVolume < 0 || c.Receiver.MonitorVolume > 1 {
		c.Receiver.MonitorVolume = DefaultMonitorLevel
		fixed = true
	}
	if c.Network.CustomSTUNURLs == nil {
		c.Network.CustomSTUNURLs = []string{"stun:stun.l.google.com:19302"}
		fixed = true
	}
	return fixed
}

func validPin(pin string) bool {
	if len(pin) != 6 {
		return false
	}
	for _, r := range pin {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// Store is a loaded settings file that saves itself atomically.
//
// It is safe for concurrent use: the UI writes settings from handlers on the
// main thread while audio and session goroutines only read through Snapshot.
type Store struct {
	mu     sync.RWMutex
	dir    string
	path   string
	cfg    *Config
	broken string // where a corrupt file was moved, if one was
}

// Open loads the settings from dir, creating the directory and a default file
// on first launch. A file that is not valid JSON is moved aside rather than
// discarded, so the user can recover it by hand.
func Open(dir string) (*Store, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("config: create %s: %w", dir, err)
	}
	s := &Store{dir: dir, path: filepath.Join(dir, FileName)}

	data, err := os.ReadFile(s.path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		s.cfg = Default()
		if err := s.saveLocked(); err != nil {
			return nil, err
		}
		return s, nil
	case err != nil:
		return nil, fmt.Errorf("config: read %s: %w", s.path, err)
	}

	cfg := &Config{}
	if err := json.Unmarshal(data, cfg); err != nil {
		// Keep the unreadable file for the user, then start from defaults.
		aside := s.path + ".corrupt-" + time.Now().Format("20060102-150405")
		if renameErr := os.Rename(s.path, aside); renameErr != nil {
			return nil, fmt.Errorf("config: %s is not valid JSON (%v) and could not be moved aside: %w", s.path, err, renameErr)
		}
		s.broken = aside
		s.cfg = Default()
		if err := s.saveLocked(); err != nil {
			return nil, err
		}
		return s, nil
	}

	s.cfg = cfg
	if cfg.Validate() {
		if err := s.saveLocked(); err != nil {
			return nil, err
		}
	}
	return s, nil
}

// BrokenFile is the path a corrupt config was preserved at, or "".
func (s *Store) BrokenFile() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.broken
}

// Dir is the directory the settings live in.
func (s *Store) Dir() string { return s.dir }

// Path is the settings file.
func (s *Store) Path() string { return s.path }

// Snapshot returns a deep copy safe to read from any goroutine.
func (s *Store) Snapshot() Config {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.cfg.clone()
}

// Update applies fn to the settings under the store's lock and saves them.
// fn must not block; it exists so a group of fields changes together.
func (s *Store) Update(fn func(*Config)) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	fn(s.cfg)
	s.cfg.Validate()
	return s.saveLocked()
}

func (c *Config) clone() Config {
	out := *c
	out.Network.CustomSTUNURLs = append([]string(nil), c.Network.CustomSTUNURLs...)
	return out
}

// saveLocked writes the file so a crash mid-write leaves either the old file
// or the new one, never half of each.
func (s *Store) saveLocked() error {
	data, err := json.MarshalIndent(s.cfg, "", "  ")
	if err != nil {
		return fmt.Errorf("config: encode: %w", err)
	}
	data = append(data, '\n')
	tmp, err := os.CreateTemp(s.dir, FileName+".tmp-*")
	if err != nil {
		return fmt.Errorf("config: create temp file: %w", err)
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName) // no-op once renamed
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return fmt.Errorf("config: write %s: %w", tmpName, err)
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return fmt.Errorf("config: sync %s: %w", tmpName, err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("config: close %s: %w", tmpName, err)
	}
	if err := os.Rename(tmpName, s.path); err != nil {
		return fmt.Errorf("config: replace %s: %w", s.path, err)
	}
	return nil
}

// WriteRestoreInput records the device VMic is about to take over.
func (s *Store) WriteRestoreInput(r RestoreInput) error {
	if r.SwitchedAt.IsZero() {
		r.SwitchedAt = time.Now()
	}
	data, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return fmt.Errorf("config: encode restore marker: %w", err)
	}
	path := filepath.Join(s.dir, RestoreFileName)
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, append(data, '\n'), 0o600); err != nil {
		return fmt.Errorf("config: write restore marker: %w", err)
	}
	if err := os.Rename(tmp, path); err != nil {
		return fmt.Errorf("config: replace restore marker: %w", err)
	}
	return nil
}

// ReadRestoreInput returns the marker left by a previous run, or nil when the
// default input was restored cleanly last time.
func (s *Store) ReadRestoreInput() (*RestoreInput, error) {
	path := filepath.Join(s.dir, RestoreFileName)
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("config: read restore marker: %w", err)
	}
	r := &RestoreInput{}
	if err := json.Unmarshal(data, r); err != nil {
		// An unreadable marker is worse than useless: it would block a fresh
		// takeover. Remove it and let the caller re-adopt the default mic.
		if rmErr := os.Remove(path); rmErr != nil {
			return nil, fmt.Errorf("config: restore marker %s is not valid JSON (%v) and could not be removed: %w", path, err, rmErr)
		}
		return nil, nil
	}
	if strings.TrimSpace(r.PreviousUID) == "" {
		return nil, nil
	}
	return r, nil
}

// ClearRestoreInput deletes the marker after the device is back.
func (s *Store) ClearRestoreInput() error {
	path := filepath.Join(s.dir, RestoreFileName)
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("config: clear restore marker: %w", err)
	}
	return nil
}
