package voicetype

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestRecoveredTranscriptActions(t *testing.T) {
	d := &engine{}
	var clipboard string
	clipboardAvailable := false
	b := &Bridge{engine: d, copyText: func(text string) bool {
		if clipboardAvailable {
			clipboard = text
		}
		return clipboardAvailable
	}}
	cause := errors.New("test insertion failure")
	d.insertionFailure(cause, "first transcript", false)
	first := d.Status().Recovery.ID
	if err := b.CopyRecoveredTranscript(first, false); err == nil {
		t.Fatal("clipboard failure was not reported")
	}
	if text, err := b.RecoveredTranscript(first); err != nil || text != "first transcript" {
		t.Fatalf("failed copy lost the transcript: %v", err)
	}

	d.insertionFailure(cause, "\nsecond\x00transcript\n", true)
	second := d.Status().Recovery.ID
	clipboardAvailable = true
	if err := b.CopyRecoveredTranscript(first, true); !errors.Is(err, errRecoveryUnavailable) {
		t.Fatalf("stale action did not fail: %v", err)
	}
	if err := b.ClearRecoveredTranscript(first); !errors.Is(err, errRecoveryUnavailable) {
		t.Fatalf("stale clear did not fail: %v", err)
	}
	if err := b.CopyRecoveredTranscript(second, false); err == nil || clipboard != "" {
		t.Fatal("allowed copying uncertain text without confirmation")
	}
	if err := b.CopyRecoveredTranscript(second, true); err != nil || clipboard != "\nsecond\uFFFDtranscript\n" {
		t.Fatalf("confirmed copy did not preserve the text: %v", err)
	}
	if err := b.ClearRecoveredTranscript(second); err != nil || d.Status().Recovery != nil {
		t.Fatalf("cleared transcript is still available: %v", err)
	}
	d.insertionFailure(cause, "third transcript", false)
	d.Close()
	if d.Status().Recovery != nil {
		t.Fatal("shutting down did not clear the transcript")
	}
}

func TestTrayRecoveryAction(t *testing.T) {
	t.Setenv("WAYLAND_SOCKET", "")
	t.Setenv("WAYLAND_DISPLAY", "")
	t.Setenv("XDG_SESSION_TYPE", "x11")
	t.Setenv("GDK_BACKEND", "")
	if label, opens := trayRecoveryAction(); opens || label != "Copy last failed transcript" {
		t.Fatalf("X11 tray should copy: %q, %v", label, opens)
	}
	t.Setenv("XDG_SESSION_TYPE", "wayland")
	if label, opens := trayRecoveryAction(); !opens || label != "Open last failed insertion" {
		t.Fatalf("Wayland tray should open recovery: %q, %v", label, opens)
	}
	t.Setenv("GDK_BACKEND", "x11")
	if label, opens := trayRecoveryAction(); opens || label != "Copy last failed transcript" {
		t.Fatalf("explicit X11 backend should copy: %q, %v", label, opens)
	}
}

func TestTrayCopiesLatestFailedTranscriptWithoutAWindow(t *testing.T) {
	d := &engine{}
	var clipboard string
	b := &Bridge{engine: d, copyText: func(text string) bool { clipboard = text; return true }}
	cause := errors.New("test protected context")
	d.insertionFailure(cause, "first transcript", false)
	d.insertionFailure(cause, "latest transcript", false)
	b.copyRecoveryFromTray()
	if clipboard != "latest transcript" || b.currentWindow() != nil {
		t.Fatal("tray did not copy the failed transcript without a window")
	}
}

// Model the delivery signal separately from the returned error: IBus can send
// CommitText, then report a daemon barrier or engine restoration failure.
type recoveryInserter struct {
	calls  int
	failOn int
	failed chan struct{}
	sent   bool
	err    error
}

func (i *recoveryInserter) Insert(ctx context.Context, text string) error {
	return i.InsertWithSubmission(ctx, text, nil)
}
func (i *recoveryInserter) InsertWithSubmission(_ context.Context, _ string, submitted func()) error {
	i.calls++
	failing := i.calls == i.failOn
	if submitted != nil && (!failing || i.sent) {
		submitted()
	}
	if failing {
		if i.failed != nil {
			close(i.failed)
		}
		return i.err
	}
	return nil
}
func (*recoveryInserter) Close() error { return nil }

func TestLiveInsertionRecoveryAfterKnownPrefix(t *testing.T) {
	for _, tc := range []struct {
		name    string
		sent    bool
		err     error
		capture bool
		want    string
	}{
		{"blocked focus", false, errors.New("protected context"), false, "middle end."},
		{"uncertain send", false, errIBusDeliveryUncertain, false, "middle end."},
		{"uncertain barrier", true, errIBusDeliveryUncertain, false, "middle end."},
		{"restoration error", true, errors.New("could not restore engine"), false, "end."},
		{"blocked focus followed by capture error", false, errors.New("protected context"), true, "middle "},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setupEngineTest(t)
			t.Setenv("TMPDIR", t.TempDir())
			view := readSettingsTest(t)
			if _, err := UpsertProfile(ProfileUpdate{Revision: view.Revision, Name: "Local", Provider: providerLocal, ModelID: localModelUnifiedEnglish, StreamingMode: streamingModeLive}); err != nil {
				t.Fatal(err)
			}
			d, err := startEngine("test")
			if err != nil {
				t.Fatal(err)
			}
			defer d.Close()
			inserter := &recoveryInserter{failOn: 2, failed: make(chan struct{}), sent: tc.sent, err: tc.err}
			stream := newLocalStreamSession(context.Background(), streamingModeLive, &fakeLocalStream{
				feedSnapshots: []fakeStreamSnapshot{
					{full: "Prefix middle", committed: "Prefix "},
					{full: "Prefix middle end", committed: "Prefix middle "},
				},
				finalSnapshot: fakeStreamSnapshot{full: "Prefix middle end.", committed: "Prefix middle end."},
			}, func(context.Context) (TextInserter, error) { return inserter, nil })
			stream.OfferSamples([]int16{1})
			stream.OfferSamples([]int16{2})
			var recorder audioRecorder = &fixtureRecorder{}
			if tc.capture {
				select {
				case <-inserter.failed:
				case <-time.After(time.Second):
					t.Fatal("stream never reached insertion error")
				}
				recorder = &failureRecorder{samples: []int16{1, 2}, stopErr: errors.New("capture disconnected")}
			}
			d.recorder, d.state, d.sessionCtx, d.activeStream = recorder, stateRecording, context.Background(), stream
			var recoveryErr *recoverableInsertionError
			if err := d.stopSessionMatching(0, false); !errors.As(err, &recoveryErr) {
				t.Fatalf("live insertion failure was not recoverable: %v", err)
			}
			recovery := d.Status().Recovery
			if recovery == nil || recovery.Uncertain != errors.Is(tc.err, errIBusDeliveryUncertain) {
				t.Fatalf("incorrect recovery state: %+v", recovery)
			}
			b := &Bridge{engine: d}
			if text, err := b.RecoveredTranscript(recovery.ID); err != nil || text != tc.want {
				t.Fatalf("got transcript %q, want %q (err=%v)", text, tc.want, err)
			}
			if inserter.calls != 2 {
				t.Fatalf("insertion continued after failing: %d attempts", inserter.calls)
			}
		})
	}
}
