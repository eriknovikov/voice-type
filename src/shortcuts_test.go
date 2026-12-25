package voicetype

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestConfigShortcutsParsing(t *testing.T) {
	cfg, err := configParse([]byte(`{}`))
	if err != nil || !slices.Equal(cfg.Shortcuts, []string{"Ctrl+Space"}) {
		t.Fatalf("defaults: %+v %v", cfg.Shortcuts, err)
	}
	cfg, err = configParse([]byte(`{"shortcuts":["Ctrl+Space","Pause"]}`))
	if err != nil || !slices.Equal(cfg.Shortcuts, []string{"Ctrl+Space", "Pause"}) {
		t.Fatalf("list: %+v %v", cfg.Shortcuts, err)
	}
	cfg, err = configParse([]byte(`{"shortcuts":[]}`))
	if err != nil || len(cfg.Shortcuts) != 0 {
		t.Fatalf("disabled: %+v %v", cfg.Shortcuts, err)
	}
	// Invalid individual entries warn and are dropped; the rest still work.
	cfg, err = configParse([]byte(`{"shortcuts":["Ctrl+Space","Not+A+Key","Control+Space","Pause"]}`))
	if err != nil || !slices.Equal(cfg.Shortcuts, []string{"Ctrl+Space", "Pause"}) {
		t.Fatalf("cleaned: %+v %v", cfg.Shortcuts, err)
	}
	if _, err := configParse([]byte(`{"shortcuts":"Pause"}`)); err == nil {
		t.Fatal("accepted a non-list shortcuts value")
	}
	if _, err := configParse([]byte(`{"shortcuts":null}`)); err == nil {
		t.Fatal("accepted null shortcuts")
	}
}

func TestNormalizeShortcutsStrict(t *testing.T) {
	got, err := normalizeShortcuts([]string{" Ctrl+Space ", "Control+Space", "Pause", ""})
	if err != nil || !slices.Equal(got, []string{"Ctrl+Space", "Pause"}) {
		t.Fatalf("normalized: %v %v", got, err)
	}
	if _, err := normalizeShortcuts([]string{"Ctrl+Space", "Not+A+Key"}); err == nil {
		t.Fatal("accepted an invalid shortcut on save")
	}
}

func TestSaveConfiguredShortcutsPreservesFields(t *testing.T) {
	settingsTestHome(t)
	if err := os.MkdirAll(filepath.Dir(configFilePath()), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(configFilePath(), []byte(`{"future":{"enabled":true},"shortcuts":["Ctrl+Space"]}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := saveConfiguredShortcuts([]string{"Pause", "Ctrl+Space", "Pause"}); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(configFilePath())
	if err != nil {
		t.Fatal(err)
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw["future"]), `"enabled": true`) {
		t.Fatalf("unknown fields lost: %s", data)
	}
	var shortcuts []string
	if err := json.Unmarshal(raw["shortcuts"], &shortcuts); err != nil || !slices.Equal(shortcuts, []string{"Pause", "Ctrl+Space"}) {
		t.Fatalf("saved shortcuts: %v %v", shortcuts, err)
	}
	got, err := configuredShortcuts()
	if err != nil || !slices.Equal(got, []string{"Pause", "Ctrl+Space"}) {
		t.Fatalf("reloaded shortcuts: %v %v", got, err)
	}
}

func TestBridgeSaveShortcutsWritesConfig(t *testing.T) {
	settingsTestHome(t)
	t.Setenv(developmentEnvironment, "1")
	b := &Bridge{shortcuts: []string{"Ctrl+Space"}}
	if err := b.SaveShortcuts([]string{"Pause", "Control+Space"}); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(b.shortcuts, []string{"Pause", "Control+Space"}) {
		t.Fatalf("bridge shortcuts: %v", b.shortcuts)
	}
	got, err := configuredShortcuts()
	if err != nil || !slices.Equal(got, []string{"Pause", "Control+Space"}) {
		t.Fatalf("configured shortcuts: %v %v", got, err)
	}
	if err := b.SaveShortcuts([]string{"Not+A+Key"}); err == nil {
		t.Fatal("saved an invalid shortcut")
	}
	got, err = configuredShortcuts()
	if err != nil || !slices.Equal(got, []string{"Pause", "Control+Space"}) {
		t.Fatalf("failed save changed config: %v %v", got, err)
	}
}
