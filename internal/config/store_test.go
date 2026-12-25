package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestFirstLaunchWritesDefaults(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	cfg := s.Snapshot()
	if cfg.Version != CurrentVersion {
		t.Errorf("version %d, want %d", cfg.Version, CurrentVersion)
	}
	if cfg.ClientInstanceID == "" {
		t.Error("no client instance ID")
	}
	if cfg.Receiver.Room != DefaultRoom || cfg.Receiver.Pin != DefaultPin {
		t.Errorf("room/pin %q/%q, want %q/%q", cfg.Receiver.Room, cfg.Receiver.Pin, DefaultRoom, DefaultPin)
	}
	if _, err := os.Stat(filepath.Join(dir, FileName)); err != nil {
		t.Errorf("config file not written: %v", err)
	}
}

func TestInstanceIDStableAcrossReopen(t *testing.T) {
	dir := t.TempDir()
	first, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	id := first.Snapshot().ClientInstanceID

	second, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got := second.Snapshot().ClientInstanceID; got != id {
		t.Errorf("instance ID changed on reopen: %q then %q", id, got)
	}
}

func TestUpdatePersistsAndValidates(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	// Out-of-range values a hand-edited file could hold get repaired.
	if err := s.Update(func(c *Config) {
		c.Role = "bogus"
		c.Sender.InputGain = 7
		c.Receiver.Pin = "12ab"
		c.Theme = ""
	}); err != nil {
		t.Fatal(err)
	}
	got := s.Snapshot()
	if got.Role != RoleReceiver || got.Sender.InputGain != DefaultGain ||
		got.Receiver.Pin != DefaultPin || got.Theme != ThemeSystem {
		t.Errorf("not repaired: %+v", got)
	}

	if err := s.Update(func(c *Config) {
		c.Sender.RNNoise = false
		c.Receiver.Room = "basement"
	}); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	again := reopened.Snapshot()
	if again.Sender.RNNoise || again.Receiver.Room != "basement" {
		t.Errorf("round trip lost the edit: %+v", again.Sender)
	}
}

func TestCorruptFileIsMovedAside(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, FileName)
	if err := os.WriteFile(path, []byte("{ this is not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := Open(dir)
	if err != nil {
		t.Fatalf("Open on corrupt file: %v", err)
	}
	if s.BrokenFile() == "" {
		t.Fatal("corrupt file was not preserved")
	}
	if _, err := os.Stat(s.BrokenFile()); err != nil {
		t.Errorf("preserved copy missing: %v", err)
	}
	// And the app keeps working from defaults.
	if s.Snapshot().ClientInstanceID == "" {
		t.Error("no instance ID after recovery")
	}
	// The new file parses.
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var probe Config
	if err := json.Unmarshal(data, &probe); err != nil {
		t.Errorf("rewritten file is not JSON: %v", err)
	}
}

func TestRestoreInputRoundTrip(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if r, err := s.ReadRestoreInput(); err != nil || r != nil {
		t.Fatalf("fresh store: %v, %v", r, err)
	}

	want := RestoreInput{PreviousUID: "BuiltInMic-UID", PreviousName: "MacBook Pro Microphone"}
	if err := s.WriteRestoreInput(want); err != nil {
		t.Fatal(err)
	}
	got, err := s.ReadRestoreInput()
	if err != nil {
		t.Fatal(err)
	}
	if got == nil || got.PreviousUID != want.PreviousUID || got.PreviousName != want.PreviousName {
		t.Fatalf("got %+v", got)
	}
	if got.SwitchedAt.IsZero() || time.Since(got.SwitchedAt) > time.Minute {
		t.Errorf("switched_at %v not stamped at write time", got.SwitchedAt)
	}

	if err := s.ClearRestoreInput(); err != nil {
		t.Fatal(err)
	}
	if got, err := s.ReadRestoreInput(); err != nil || got != nil {
		t.Fatalf("after clear: %+v, %v", got, err)
	}
	// Clearing twice is fine.
	if err := s.ClearRestoreInput(); err != nil {
		t.Errorf("second clear: %v", err)
	}
}

func TestBrokenRestoreMarkerIsRemoved(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, RestoreFileName)
	if err := os.WriteFile(path, []byte("garbage"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := s.ReadRestoreInput(); err != nil || got != nil {
		t.Fatalf("%+v, %v", got, err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("broken marker still there: %v", err)
	}
}

func TestNewPinIsSixDigits(t *testing.T) {
	for i := 0; i < 64; i++ {
		pin := NewPin()
		if len(pin) != 6 || strings.Trim(pin, "0123456789") != "" {
			t.Fatalf("PIN %q", pin)
		}
	}
}

func TestNewInstanceIDShape(t *testing.T) {
	id := NewInstanceID()
	if len(id) != 36 || id[8] != '-' || id[13] != '-' || id[18] != '-' || id[23] != '-' {
		t.Fatalf("ID %q is not a UUID", id)
	}
	if id[14] != '4' {
		t.Errorf("version nibble %q", id[14])
	}
	if other := NewInstanceID(); other == id {
		t.Error("two IDs came out equal")
	}
}

func TestShouldStartInTray(t *testing.T) {
	cfg := Default()
	if cfg.ShouldStartInTray() {
		t.Error("fresh unconfigured default must open main window instead of starting in tray")
	}
	cfg.Configured = true
	if !cfg.ShouldStartInTray() {
		t.Error("configured default with StartMinimizedToTray should start in tray")
	}
	cfg.StartMinimizedToTray = false
	if cfg.ShouldStartInTray() {
		t.Error("should not start in tray when StartMinimizedToTray is disabled")
	}
}
