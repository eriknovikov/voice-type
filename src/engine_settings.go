package voicetype

import (
	"errors"
	"io"
	"time"
)

type Status struct {
	LastAttemptFailed bool                `json:"last_attempt_failed"`
	State             string              `json:"state"`
	Error             string              `json:"error"`
	Level             float64             `json:"level"`
	Notice            string              `json:"notice"`
	NoticeVersion     uint64              `json:"notice_version"`
	Warning           string              `json:"warning,omitempty"`
	WarningVersion    uint64              `json:"warning_version"`
	Recovery          *TranscriptRecovery `json:"recovery,omitempty"`
}

// startEngine acquires ownership before reading settings or opening logs.
func startEngine(version string) (*engine, error) {
	lock, err := acquireEngineLock()
	if err != nil {
		return nil, err
	}
	cfg, configErr := configReadStrict()
	if configErr != nil {
		cfg = configDefaults()
	}
	// Device enumeration failure is not evidence that the saved device vanished.
	// Only a successful enumeration may replace a saved preference.
	microphoneChanged := false
	if cfg.Microphone != "" {
		if sources, e := ListAudioSources(); e == nil {
			if changed, e := reconcileMicrophone(cfg.Microphone, sources); e != nil {
				configErr = e
			} else if changed {
				cfg.Microphone = ""
				microphoneChanged = true
			}
		}
	}
	settings, err := cfg.resolveSTT(workspaceLoad())
	recordingReady := err == nil
	if err != nil {
		// A new installation has no profile yet. Setup is not a load failure;
		// startSession still requires a profile before opening the microphone.
		if configErr == nil && !errors.Is(err, errNoProfiles) {
			configErr = err
		}
		settings = sttSettings{Provider: cfg.Provider, Model: providerModel(cfg.Provider)}
	}
	d := newEngine(cfg, &Recorder{}, settings)
	d.lock = lock
	d.runLog = openRunLog(version)
	if microphoneChanged {
		d.showNotice(microphoneFallbackNotice)
		d.runLog.diagnostic("microphone.changed", "ok", microphoneFallbackNotice)
	}
	if notice := ConfigNotice(); notice != "" {
		d.runLog.diagnostic("configuration.recovered", "ok", notice)
	}
	if configErr != nil {
		d.configError = configErr.Error()
		d.runLog.diagnostic("configuration.failed", "error", "Configuration could not be loaded.")
	} else if recordingReady {
		if err := settings.validateCredentials(); err != nil {
			d.configError = err.Error()
			recordingReady = false
		}
	}
	d.recordingReady = recordingReady && configErr == nil
	return d, nil
}

// RecordingReady reports whether a cold start can dictate immediately: config,
// active profile and credentials all resolved. It deliberately ignores the UI
// onboarding marker, which is absent on installs that never changed a setting.
func (d *engine) RecordingReady() bool { return d.recordingReady }

func (d *engine) Status() Status {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.checkConfigRecovery()
	level := float64(0)
	if d.testRecorder != nil {
		level = d.testRecorder.Level()
	}
	var recovery *TranscriptRecovery
	if d.failedInsertion.ID != 0 {
		metadata := d.failedInsertion.TranscriptRecovery
		recovery = &metadata
	}
	return Status{
		Recovery:          recovery,
		LastAttemptFailed: d.lastAttemptFailed,
		State:             d.state.String(),
		Error:             d.configError,
		Level:             level,
		Notice:            d.notice,
		NoticeVersion:     d.noticeVersion,
		Warning:           d.currentWarning(time.Now()),
		WarningVersion:    d.warningVersion,
	}
}
func (d *engine) SaveSettings(update SettingsUpdate) (Settings, error) {
	value, err := SaveSettings(update)
	if err == nil {
		d.RefreshSettings()
	} else {
		d.runLog.diagnostic("settings.failed", "error", "Settings could not be saved. Your pending changes are retained in the app.")
	}
	return value, err
}

// RefreshSettings applies idle changes only. An in-flight session keeps its
// original client until completion, including after profile deletion. Models
// that the new configuration no longer selects are evicted once the engine is
// idle, which frees the largest block of native memory when switching to cloud.
func (d *engine) RefreshSettings() {
	selected := ""
	evict := false
	d.mu.Lock()
	if d.state == stateIdle && !d.shuttingDown {
		if err := d.reloadConfig(); err != nil && !errors.Is(err, errNoProfiles) {
			d.configError = err.Error()
		} else {
			d.configError = ""
		}
		evict = true
		if d.stt != nil && d.stt.local != nil {
			selected = d.stt.settings.Model
			if d.stt.settings.UnloadAfterDictation {
				selected = ""
			}
		}
	}
	d.mu.Unlock()
	if evict {
		d.localModels.evictUnused(selected)
	}
}

func (d *engine) Microphones() ([]AudioSource, error) {
	sources, err := ListAudioSources()
	if err != nil {
		return nil, err
	}
	settings, err := ReadSettings()
	if err != nil {
		return nil, err
	}
	if changed, err := reconcileMicrophone(settings.Microphone, sources); err != nil {
		return nil, err
	} else if changed {
		d.mu.Lock()
		d.showNotice(microphoneFallbackNotice)
		d.mu.Unlock()
		d.runLog.diagnostic("microphone.changed", "ok", microphoneFallbackNotice)
		d.RefreshSettings()
	}
	return sources, nil
}

func (d *engine) LocalModels() ([]LocalModel, error) {
	return d.localModels.List()
}

func (d *engine) InstallLocalModel(id string) error { return d.localModels.Install(id) }
func (d *engine) ResumeLocalModel(id string) error  { return d.localModels.Resume(id) }
func (d *engine) RetryLocalModel(id string) error   { return d.localModels.Retry(id) }
func (d *engine) PauseLocalModel(id string) error   { return d.localModels.Pause(id) }
func (d *engine) CancelLocalModel(id string) error  { return d.localModels.Cancel(id) }

func (d *engine) RemoveLocalModel(id string) error {
	if !d.toggleMu.TryLock() {
		return errors.New("finish the current dictation before removing a model")
	}
	defer d.toggleMu.Unlock()
	d.mu.Lock()
	busy := d.shuttingDown || d.state != stateIdle
	d.mu.Unlock()
	if busy {
		return errors.New("finish the current dictation before removing a model")
	}
	return d.localModels.Remove(id)
}

// Reserve work before spawning a goroutine. Additional commands are rejected,
// never saved up to start another recording after transcription finishes.
func (d *engine) prepareToggle() (func() error, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.shuttingDown {
		return nil, errors.New("shutting down")
	}
	if d.state == stateChecking {
		if d.stt != nil && d.stt.settings.Provider == providerOpenAI && d.stt.settings.StreamingMode == streamingModeProcess {
			// A quick Stop is a finishing request, even if microphone startup has
			// not returned yet. Do not cancel the in-flight connection or its audio.
			if d.pendingStartupStop.IsZero() {
				d.pendingStartupStop = time.Now()
			}
			return nil, nil
		}
		if d.sessionCancel != nil {
			d.sessionCancel()
		}
		return nil, nil
	}
	if d.state == stateTranscribing {
		return nil, errors.New("already transcribing")
	}
	if !d.toggleMu.TryLock() {
		return nil, errors.New("a recording command is already in progress")
	}
	state, sessionID := d.state, d.sessionID
	return func() error {
		defer d.toggleMu.Unlock()
		if state == stateRecording {
			return d.stopSessionMatching(sessionID, false)
		}
		return d.startSession()
	}, nil
}
func (d *engine) Toggle() error {
	operation, err := d.prepareToggle()
	if err != nil || operation == nil {
		return err
	}
	return operation()
}

// ToggleAsync reserves the command synchronously and completes off the caller's
// event loop. Its buffered result never blocks shutdown or the command receiver.
func (d *engine) ToggleAsync() <-chan error {
	result := make(chan error, 1)
	operation, err := d.prepareToggle()
	if err != nil || operation == nil {
		result <- err
	} else {
		go func() { result <- operation() }()
	}
	return result
}
func (d *engine) ClearLogs() error { return d.runLog.clear() }

func (d *engine) RecordDiagnostic(event, outcome, message string) {
	d.runLog.diagnostic(event, outcome, message)
}

// DiagnosticRecord is the redacted, bounded diagnostic format shown by the UI.
type DiagnosticRecord = runLogRecord

// Logs returns one bounded page with a revision token. Filtering is applied
// before pagination.
func (d *engine) Logs(outcome string, offset int) (LogPage, error) {
	return d.runLog.page(outcome, offset)
}

// WriteLogs streams all retained records matching outcome to w.
func (d *engine) WriteLogs(outcome string, w io.Writer) error {
	return d.runLog.writeFiltered(outcome, w)
}
