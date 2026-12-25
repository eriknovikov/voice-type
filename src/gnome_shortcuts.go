package voicetype

import (
	"errors"
	"fmt"
	"os"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
)

const mediaKeysSchema = "org.gnome.settings-daemon.plugins.media-keys"
const customKeySchema = mediaKeysSchema + ".custom-keybinding"
const shortcutBase = "/org/gnome/settings-daemon/plugins/media-keys/custom-keybindings/voice-type-"

var gnomeShortcutsMu sync.Mutex
var errGNOMESettingsUnavailable = errors.New("GNOME desktop shortcut settings are unavailable")

type shortcutSettings interface {
	paths() ([]string, error)
	setPaths([]string) error
	binding(string) (string, error)
	set(string, string, string) error
	reset(string) error
}

func transcriptionShortcutPath(index int) string {
	if index == 0 {
		return shortcutBase + "transcription/"
	}
	return shortcutBase + fmt.Sprintf("transcription-%d/", index)
}

func ownedTranscriptionPath(path string) bool {
	if path == shortcutBase+"transcription/" {
		return true
	}
	prefix := shortcutBase + "transcription-"
	if !strings.HasPrefix(path, prefix) || !strings.HasSuffix(path, "/") {
		return false
	}
	digits := strings.TrimSuffix(strings.TrimPrefix(path, prefix), "/")
	if digits == "" {
		return false
	}
	for _, r := range digits {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

func ownedShortcutPath(path string) bool {
	return ownedTranscriptionPath(path) || path == shortcutBase+"daemon/"
}

func isGNOME() bool {
	return strings.Contains(strings.ToUpper(os.Getenv("XDG_CURRENT_DESKTOP")), "GNOME")
}
func gtkShortcut(value string) (string, error) {
	if value == "" {
		return "", nil
	}
	parts := strings.Split(value, "+")
	mods := ""
	seen := map[string]bool{}
	for _, part := range parts[:len(parts)-1] {
		key := strings.ToLower(part)
		if seen[key] {
			return "", errors.New("duplicate shortcut modifier")
		}
		seen[key] = true
		switch key {
		case "ctrl", "control":
			mods += "<Control>"
		case "alt":
			mods += "<Alt>"
		case "shift":
			mods += "<Shift>"
		case "super", "meta":
			mods += "<Super>"
		default:
			return "", errors.New("unknown shortcut modifier")
		}
	}
	key := parts[len(parts)-1]
	aliases := map[string]string{"Space": "space", "Enter": "Return", "Backspace": "BackSpace", "PageUp": "Page_Up", "PageDown": "Page_Down", "Plus": "plus"}
	if alias, ok := aliases[key]; ok {
		key = alias
	}
	if !regexp.MustCompile(`^[A-Za-z0-9_]+$`).MatchString(key) && len([]rune(key)) != 1 {
		return "", errors.New("invalid shortcut key")
	}
	if len([]rune(key)) == 1 {
		key = strings.ToLower(key)
	}
	return canonicalGTKShortcut(mods + key), nil
}
func canonicalGTKShortcut(value string) string {
	value = strings.ToLower(value)
	value = strings.ReplaceAll(value, "<primary>", "<control>")
	mods := regexp.MustCompile(`<[^>]+>`).FindAllString(value, -1)
	sort.Strings(mods)
	key := regexp.MustCompile(`<[^>]+>`).ReplaceAllString(value, "")
	return strings.Join(mods, "") + key
}

// The shared array is touched only when adding/removing owned paths. Read it
// again immediately before that edit: key-capture and normal launches never
// replace it with a stale snapshot taken before individual settings writes.
func updateOwnedShortcutPaths(settings shortcutSettings, include []string) error {
	paths, err := settings.paths()
	if err != nil {
		return err
	}
	want := make(map[string]bool, len(include))
	for _, path := range include {
		want[path] = true
	}
	next := make([]string, 0, len(paths)+len(include))
	found := make(map[string]bool, len(include))
	for _, path := range paths {
		if path == shortcutBase+"daemon/" {
			continue
		}
		if ownedTranscriptionPath(path) {
			if !want[path] || found[path] {
				continue
			}
			found[path] = true
		}
		next = append(next, path)
	}
	for _, path := range include {
		if !found[path] {
			found[path] = true
			next = append(next, path)
		}
	}
	if slices.Equal(paths, next) {
		return nil
	}
	return settings.setPaths(next)
}

func applyGNOMEShortcuts(shortcuts []string, suspended bool) error {
	gnomeShortcutsMu.Lock()
	defer gnomeShortcutsMu.Unlock()
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	return applyGNOMEShortcutsTo(nativeShortcutSettings{}, shortcuts, suspended, exe)
}

func applyGNOMEShortcutsTo(settings shortcutSettings, shortcuts []string, suspended bool, exe string) error {
	keys := make([]string, 0, len(shortcuts))
	canonical := make([]string, 0, len(shortcuts))
	seen := make(map[string]bool, len(shortcuts))
	for _, shortcut := range shortcuts {
		shortcut = strings.TrimSpace(shortcut)
		if shortcut == "" {
			continue
		}
		key, err := gtkShortcut(shortcut)
		if err != nil {
			return err
		}
		if seen[key] {
			continue
		}
		seen[key] = true
		keys = append(keys, shortcut)
		canonical = append(canonical, key)
	}
	paths, err := settings.paths()
	if err != nil {
		return err
	}
	legacyPath := transcriptionShortcutPath(0)
	command := strconv.Quote(exe) + " --toggle"
	// Temporarily releasing our keys never edits registrations or another action.
	if suspended {
		cleared := false
		for _, path := range paths {
			if ownedTranscriptionPath(path) {
				if err := settings.set(path, "binding", ""); err != nil {
					return err
				}
				cleared = true
			}
		}
		if !cleared {
			return settings.set(legacyPath, "binding", "")
		}
		return nil
	}
	for _, key := range canonical {
		if key == "" {
			continue
		}
		for _, other := range paths {
			if ownedShortcutPath(other) {
				continue
			}
			binding, err := settings.binding(other)
			if err != nil {
				return err
			}
			if canonicalGTKShortcut(binding) == key {
				return errors.New("that shortcut is already assigned to another desktop action")
			}
		}
	}
	desired := make([]string, 0, len(keys))
	desiredSet := make(map[string]bool, len(keys))
	for i := range keys {
		path := transcriptionShortcutPath(i)
		desired = append(desired, path)
		desiredSet[path] = true
	}
	if len(keys) == 0 {
		// Keep an existing single registration with an empty binding, matching
		// the original disabled behavior; numbered extras are cleaned up.
		var retained []string
		if slices.Contains(paths, legacyPath) {
			retained = append(retained, legacyPath)
		}
		for _, path := range paths {
			if ownedTranscriptionPath(path) && path != legacyPath {
				if err := settings.reset(path); err != nil {
					return err
				}
			}
		}
		for _, field := range []struct{ name, value string }{
			{"name", "Voice Type: transcription"},
			{"command", command},
			{"binding", ""},
		} {
			if err := settings.set(legacyPath, field.name, field.value); err != nil {
				return err
			}
		}
		if err := updateOwnedShortcutPaths(settings, retained); err != nil {
			return err
		}
		return settings.reset(shortcutBase + "daemon/")
	}
	for _, path := range paths {
		if ownedTranscriptionPath(path) && !desiredSet[path] {
			if err := settings.reset(path); err != nil {
				return err
			}
		}
	}
	for i, key := range canonical {
		name := "Voice Type: transcription"
		if i > 0 {
			name = fmt.Sprintf("Voice Type: transcription %d", i+1)
		}
		for _, field := range []struct{ name, value string }{
			{"name", name},
			{"command", command},
			{"binding", key},
		} {
			if err := settings.set(desired[i], field.name, field.value); err != nil {
				return err
			}
		}
	}
	if err := updateOwnedShortcutPaths(settings, desired); err != nil {
		return err
	}
	return settings.reset(shortcutBase + "daemon/")
}

func RemoveGNOMEShortcuts() error {
	gnomeShortcutsMu.Lock()
	defer gnomeShortcutsMu.Unlock()
	err := removeGNOMEShortcutsFrom(nativeShortcutSettings{})
	if errors.Is(err, errGNOMESettingsUnavailable) {
		return nil
	}
	return err
}

func removeGNOMEShortcutsFrom(settings shortcutSettings) error {
	paths, err := settings.paths()
	if err != nil {
		return err
	}
	if err := updateOwnedShortcutPaths(settings, nil); err != nil {
		return err
	}
	reset := make(map[string]bool)
	for _, path := range paths {
		if ownedTranscriptionPath(path) {
			reset[path] = true
		}
	}
	reset[transcriptionShortcutPath(0)] = true
	reset[shortcutBase+"daemon/"] = true
	for path := range reset {
		if err := settings.reset(path); err != nil {
			return err
		}
	}
	return nil
}
