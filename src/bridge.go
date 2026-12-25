package voicetype

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/wailsapp/wails/v3/pkg/application"
)

type Preferences struct {
	Autostart     bool `json:"autostart"`
	SetupComplete bool `json:"setup_complete"`

	legacyShortcut    string
	legacyShortcutSet bool
}
type DesktopInfo struct {
	LastShortcutAt   string      `json:"last_shortcut_at"`
	Preferences      Preferences `json:"preferences"`
	Shortcuts        []string    `json:"shortcuts"`
	TrayAvailable    bool        `json:"tray_available"`
	ShortcutError    string      `json:"shortcut_error"`
	Version          string      `json:"version"`
	PreferencesError string      `json:"preferences_error"`
	Notice           string      `json:"notice"`
}
type Bridge struct {
	app                 *application.App
	copyText            func(string) bool
	clipboardMu         sync.Mutex
	window              *application.WebviewWindow
	windowMu            sync.Mutex
	newWindow           func() *application.WebviewWindow
	engine              *engine
	mu                  sync.Mutex
	capturingShortcut   atomic.Bool
	prefs               Preferences
	shortcuts           []string
	shortcutError       string
	lastShortcutAt      atomic.Int64
	version             string
	preferencesError    string
	notice              string
	frontendReady       bool
	pendingWindowAction string
	visible             atomic.Bool
	trayMu              sync.Mutex
	trayCheckedAt       time.Time
	trayValue           bool
	trayQuery           func() bool
	meterMu             sync.Mutex
	meterCancel         context.CancelFunc
}

func (b *Bridge) Settings() (Settings, error) { return ReadSettings() }
func (b *Bridge) SaveSettings(update SettingsUpdate) (Settings, error) {
	return b.engine.SaveSettings(update)
}
func (b *Bridge) SelectWorkspace(name string) error {
	if err := SelectWorkspace(name); err != nil {
		return err
	}
	b.app.Event.Emit("workspace-changed", name)
	return nil
}
func (b *Bridge) UpsertProfile(update ProfileUpdate) (Settings, error) {
	value, err := UpsertProfile(update)
	if err == nil {
		b.engine.RefreshSettings()
	}
	return value, err
}
func (b *Bridge) DeleteProfile(revision, id string) (Settings, error) {
	value, err := DeleteProfile(revision, id)
	if err == nil {
		b.engine.RefreshSettings()
	}
	return value, err
}
func (b *Bridge) SelectProfile(revision, id string) (Settings, error) {
	value, err := SelectProfile(revision, id)
	if err == nil {
		b.engine.RefreshSettings()
	}
	return value, err
}
func (b *Bridge) SaveAPIKey(provider, key string) (Settings, error) {
	if err := SaveAPIKey(provider, key); err != nil {
		return Settings{}, err
	}
	b.engine.RefreshSettings()
	return ReadSettings()
}
func (b *Bridge) SetCredentialStorage(mode string) (Settings, error) {
	if err := setCredentialStorage(mode); err != nil {
		return Settings{}, err
	}
	return ReadSettings()
}
func (b *Bridge) DeleteAPIKey(provider string) (Settings, error) {
	if err := DeleteAPIKey(provider); err != nil {
		return Settings{}, err
	}
	b.engine.RefreshSettings()
	return ReadSettings()
}
func (b *Bridge) CopyAPIKey(provider string) error {
	key, saved, err := providerAPIKey(provider)
	if err != nil {
		return err
	}
	if !saved {
		return fmt.Errorf("no %s API key is saved", providerLabel(provider))
	}
	if !b.setClipboardText(key) {
		return errors.New("could not copy the API key")
	}
	return nil
}

// Diagnostics returns the same snapshot as `voice-type doctor` for General.
func (b *Bridge) Diagnostics() DiagnosticsReport { return runDiagnostics(b.version) }

// CopyDiagnostics puts the plain-text report on the clipboard.
func (b *Bridge) CopyDiagnostics() error {
	report := runDiagnostics(b.version)
	if !b.setClipboardText(report.Text()) {
		return errors.New("could not copy the diagnostics report")
	}
	return nil
}
func (b *Bridge) setClipboardText(text string) bool {
	if b.copyText != nil {
		return b.copyText(text)
	}
	// The Wails clipboard manager initializes its clipboard lazily. Serialize
	// access when both the tray and webview can request a copy.
	b.clipboardMu.Lock()
	defer b.clipboardMu.Unlock()
	return b.app.Clipboard.SetText(text)
}

func (b *Bridge) Status() Status                      { return b.engine.Status() }
func (b *Bridge) Microphones() ([]AudioSource, error) { return b.engine.Microphones() }
func (b *Bridge) LocalModels() ([]LocalModel, error)  { return b.engine.LocalModels() }
func (b *Bridge) InstallLocalModel(id string) error   { return b.engine.InstallLocalModel(id) }
func (b *Bridge) ResumeLocalModel(id string) error    { return b.engine.ResumeLocalModel(id) }
func (b *Bridge) RetryLocalModel(id string) error     { return b.engine.RetryLocalModel(id) }
func (b *Bridge) PauseLocalModel(id string) error     { return b.engine.PauseLocalModel(id) }
func (b *Bridge) CancelLocalModel(id string) error    { return b.engine.CancelLocalModel(id) }
func (b *Bridge) RemoveLocalModel(id string) error    { return b.engine.RemoveLocalModel(id) }
func (b *Bridge) StartMicrophoneTest(id string) error {
	if err := b.engine.StartMicrophoneTest(id); err != nil {
		return err
	}
	b.startLevelStream()
	return nil
}
func (b *Bridge) StopMicrophoneTest() error {
	b.cancelLevelStream()
	b.engine.StopMicrophoneTest()
	return nil
}
func (b *Bridge) Toggle() error { return b.engine.Toggle() }
func (b *Bridge) Logs(outcome string, offset int) (LogPage, error) {
	return b.engine.Logs(outcome, offset)
}
func (b *Bridge) ClearLogs() error { return b.engine.ClearLogs() }

// Window actions wait for the frontend's serialized autosave queue. External
// signals still shut down directly; a failed save keeps settings open.
func (b *Bridge) RequestHide() { b.requestWindowAction("hide") }
func (b *Bridge) RequestQuit() { b.requestWindowAction("quit") }
func (b *Bridge) Quit() error  { b.RequestQuit(); return nil }
func (b *Bridge) requestWindowAction(action string) {
	b.mu.Lock()
	b.pendingWindowAction = action
	ready := b.frontendReady
	b.mu.Unlock()
	window := b.currentWindow()
	if window != nil {
		window.Show()
		window.Focus()
		b.setWindowVisible(true)
	}
	if ready {
		b.app.Event.Emit("flush-settings", map[string]string{"action": action})
		return
	}
	if window == nil && b.app != nil {
		// Background and toggle launches never create a webview. With no
		// frontend to flush, hide is a no-op and quit can proceed after the
		// same idle check the frontend handshake applies.
		if action == "quit" {
			b.finishQuitWithoutFrontend()
			return
		}
		b.mu.Lock()
		if b.pendingWindowAction == action {
			b.pendingWindowAction = ""
		}
		b.mu.Unlock()
	}
}

// finishQuitWithoutFrontend completes a quit when the settings window was never
// created. It refuses to quit mid-dictation, matching CompleteWindowAction.
func (b *Bridge) finishQuitWithoutFrontend() {
	b.mu.Lock()
	if b.pendingWindowAction != "quit" {
		b.mu.Unlock()
		return
	}
	b.pendingWindowAction = ""
	b.mu.Unlock()
	if b.engine != nil {
		status := b.engine.Status()
		if status.State != "idle" && status.State != "testing" {
			logf("APP", "quit ignored while %s", status.State)
			return
		}
	}
	if b.app != nil {
		b.app.Quit()
	}
}

// setWindow publishes the settings window. It is created only when settings
// first open, so a background start does not launch WebKit at all.
func (b *Bridge) setWindow(window *application.WebviewWindow) {
	b.windowMu.Lock()
	b.window = window
	b.windowMu.Unlock()
}

func (b *Bridge) currentWindow() *application.WebviewWindow {
	b.windowMu.Lock()
	defer b.windowMu.Unlock()
	return b.window
}

// ensureWindow creates the settings window on first use. All callers are about
// to show it, so the window is created visible.
func (b *Bridge) ensureWindow() *application.WebviewWindow {
	b.windowMu.Lock()
	defer b.windowMu.Unlock()
	if b.window == nil && b.newWindow != nil {
		b.window = b.newWindow()
	}
	return b.window
}

func (b *Bridge) FrontendReady() bool {
	b.mu.Lock()
	b.frontendReady = true
	action := b.pendingWindowAction
	b.mu.Unlock()
	visible := false
	if window := b.currentWindow(); window != nil {
		visible = window.IsVisible()
	}
	b.setWindowVisible(visible)
	if action != "" {
		b.app.Event.Emit("flush-settings", map[string]string{"action": action})
	}
	return visible
}
func (b *Bridge) CompleteWindowAction(action string) error {
	b.mu.Lock()
	if action != b.pendingWindowAction || (action != "hide" && action != "quit") {
		b.mu.Unlock()
		return errors.New("window action is no longer pending")
	}
	b.pendingWindowAction = ""
	b.mu.Unlock()
	if action == "quit" {
		status := b.engine.Status()
		if status.State != "idle" && status.State != "testing" {
			return errors.New("finish the current dictation before quitting")
		}
		b.app.Quit()
	} else {
		_ = b.StopMicrophoneTest()
		_ = b.EndShortcutCapture()
		b.app.Event.Emit("cancel-shortcut-capture")
		if window := b.currentWindow(); window != nil {
			window.Hide()
		}
		b.setWindowVisible(false)
	}
	return nil
}

// setWindowVisible records the one authoritative visibility flag and tells the
// frontend to pause or resume background polling. A hidden window also
// invalidates the tray cache so the next visible refresh sees host changes.
func (b *Bridge) setWindowVisible(visible bool) {
	previous := b.visible.Swap(visible)
	if visible {
		b.invalidateTrayCache()
	}
	if previous != visible && b.app != nil {
		b.app.Event.Emit("window-visibility", visible)
	}
}

func (b *Bridge) invalidateTrayCache() {
	b.trayMu.Lock()
	b.trayCheckedAt = time.Time{}
	b.trayMu.Unlock()
}

// trayStatus caches the session-bus query for 30 seconds. Callers check a
// timestamp instead of running a timer or worker, and no engine or preference
// lock is held while D-Bus is queried.
func (b *Bridge) trayStatus() bool {
	b.trayMu.Lock()
	checked := b.trayCheckedAt
	value := b.trayValue
	b.trayMu.Unlock()
	if !checked.IsZero() && time.Since(checked) < 30*time.Second {
		return value
	}
	query := b.trayQuery
	if query == nil {
		query = trayAvailable
	}
	value = query()
	b.trayMu.Lock()
	b.trayCheckedAt = time.Now()
	b.trayValue = value
	b.trayMu.Unlock()
	return value
}

func (b *Bridge) Info() DesktopInfo {
	b.mu.Lock()
	info := DesktopInfo{Preferences: b.prefs, Shortcuts: append([]string{}, b.shortcuts...), ShortcutError: b.shortcutError, Version: b.version, PreferencesError: b.preferencesError, Notice: b.notice}
	b.mu.Unlock()
	// A slow desktop bus must not hold up preference saves or shortcut handling.
	info.TrayAvailable = b.trayStatus()
	if last := b.lastShortcutAt.Load(); last != 0 {
		info.LastShortcutAt = time.Unix(0, last).Format(time.RFC3339)
	}
	return info
}

// Tray and forwarded shortcuts share one nonblocking recording action.
func (b *Bridge) toggleRecording() {
	result := b.engine.ToggleAsync()
	go func() {
		var recovery *recoverableInsertionError
		if err := <-result; err != nil && !errors.As(err, &recovery) {
			b.app.Event.Emit("operation-error", err.Error())
		}
	}()
}
func (b *Bridge) dispatchCommand(command Command) {
	switch command {
	case CommandShow:
		if window := b.ensureWindow(); window != nil {
			window.Show()
			window.Focus()
			b.setWindowVisible(true)
		}
	case CommandToggle:
		b.activateShortcut()
	case CommandQuit:
		go b.RequestQuit()
	}
}

// ExportLogs uses a native save dialog; webview download handling varies by OS.
// Retained records are streamed straight to the chosen file.
func (b *Bridge) ExportLogs(outcome string) error {
	if err := validateLogOutcome(outcome); err != nil {
		return err
	}
	path, err := func() (string, error) {
		dialog := b.app.Dialog.SaveFile().SetFilename("voice-type-logs.jsonl").AddFilter("Diagnostic logs", "*.jsonl")
		if window := b.currentWindow(); window != nil {
			dialog = dialog.AttachToWindow(window)
		}
		return dialog.PromptForSingleSelection()
	}()
	if err != nil || path == "" {
		return err
	}
	return b.writeExportFile(path, outcome)
}

// writeExportFile is separated from the native save dialog so permissions and
// complete streaming export can be tested.
func (b *Bridge) writeExportFile(path, outcome string) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0600)
	if err != nil {
		return err
	}
	if err = f.Chmod(0600); err != nil {
		f.Close()
		return err
	}
	if err = b.engine.WriteLogs(outcome, f); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

func (b *Bridge) activateShortcut() {
	// Native preference registration can wait for GTK. Shortcut activation
	// neither waits on that lock nor drops an ordinary keypress because of it.
	if b.capturingShortcut.Load() {
		return
	}
	b.lastShortcutAt.Store(time.Now().UnixNano())
	b.toggleRecording()
}

func (b *Bridge) RecoveryRevision() (string, error) {
	return RecoveryRevision()
}
func (b *Bridge) ResetBrokenSettings(revision string) (Settings, error) {
	return ResetBrokenSettings(revision)
}

func (b *Bridge) registerShortcuts(shortcuts []string) error {
	if developmentMode() {
		// Development runs must not replace the installed app's shortcut.
		return nil
	}
	if isGNOME() {
		return applyGNOMEShortcuts(shortcuts, false)
	}
	if os.Getenv("XDG_SESSION_TYPE") == "wayland" {
		return errors.New("configure global shortcuts in your desktop on this Wayland session")
	}

	registered := make([]string, 0, len(shortcuts))
	for _, shortcut := range shortcuts {
		if shortcut == "" {
			continue
		}
		if err := b.app.GlobalShortcut.Register(shortcut, b.activateShortcut); err != nil {
			for _, previous := range registered {
				_ = b.app.GlobalShortcut.Unregister(previous)
			}
			return err
		}
		registered = append(registered, shortcut)
	}
	return nil
}

// SaveShortcuts validates, registers, and persists the config's shortcut list.
func (b *Bridge) SaveShortcuts(shortcuts []string) error {
	normalized, err := normalizeShortcuts(shortcuts)
	if err != nil {
		return err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	old := append([]string{}, b.shortcuts...)
	changed := !slices.Equal(normalized, old) || b.shortcutError != ""
	fail := func(err error) error {
		if changed {
			_ = b.releaseShortcuts()
			_ = b.registerShortcuts(old)
		}
		b.shortcutError = err.Error()
		return err
	}
	if changed {
		_ = b.releaseShortcuts()
		if err := b.registerShortcuts(normalized); err != nil {
			return fail(err)
		}
	}
	if err := saveConfiguredShortcuts(normalized); err != nil {
		return fail(fmt.Errorf("could not save shortcuts: %w", err))
	}
	b.shortcuts = normalized
	if changed {
		b.shortcutError = ""
	}
	return nil
}

// refreshShortcuts applies hand edits to config.jsonc without a restart.
func (b *Bridge) refreshShortcuts() {
	if developmentMode() || b.capturingShortcut.Load() {
		return
	}
	shortcuts, err := configuredShortcuts()
	if err != nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if slices.Equal(shortcuts, b.shortcuts) || b.capturingShortcut.Load() {
		return
	}
	old := append([]string{}, b.shortcuts...)
	_ = b.releaseShortcuts()
	if err := b.registerShortcuts(shortcuts); err != nil {
		b.shortcutError = err.Error()
		b.shortcuts = shortcuts
		_ = b.registerShortcuts(old)
		return
	}
	b.shortcuts = shortcuts
	b.shortcutError = ""
}

func (b *Bridge) BeginShortcutCapture() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.capturingShortcut.Store(true)
	if err := b.releaseShortcuts(); err != nil {
		b.capturingShortcut.Store(false)
		return err
	}
	return nil
}
func (b *Bridge) EndShortcutCapture() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.capturingShortcut.Load() {
		return nil
	}
	b.capturingShortcut.Store(false)
	_ = b.releaseShortcuts()
	err := b.registerShortcuts(b.shortcuts)
	if err != nil {
		b.shortcutError = err.Error()
	}
	return err
}

func (b *Bridge) releaseShortcuts() error {
	if developmentMode() {
		// No shortcut was registered by a development run.
		return nil
	}
	if isGNOME() {
		return applyGNOMEShortcuts(nil, true)
	}
	return b.app.GlobalShortcut.UnregisterAll()
}

func (b *Bridge) cancelLevelStream() {
	b.meterMu.Lock()
	defer b.meterMu.Unlock()
	if b.meterCancel != nil {
		b.meterCancel()
		b.meterCancel = nil
	}
}

// Read the meter at 30 Hz without serialization, sockets or React renders.
func (b *Bridge) startLevelStream() {
	b.meterMu.Lock()
	if b.meterCancel != nil {
		b.meterCancel()
	}
	ctx, cancel := context.WithCancel(context.Background())
	b.meterCancel = cancel
	b.meterMu.Unlock()
	go func() {
		defer cancel()
		ticker := time.NewTicker(time.Second / 30)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
			status := b.engine.Status()
			b.app.Event.Emit("microphone-level", status.Level)
			if status.State != "testing" {
				return
			}
		}
	}()
}
