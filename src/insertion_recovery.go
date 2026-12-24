package voicetype

import (
	"errors"
	"fmt"
	"strings"
)

// TranscriptRecovery is safe to poll or show in the tray. The transcript itself
// is only available through an explicit view or copy request.
type TranscriptRecovery struct {
	ID        uint64 `json:"id"`
	Uncertain bool   `json:"uncertain"`
	Error     string `json:"error,omitempty"`
}

type failedInsertion struct {
	TranscriptRecovery
	text string
}

// Recoverable errors are surfaced through Status, including when there was no
// webview to receive an event. Keep the error itself free of transcript text.
type recoverableInsertionError struct{ error }

func (e *recoverableInsertionError) Unwrap() error { return e.error }

var errRecoveryUnavailable = errors.New("that failed transcript is no longer available")

func (d *engine) insertionFailure(cause error, text string, uncertain bool) error {
	err := fmt.Errorf("IBus insertion failed: %w", cause)
	logf("OUTPUT", "%v", err)
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.shuttingDown || strings.TrimSpace(text) == "" {
		return err
	}
	d.insertionRecoveryID++
	d.failedInsertion = failedInsertion{
		TranscriptRecovery: TranscriptRecovery{ID: d.insertionRecoveryID, Uncertain: uncertain, Error: err.Error()},
		// GTK's clipboard takes a C string. Keep the entire transcript by
		// replacing any embedded NUL instead of silently truncating there.
		text: strings.ReplaceAll(text, "\x00", "\uFFFD"),
	}
	return &recoverableInsertionError{err}
}

func (d *engine) reportInsertionCleanupError(err error) {
	const message = "Text was submitted to IBus, but IBus cleanup failed. Check your selected input method."
	logf("OUTPUT", "%s (%v)", message, err)
	d.runLog.diagnostic("ibus.cleanup_failed", "error", message)
	d.mu.Lock()
	defer d.mu.Unlock()
	if !d.shuttingDown {
		d.showNotice(message)
	}
}

func (d *engine) recoveredInsertion(id uint64) (failedInsertion, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if id == 0 || d.failedInsertion.ID != id {
		return failedInsertion{}, errRecoveryUnavailable
	}
	return d.failedInsertion, nil
}

func (d *engine) clearRecoveredInsertion(id uint64) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if id == 0 || d.failedInsertion.ID != id {
		return errRecoveryUnavailable
	}
	d.failedInsertion = failedInsertion{}
	return nil
}

func (b *Bridge) RecoveredTranscript(id uint64) (string, error) {
	failure, err := b.engine.recoveredInsertion(id)
	return failure.text, err
}

func (b *Bridge) CopyRecoveredTranscript(id uint64, allowUncertain bool) error {
	failure, err := b.engine.recoveredInsertion(id)
	if err != nil {
		return err
	}
	if failure.Uncertain && !allowUncertain {
		return errors.New("check the target before copying; some of this text may already be there")
	}
	if !b.setClipboardText(failure.text) {
		return errors.New("could not copy the failed transcript")
	}
	return nil
}

func (b *Bridge) ClearRecoveredTranscript(id uint64) error {
	return b.engine.clearRecoveredInsertion(id)
}

func (b *Bridge) copyRecoveryFromTray() {
	recovery := b.engine.Status().Recovery
	if recovery == nil {
		return
	}
	copy := func() {
		if err := b.CopyRecoveredTranscript(recovery.ID, recovery.Uncertain); err != nil {
			dialog := b.app.Dialog.Error().SetTitle("Transcript not copied").SetMessage(err.Error() + ". Open Voice Type to view the latest failed insertion.")
			dialog.AddButton("Close").SetAsDefault().SetAsCancel()
			dialog.Show()
		}
	}
	if !recovery.Uncertain {
		copy()
		return
	}
	dialog := b.app.Dialog.Question().SetTitle("Copy last failed transcript?").SetMessage("Some of this text may already be in the target application. Check the target before pasting to avoid duplicate text.")
	dialog.AddButton("Cancel").SetAsDefault().SetAsCancel()
	dialog.AddButton("Copy anyway").OnClick(copy)
	dialog.Show()
}
