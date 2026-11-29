package main

import (
	"encoding/json"
	"os"
	"path/filepath"
)

// settings are what the app keeps for its next start: where its window is,
// how big, and whether it stays on top of the others.
type settings struct {
	X      int  `json:"x"`
	Y      int  `json:"y"`
	Width  int  `json:"width"`
	Height int  `json:"height"`
	OnTop  bool `json:"on_top"`

	path string
}

// settingsPath is the file of the settings: acron/app.json in the
// directory of the settings of the user (~/Library/Application Support on
// macOS).
func settingsPath() string {
	dir, err := os.UserConfigDir()
	if err != nil {
		return ""
	}
	return filepath.Join(dir, "acron", "app.json")
}

// loadSettings reads the settings, or gives the defaults.
func loadSettings() *settings {
	return loadSettingsFrom(settingsPath())
}

func loadSettingsFrom(path string) *settings {
	s := &settings{path: path}
	if b, err := os.ReadFile(path); err == nil {
		_ = json.Unmarshal(b, s) // a broken file gives the defaults
		s.path = path
	}
	return s
}

func (s *settings) save() error {
	if s.path == "" {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(s.path, append(b, '\n'), 0o600)
}
