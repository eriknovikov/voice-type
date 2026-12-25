package voicetype

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// DefaultShortcut is registered for fresh installs and added when migrating a
// legacy single desktop shortcut.
const DefaultShortcut = "Ctrl+Space"

// normalizeShortcuts trims, validates, and deduplicates shortcuts. Save and
// registration paths use the strict form so a typo is reported instead of
// silently disappearing. The config reader tolerates bad entries separately.
func normalizeShortcuts(values []string) ([]string, error) {
	out := make([]string, 0, len(values))
	seen := make(map[string]bool, len(values))
	for _, raw := range values {
		shortcut := strings.TrimSpace(raw)
		if shortcut == "" {
			continue
		}
		key, err := gtkShortcut(shortcut)
		if err != nil {
			return nil, fmt.Errorf("invalid shortcut %q", shortcut)
		}
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, shortcut)
	}
	return out, nil
}

// parseConfigShortcuts accepts the "shortcuts" array. Invalid individual
// entries are skipped with a warning so a hand edit cannot break dictation.
func parseConfigShortcuts(raw json.RawMessage) ([]string, error) {
	if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return nil, errors.New("shortcuts must be a list of shortcut strings")
	}
	var values []string
	if err := json.Unmarshal(raw, &values); err != nil {
		return nil, errors.New("shortcuts must be a list of shortcut strings")
	}
	out := make([]string, 0, len(values))
	seen := make(map[string]bool, len(values))
	invalid := []string{}
	for _, value := range values {
		shortcut := strings.TrimSpace(value)
		if shortcut == "" {
			continue
		}
		key, err := gtkShortcut(shortcut)
		if err != nil {
			invalid = append(invalid, shortcut)
			continue
		}
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, shortcut)
	}
	if len(invalid) > 0 {
		configWarn("shortcuts", fmt.Sprintf("ignoring invalid shortcut %q", invalid[0]))
	} else {
		configWarn("shortcuts", "")
	}
	return out, nil
}

// migratedShortcuts converts the single desktop.json shortcut into a config
// list. A missing legacy shortcut gets the default. An explicitly disabled
// legacy shortcut stays disabled. A custom shortcut keeps working and gains
// the default so upgrades do not lose Ctrl+Space.
func migratedShortcuts(prefs Preferences) []string {
	if !prefs.legacyShortcutSet {
		return []string{DefaultShortcut}
	}
	legacy := strings.TrimSpace(prefs.legacyShortcut)
	if legacy == "" {
		return []string{}
	}
	if legacy == DefaultShortcut {
		return []string{DefaultShortcut}
	}
	return []string{legacy, DefaultShortcut}
}

// loadConfiguredShortcuts reads the config's shortcut list, migrating the
// legacy desktop.json shortcut into the config on first use.
func loadConfiguredShortcuts(prefs Preferences) ([]string, error) {
	settingsMu.Lock()
	defer settingsMu.Unlock()
	data, raw, err := readConfigDocument()
	if err != nil {
		return nil, err
	}
	if _, exists := raw["shortcuts"]; !exists {
		putConfig(raw, "shortcuts", migratedShortcuts(prefs))
		if err := commitConfig(raw, configRevision(data)); err != nil {
			return nil, err
		}
	}
	cfg, err := configValidate(raw)
	if err != nil {
		return nil, err
	}
	return append([]string{}, cfg.Shortcuts...), nil
}

// configuredShortcuts reads the current list without migrating. Live reload
// uses it after startup migration has already run.
func configuredShortcuts() ([]string, error) {
	cfg, err := configReadStrict()
	if err != nil {
		return nil, err
	}
	return append([]string{}, cfg.Shortcuts...), nil
}

func saveConfiguredShortcuts(shortcuts []string) error {
	normalized, err := normalizeShortcuts(shortcuts)
	if err != nil {
		return err
	}
	settingsMu.Lock()
	defer settingsMu.Unlock()
	data, raw, err := readConfigDocument()
	if err != nil {
		return err
	}
	putConfig(raw, "shortcuts", normalized)
	return commitConfig(raw, configRevision(data))
}
