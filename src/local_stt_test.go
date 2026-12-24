package voicetype

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestLocalTranscriptionFailureNeverCallsCloudEndpoint(t *testing.T) {
	setupEngineTest(t)
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"text":"unexpected cloud request"}`))
	}))
	defer server.Close()

	manager := newLocalModelManagerAt(t.TempDir())
	client := newSTTClientWithModels(sttSettings{
		Provider:      providerLocal,
		Model:         localModelUnifiedEnglish,
		StreamingMode: streamingModeNone,
	}, manager)
	// Keep an observable cloud endpoint attached to prove that the local path
	// never uses the cloud request machinery after a missing-model failure.
	client.endpoint = server.URL
	client.http = server.Client()
	_, err := client.TranscribeContext(context.Background(), WavEncode([]int16{1, 2, 3}))
	if err == nil {
		t.Fatal("local transcription unexpectedly succeeded without an installed model")
	}
	if got := requests.Load(); got != 0 {
		t.Fatalf("local failure issued %d cloud requests", got)
	}
	if _, err := client.buildRequest(context.Background(), WavEncode([]int16{1, 2, 3})); err == nil {
		t.Fatal("local provider can construct a cloud request")
	}
}

func TestLocalTranscriptionErrorReportsRetainedAudioPath(t *testing.T) {
	setupEngineTest(t)
	t.Setenv("TMPDIR", t.TempDir())
	engine := &engine{}
	wav := WavEncode([]int16{1, -2, 3})
	localErr := errors.New("stream transcript disagreed")
	got := engine.handleSTTError(localErr, wav, true)
	if !errors.Is(got, localErr) || !strings.Contains(got.Error(), "audio retained at ") {
		t.Fatalf("local failure omitted the retained audio location: %v", got)
	}
	location := strings.TrimSuffix(strings.SplitN(got.Error(), "audio retained at ", 2)[1], ")")
	data, err := os.ReadFile(location)
	if err != nil || string(data) != string(wav) {
		t.Fatalf("retained WAV is unavailable or changed: %q %v", location, err)
	}
	info, err := os.Stat(location)
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("retained WAV permissions are not private: info=%v err=%v", info, err)
	}

	cloudErr := errors.New("cloud failure")
	if got := engine.handleSTTError(cloudErr, wav, false); got != cloudErr {
		t.Fatalf("cloud failure message changed: %v", got)
	}
}

func TestLiveStreamFailureRetainsRecordedWAVThroughEngine(t *testing.T) {
	setupEngineTest(t)
	t.Setenv("TMPDIR", t.TempDir())
	settings, err := ReadSettings()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := UpsertProfile(ProfileUpdate{
		Revision:      settings.Revision,
		Name:          "Local live",
		Provider:      providerLocal,
		ModelID:       localModelUnifiedEnglish,
		StreamingMode: streamingModeLive,
	}); err != nil {
		t.Fatal(err)
	}
	service, err := startEngine("test")
	if err != nil {
		t.Fatal(err)
	}
	defer service.Close()

	samples := []int16{17, -29, 300, -400}
	service.recorder = &failureRecorder{samples: samples}
	streamErr := errors.New("final transcript disagreed with committed text")
	stream := newLocalStreamSession(context.Background(), streamingModeLive, &fakeLocalStream{
		feedSnapshots: []fakeStreamSnapshot{{err: streamErr}},
	}, nil)
	stream.OfferSamples(samples)
	select {
	case <-stream.done:
	case <-time.After(time.Second):
		t.Fatal("failed live stream did not stop")
	}
	service.mu.Lock()
	service.state = stateRecording
	service.sessionCtx = context.Background()
	service.activeStream = stream
	service.mu.Unlock()

	operationErr := service.stopSessionMatching(0, false)
	if !errors.Is(operationErr, streamErr) || !strings.Contains(operationErr.Error(), "audio retained at ") {
		t.Fatalf("live streaming failure was not reported with retained audio: %v", operationErr)
	}
	location := strings.TrimSuffix(strings.SplitN(operationErr.Error(), "audio retained at ", 2)[1], ")")
	data, err := os.ReadFile(location)
	if err != nil || !bytes.Equal(data, WavEncode(samples)) {
		t.Fatalf("recorded audio was not retained intact: %v", err)
	}
	info, err := os.Stat(location)
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("retained WAV is not private: info=%v err=%v", info, err)
	}
	if service.Status().State != "idle" || !service.Status().LastAttemptFailed {
		t.Fatalf("streaming failure was not visible after recovery: %+v", service.Status())
	}
}

func TestLocalFinalInsertionFailureRecovery(t *testing.T) {
	const transcript = "retained transcript"
	for _, tc := range []struct {
		name string
		sent bool
		err  error
		want bool
	}{
		{"blocked before submission", false, errors.New("test insertion failure"), true},
		{"barrier failure", true, errIBusDeliveryUncertain, true},
		{"only restoration failed", true, errors.New("test restoration failure"), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setupEngineTest(t)
			t.Setenv("TMPDIR", t.TempDir())
			view := readSettingsTest(t)
			if _, err := UpsertProfile(ProfileUpdate{Revision: view.Revision, Name: "Local", Provider: providerLocal, ModelID: localModelUnifiedEnglish, StreamingMode: streamingModeProcess}); err != nil {
				t.Fatal(err)
			}
			d, err := startEngine("test")
			if err != nil {
				t.Fatal(err)
			}
			defer d.Close()
			oldFactory := textInserterBackends[InsertBackendIBus]
			textInserterBackends[InsertBackendIBus] = func(context.Context) (TextInserter, error) {
				return &recoveryInserter{failOn: 1, sent: tc.sent, err: tc.err}, nil
			}
			defer func() { textInserterBackends[InsertBackendIBus] = oldFactory }()
			stream := newLocalStreamSession(context.Background(), streamingModeProcess, &fakeLocalStream{finalSnapshot: fakeStreamSnapshot{full: transcript, committed: transcript}}, nil)
			d.recorder, d.state, d.sessionCtx, d.activeStream = &fixtureRecorder{}, stateRecording, context.Background(), stream
			operationErr := d.stopSessionMatching(0, false)
			var recoveryErr *recoverableInsertionError
			if tc.want && (!errors.Is(operationErr, tc.err) || !errors.As(operationErr, &recoveryErr)) {
				t.Fatalf("incorrect insertion failure: %v", operationErr)
			}
			recovery := d.Status().Recovery
			if !tc.want {
				status := d.Status()
				if operationErr != nil || recovery != nil || status.LastAttemptFailed || !strings.Contains(status.Notice, "Text was submitted") {
					t.Fatalf("cleanup-only issue reported as lost dictation: %+v, %v", status, operationErr)
				}
				return
			}
			if recovery == nil || recovery.Uncertain != errors.Is(tc.err, errIBusDeliveryUncertain) {
				t.Fatalf("incorrect recovery state: %+v", recovery)
			}
			_, path, ok := strings.Cut(operationErr.Error(), "audio retained at ")
			if !ok {
				t.Fatal("insertion failure did not preserve the path to the saved audio")
			}
			if _, err := os.Stat(path + ".txt"); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("insertion recovery should not write the transcript to disk: %v", err)
			}
			b := &Bridge{engine: d}
			if text, err := b.RecoveredTranscript(recovery.ID); err != nil || text != transcript {
				t.Fatalf("transcript not recoverable: %v", err)
			}
		})
	}
}

func TestLocalInternalCancellationIsNotMistakenForAppShutdown(t *testing.T) {
	setupEngineTest(t)
	t.Setenv("TMPDIR", t.TempDir())
	view := readSettingsTest(t)
	if _, err := UpsertProfile(ProfileUpdate{Revision: view.Revision, Name: "Local", Provider: providerLocal, ModelID: localModelUnifiedEnglish, StreamingMode: streamingModeLive}); err != nil {
		t.Fatal(err)
	}
	service, err := startEngine("test")
	if err != nil {
		t.Fatal(err)
	}
	defer service.Close()
	service.recorder = &fixtureRecorder{}
	stream := newLocalStreamSession(context.Background(), streamingModeLive, &fakeLocalStream{finalSnapshot: fakeStreamSnapshot{err: context.Canceled}}, nil)
	service.mu.Lock()
	service.state = stateRecording
	service.sessionCtx = context.Background()
	service.activeStream = stream
	service.mu.Unlock()
	operationErr := service.stopSessionMatching(0, false)
	if operationErr == nil || !strings.Contains(operationErr.Error(), "audio retained at ") || !service.Status().LastAttemptFailed {
		t.Fatalf("internal stream cancellation silently discarded speech: %v", operationErr)
	}
}
