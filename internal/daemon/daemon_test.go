package daemon

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mschulkind-oss/mavor/internal/audio"
	"github.com/mschulkind-oss/mavor/internal/history"
	"github.com/mschulkind-oss/mavor/internal/ipc"
	"github.com/mschulkind-oss/mavor/internal/output"
	"github.com/mschulkind-oss/mavor/internal/overlay"
	"github.com/mschulkind-oss/mavor/internal/speech"
)

const sendTimeout = 2 * time.Second

func newTestDaemon(t *testing.T, opts ...func(*Config)) (*Daemon, string) {
	t.Helper()
	sock := filepath.Join(t.TempDir(), "mavor.sock")
	cfg := Config{
		Socket:        sock,
		Recorder:      &audio.MockRecorder{FixturePath: "/tmp/fake.wav"},
		Transcriber:   &speech.Mock{Text: "hello world"},
		Output:        &output.Mock{},
		Overlay:       &overlay.Noop{},
		Logger:        slog.New(slog.NewTextHandler(io.Discard, nil)),
		ErrorDuration: 1 * time.Millisecond,
		// config.Default() has the preview on, so the daemon under test does
		// too; the tests that care about it off say so.
		PreviewEnabled: true,
	}
	for _, o := range opts {
		o(&cfg)
	}
	return New(cfg), sock
}

func runDaemon(t *testing.T, d *Daemon) (cancel func()) {
	t.Helper()
	ctx, cancelFn := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- d.Run(ctx) }()
	return func() {
		cancelFn()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Fatal("daemon did not exit after cancel")
		}
	}
}

func sendWithRetry(t *testing.T, sock, action string) ipc.Response {
	t.Helper()
	deadline := time.Now().Add(sendTimeout)
	for {
		resp, err := ipc.Send(sock, ipc.Request{Action: action}, 200*time.Millisecond)
		if err == nil {
			return resp
		}
		if time.Now().After(deadline) {
			t.Fatalf("send %s: %v", action, err)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func waitForState(t *testing.T, sock, want string) {
	t.Helper()
	deadline := time.Now().Add(sendTimeout)
	for time.Now().Before(deadline) {
		if got := sendWithRetry(t, sock, "status"); got.State == want {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("never reached state %q", want)
}

func TestToggleDrivesFullPipeline(t *testing.T) {
	out := &output.Mock{}
	d, sock := newTestDaemon(t, func(c *Config) { c.Output = out })
	stop := runDaemon(t, d)
	defer stop()

	// First toggle: Idle -> Recording
	resp := sendWithRetry(t, sock, "toggle")
	if resp.State != "recording" {
		t.Fatalf("first toggle returned state %q, want recording", resp.State)
	}

	// Second toggle: Recording -> Transcribing -> (async pipeline) -> Idle
	resp = sendWithRetry(t, sock, "toggle")
	if resp.State != "transcribing" {
		t.Fatalf("second toggle returned state %q, want transcribing", resp.State)
	}

	waitForState(t, sock, "idle")

	calls := out.Calls()
	if len(calls) != 1 || calls[0] != "hello world" {
		t.Fatalf("output.Calls = %v, want [\"hello world\"]", calls)
	}
}

// gatedStartRecorder holds the first Start until the test has sent a second
// control request. Later starts go directly to the underlying recorder.
type gatedStartRecorder struct {
	audio.Recorder
	entered chan struct{}
	release chan struct{}
	once    sync.Once
}

func (r *gatedStartRecorder) Start(ctx context.Context) error {
	r.once.Do(func() {
		close(r.entered)
		<-r.release
	})
	return r.Recorder.Start(ctx)
}

func TestConcurrentTogglesWaitForRecorderStart(t *testing.T) {
	recorder := &gatedStartRecorder{
		Recorder: &audio.MockRecorder{FixturePath: "/tmp/fake.wav"},
		entered:  make(chan struct{}),
		release:  make(chan struct{}),
	}
	out := &output.Mock{}
	d, sock := newTestDaemon(t, func(c *Config) {
		c.Recorder = recorder
		c.Output = out
	})
	stop := runDaemon(t, d)
	defer stop()
	// Ensure the listener is ready before sending the concurrent requests.
	sendWithRetry(t, sock, "status")

	first := make(chan ipc.Response, 1)
	second := make(chan ipc.Response, 1)
	errs := make(chan error, 2)
	request := func(result chan<- ipc.Response) {
		resp, err := ipc.Send(sock, ipc.Request{Action: "toggle"}, sendTimeout)
		if err != nil {
			errs <- err
			return
		}
		result <- resp
	}
	go request(first)
	select {
	case <-recorder.entered:
	case <-time.After(sendTimeout):
		t.Fatal("first toggle never entered recorder.Start")
	}
	go request(second)
	// Give the second connection time to reach the daemon while Start is
	// blocked. Without serialization it stops an as-yet unstarted recorder.
	time.Sleep(50 * time.Millisecond)
	close(recorder.release)

	for _, result := range []<-chan ipc.Response{first, second} {
		select {
		case <-result:
		case err := <-errs:
			t.Fatalf("toggle request: %v", err)
		case <-time.After(sendTimeout):
			t.Fatal("toggle request did not complete")
		}
	}
	waitForState(t, sock, "idle")
	if calls := out.Calls(); len(calls) != 1 {
		t.Fatalf("concurrent toggles produced %d transcripts, want 1 (recorder must be stopped)", len(calls))
	}
	if resp := sendWithRetry(t, sock, "toggle"); resp.State != "recording" {
		t.Fatalf("next recording state = %q, want recording", resp.State)
	}
	if resp := sendWithRetry(t, sock, "toggle"); resp.State != "transcribing" {
		t.Fatalf("next stop state = %q, want transcribing", resp.State)
	}
	waitForState(t, sock, "idle")
}

func TestUnknownActionReturnsError(t *testing.T) {
	d, sock := newTestDaemon(t)
	stop := runDaemon(t, d)
	defer stop()

	resp := sendWithRetry(t, sock, "explode")
	if resp.Error == "" {
		t.Fatal("expected error response for unknown action")
	}
}

func TestStatusActionExposesState(t *testing.T) {
	d, sock := newTestDaemon(t)
	stop := runDaemon(t, d)
	defer stop()

	if got := sendWithRetry(t, sock, "status"); got.State != "idle" {
		t.Fatalf("initial status = %q, want idle", got.State)
	}
	sendWithRetry(t, sock, "toggle")
	if got := sendWithRetry(t, sock, "status"); got.State != "recording" {
		t.Fatalf("after toggle status = %q, want recording", got.State)
	}
}

func TestOverlayTracksStateChanges(t *testing.T) {
	ov := &overlay.Noop{}
	d, sock := newTestDaemon(t, func(c *Config) { c.Overlay = ov })
	stop := runDaemon(t, d)
	defer stop()

	sendWithRetry(t, sock, "toggle") // Idle -> Recording
	sendWithRetry(t, sock, "toggle") // Recording -> Transcribing -> ... -> Idle
	waitForState(t, sock, "idle")

	want := []overlay.Visual{overlay.Recording, overlay.Transcribing, overlay.Hidden}
	got := ov.Calls()
	if len(got) != len(want) {
		t.Fatalf("overlay calls %v, want %v", got, want)
	}
	for i, v := range want {
		if got[i] != v {
			t.Fatalf("overlay.Calls[%d] = %v, want %v", i, got[i], v)
		}
	}
}

func TestTranscribeFailureReturnsToIdle(t *testing.T) {
	boom := errors.New("model on fire")
	d, sock := newTestDaemon(t, func(c *Config) {
		c.Transcriber = &speech.Mock{Err: boom}
	})
	stop := runDaemon(t, d)
	defer stop()

	sendWithRetry(t, sock, "toggle") // recording
	sendWithRetry(t, sock, "toggle") // transcribing -> failure -> idle
	waitForState(t, sock, "idle")
}

func TestEmptyTranscriptionSkipsOutput(t *testing.T) {
	out := &output.Mock{}
	d, sock := newTestDaemon(t, func(c *Config) {
		c.Transcriber = &speech.Mock{Text: ""}
		c.Output = out
	})
	stop := runDaemon(t, d)
	defer stop()

	sendWithRetry(t, sock, "toggle")
	sendWithRetry(t, sock, "toggle")
	waitForState(t, sock, "idle")

	if calls := out.Calls(); len(calls) != 0 {
		t.Fatalf("output should not be called for empty text, got %v", calls)
	}
}

func TestTranscribeFailureShowsErrorOverlay(t *testing.T) {
	boom := errors.New("model crash")
	ov := &overlay.Noop{}
	d, sock := newTestDaemon(t, func(c *Config) {
		c.Transcriber = &speech.Mock{Err: boom}
		c.Overlay = ov
	})
	stop := runDaemon(t, d)
	defer stop()

	sendWithRetry(t, sock, "toggle") // recording
	sendWithRetry(t, sock, "toggle") // transcribing -> failure (error overlay) -> idle
	waitForState(t, sock, "idle")

	calls := ov.Calls()
	hasError := false
	for _, v := range calls {
		if v == overlay.Error {
			hasError = true
			break
		}
	}
	if !hasError {
		t.Fatalf("expected overlay to show Error state, got calls: %v", calls)
	}
}

// Ducking is keyed on capture, not on the transcription tail: duck while a
// recording is active and restore the moment it stops. The old Idle restore is
// gone — with stacking, Idle means every dictation finished, long after capture
// — so a cycle does exactly one duck and one restore.
func TestDuckingRestoresWhenCaptureStops(t *testing.T) {
	ducker := &audio.MockDucker{}
	d, sock := newTestDaemon(t, func(c *Config) {
		c.Ducker = ducker
		c.Transcriber = &speech.Mock{Text: "hello world", Delay: 200 * time.Millisecond}
	})
	stop := runDaemon(t, d)
	defer stop()

	if ducker.IsDucked() {
		t.Fatalf("ducker should not be ducked initially")
	}

	// Toggle: Idle -> Recording
	sendWithRetry(t, sock, "toggle")
	waitForState(t, sock, "recording")
	d.waitDucking()

	if !ducker.IsDucked() {
		t.Fatalf("ducker should be ducked while in Recording")
	}
	if duckCalls, restoreCalls := ducker.Calls(); duckCalls != 1 || restoreCalls != 0 {
		t.Fatalf("ducker calls = (%d, %d), want one duck and no restore yet", duckCalls, restoreCalls)
	}

	// Toggle: Recording -> Transcribing. Capture has stopped, so media comes
	// back now, and the restore is not repeated when the tail finishes.
	sendWithRetry(t, sock, "toggle")
	waitForState(t, sock, "transcribing")
	d.waitDucking()
	if ducker.IsDucked() {
		t.Fatalf("ducker should be restored as capture stops, not held through the tail")
	}

	waitForState(t, sock, "idle")
	d.waitDucking()
	duckCalls, restoreCalls := ducker.Calls()
	if duckCalls != 1 || restoreCalls != 1 {
		t.Errorf("ducker calls = (%d, %d), want exactly one duck and one restore", duckCalls, restoreCalls)
	}
}

func TestDuckingRestoresOnTranscribeFailure(t *testing.T) {
	ducker := &audio.MockDucker{}
	d, sock := newTestDaemon(t, func(c *Config) {
		c.Ducker = ducker
		c.Transcriber = &speech.Mock{Err: errors.New("transcribe failed")}
	})
	stop := runDaemon(t, d)
	defer stop()

	sendWithRetry(t, sock, "toggle")
	waitForState(t, sock, "recording")
	d.waitDucking()
	if !ducker.IsDucked() {
		t.Fatalf("ducker should be ducked in Recording")
	}

	sendWithRetry(t, sock, "toggle")
	waitForState(t, sock, "idle")
	d.waitDucking()
	if ducker.IsDucked() {
		t.Fatalf("ducker should be restored after transcribe failure")
	}
}

func TestLevelMonitoringDuringRecording(t *testing.T) {
	rec := &audio.MockRecorder{FixturePath: "/tmp/fake.wav", LevelVal: 0.65}
	ov := &overlay.Noop{}
	d, sock := newTestDaemon(t, func(c *Config) {
		c.Recorder = rec
		c.Overlay = ov
	})
	stop := runDaemon(t, d)
	defer stop()

	sendWithRetry(t, sock, "toggle") // -> Recording
	waitForState(t, sock, "recording")

	// Allow level monitor ticker to fire
	time.Sleep(100 * time.Millisecond)

	levels := ov.Levels()
	hasNonZero := false
	for _, l := range levels {
		if l > 0.5 {
			hasNonZero = true
			break
		}
	}
	if !hasNonZero {
		t.Fatalf("expected overlay to receive active audio level updates during recording, got: %v", levels)
	}

	sendWithRetry(t, sock, "toggle") // -> Transcribing -> Idle
	waitForState(t, sock, "idle")

	if last := ov.LastLevel(); last != 0.0 {
		t.Errorf("expected level to reset to 0.0 on idle, got %v", last)
	}
}

func TestStartAndStopTransitions(t *testing.T) {
	out := &output.Mock{}
	d, sock := newTestDaemon(t, func(c *Config) { c.Output = out })
	stop := runDaemon(t, d)
	defer stop()

	// start in Idle -> transitions to Recording
	resp := sendWithRetry(t, sock, "start")
	if resp.State != "recording" {
		t.Fatalf("start in idle returned state %q, want recording", resp.State)
	}
	waitForState(t, sock, "recording")

	// stop in Recording -> transitions to Transcribing
	resp = sendWithRetry(t, sock, "stop")
	if resp.State != "transcribing" {
		t.Fatalf("stop in recording returned state %q, want transcribing", resp.State)
	}

	waitForState(t, sock, "idle")

	calls := out.Calls()
	if len(calls) != 1 || calls[0] != "hello world" {
		t.Fatalf("output.Calls = %v, want [\"hello world\"]", calls)
	}
}

type blockingTranscriber struct {
	started chan struct{}
	release chan struct{}
}

func (b *blockingTranscriber) Transcribe(ctx context.Context, wavPath string) (string, error) {
	select {
	case b.started <- struct{}{}:
	default:
	}
	<-b.release
	return "hello world", nil
}

// Start while recording is still a no-op. The change stacking ships is that
// start while *transcribing* opens a fresh recording rather than doing nothing;
// the earlier cycle keeps decoding and both transcripts come out in order.
func TestStartIdempotency(t *testing.T) {
	out := &output.Mock{}
	started := make(chan struct{}, 8)
	release := make(chan struct{})
	d, sock := newTestDaemon(t, func(c *Config) {
		c.Output = out
		c.Transcriber = &blockingTranscriber{started: started, release: release}
	})
	stop := runDaemon(t, d)
	defer stop()

	// Initial start: Idle -> Recording
	resp := sendWithRetry(t, sock, "start")
	if resp.State != "recording" {
		t.Fatalf("first start returned state %q, want recording", resp.State)
	}
	waitForState(t, sock, "recording")

	// Repeated start in Recording: no-op, stays recording
	resp = sendWithRetry(t, sock, "start")
	if resp.State != "recording" {
		t.Fatalf("second start in recording returned state %q, want recording", resp.State)
	}
	if got := sendWithRetry(t, sock, "status"); got.State != "recording" {
		t.Fatalf("status after second start = %q, want recording", got.State)
	}

	// Transition to Transcribing
	resp = sendWithRetry(t, sock, "stop")
	if resp.State != "transcribing" {
		t.Fatalf("stop returned state %q, want transcribing", resp.State)
	}

	// Wait until Transcribe is actually executing in the background goroutine
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("transcription never started")
	}

	// Start while Transcribing starts a new recording: the stack.
	resp = sendWithRetry(t, sock, "start")
	if resp.State != "recording" {
		t.Fatalf("start while transcribing returned state %q, want recording", resp.State)
	}
	if got := sendWithRetry(t, sock, "status"); got.State != "recording" {
		t.Fatalf("status while recording over a pending cycle = %q, want recording", got.State)
	}

	// Stopping the second recording queues it behind the first.
	resp = sendWithRetry(t, sock, "stop")
	if resp.State != "transcribing" {
		t.Fatalf("stop of the stacked recording returned state %q, want transcribing", resp.State)
	}

	// Unblock both transcriptions.
	close(release)

	waitForState(t, sock, "idle")

	// Both completions were typed, in spoken order.
	calls := out.Calls()
	if len(calls) != 2 || calls[0] != "hello world" || calls[1] != "hello world" {
		t.Fatalf("output.Calls = %v, want two \"hello world\"", calls)
	}
}

func TestStopIdempotency(t *testing.T) {
	out := &output.Mock{}
	started := make(chan struct{}, 8)
	release := make(chan struct{})
	d, sock := newTestDaemon(t, func(c *Config) {
		c.Output = out
		c.Transcriber = &blockingTranscriber{started: started, release: release}
	})
	stop := runDaemon(t, d)
	defer stop()

	// Stop in Idle: no-op, stays idle
	resp := sendWithRetry(t, sock, "stop")
	if resp.State != "idle" {
		t.Fatalf("stop in idle returned state %q, want idle", resp.State)
	}
	if got := sendWithRetry(t, sock, "status"); got.State != "idle" {
		t.Fatalf("status after stop in idle = %q, want idle", got.State)
	}
	if calls := out.Calls(); len(calls) != 0 {
		t.Fatalf("unexpected output calls after stop in idle: %v", calls)
	}

	// Start -> Recording
	resp = sendWithRetry(t, sock, "start")
	if resp.State != "recording" {
		t.Fatalf("start returned state %q, want recording", resp.State)
	}
	waitForState(t, sock, "recording")

	// Stop -> Transcribing
	resp = sendWithRetry(t, sock, "stop")
	if resp.State != "transcribing" {
		t.Fatalf("stop in recording returned state %q, want transcribing", resp.State)
	}

	// Wait until Transcribe is executing
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("transcription never started")
	}

	// Stop while Transcribing: no-op, stays transcribing
	resp = sendWithRetry(t, sock, "stop")
	if resp.State != "transcribing" {
		t.Fatalf("stop in transcribing returned state %q, want transcribing", resp.State)
	}
	if got := sendWithRetry(t, sock, "status"); got.State != "transcribing" {
		t.Fatalf("status while transcribing = %q, want transcribing", got.State)
	}

	// Unblock transcription
	close(release)

	waitForState(t, sock, "idle")

	// Stop after returning to Idle: no-op, stays idle
	resp = sendWithRetry(t, sock, "stop")
	if resp.State != "idle" {
		t.Fatalf("stop after idle returned state %q, want idle", resp.State)
	}

	calls := out.Calls()
	if len(calls) != 1 || calls[0] != "hello world" {
		t.Fatalf("output.Calls = %v, want [\"hello world\"]", calls)
	}
}

func TestStreamingTokenUpdatesDuringRecording(t *testing.T) {
	streamTx := speech.NewMockStreamTranscriber("final transcript", "hel", "hello", "hello world")
	rec := &audio.MockRecorder{
		FixturePath: "/tmp/fake.wav",
		ChunkData:   []byte{1, 2, 3, 4},
	}
	ov := &overlay.Mock{}
	out := &output.Mock{}

	d, sock := newTestDaemon(t, func(c *Config) {
		c.Recorder = rec
		c.Transcriber = streamTx
		c.Overlay = ov
		c.Output = out
	})
	stop := runDaemon(t, d)
	defer stop()

	// Toggle: Idle -> Recording
	sendWithRetry(t, sock, "toggle")
	waitForState(t, sock, "recording")

	// Wait for streaming loop ticker to fire and feed chunks
	deadline := time.Now().Add(1 * time.Second)
	hasTokens := false
	for time.Now().Before(deadline) {
		texts := ov.Texts()
		for _, txt := range texts {
			if txt == "hel" || txt == "hello" || txt == "hello world" {
				hasTokens = true
				break
			}
		}
		if hasTokens {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	if !hasTokens {
		t.Fatalf("overlay never received partial streaming tokens, overlay.Texts = %v", ov.Texts())
	}

	if chunks := streamTx.Chunks(); len(chunks) == 0 {
		t.Fatalf("streamTranscriber never received audio chunks")
	}

	// Toggle: Recording -> Transcribing -> Idle
	sendWithRetry(t, sock, "toggle")
	waitForState(t, sock, "idle")

	// Verify overlay text was cleared on completion
	if last := ov.LastText(); last != "" {
		t.Fatalf("expected overlay text to reset to \"\" on completion, got %q", last)
	}

	// Verify output dispatched the final transcript
	calls := out.Calls()
	if len(calls) != 1 || calls[0] != "final transcript" {
		t.Fatalf("output.Calls = %v, want [\"final transcript\"]", calls)
	}
}

func TestStreamingErrorResilience(t *testing.T) {
	streamTx := speech.NewMockStreamTranscriber("fallback transcript")
	streamTx.SetErrors(errors.New("stream start err"), errors.New("stream feed err"), errors.New("stream stop err"))
	rec := &audio.MockRecorder{
		FixturePath: "/tmp/fake.wav",
		ChunkData:   []byte{1, 2, 3, 4},
	}
	ov := &overlay.Mock{}
	out := &output.Mock{}

	d, sock := newTestDaemon(t, func(c *Config) {
		c.Recorder = rec
		c.Transcriber = streamTx
		c.Overlay = ov
		c.Output = out
	})
	stop := runDaemon(t, d)
	defer stop()

	// Should still cleanly transition to recording and back to idle despite streaming errors
	sendWithRetry(t, sock, "toggle")
	waitForState(t, sock, "recording")

	time.Sleep(80 * time.Millisecond)

	sendWithRetry(t, sock, "toggle")
	waitForState(t, sock, "idle")

	calls := out.Calls()
	if len(calls) != 1 || calls[0] != "fallback transcript" {
		t.Fatalf("output.Calls = %v, want [\"fallback transcript\"]", calls)
	}
}

// Streaming drives the overlay preview only. The final transcript is inserted
// once, when transcription completes — otherwise a streaming engine types
// every phrase as it is recognized and then the whole transcript again.
func TestStreamingDoesNotEmitOutput(t *testing.T) {
	out := &output.Mock{}
	d, sock := newTestDaemon(t, func(c *Config) {
		c.Output = out
		c.Transcriber = speech.NewMockStreamTranscriber("final transcript", "hel", "hello")
		c.Recorder = &audio.MockRecorder{FixturePath: "/tmp/fake.wav"}
		c.PreviewEnabled = true
	})
	stop := runDaemon(t, d)
	defer stop()

	sendWithRetry(t, sock, "toggle")
	waitForState(t, sock, "recording")
	time.Sleep(120 * time.Millisecond) // let the stream loop run
	if got := out.Calls(); len(got) != 0 {
		t.Fatalf("output emitted %d times during Recording, want 0: %v", len(got), got)
	}

	sendWithRetry(t, sock, "toggle")
	waitForState(t, sock, "idle")

	got := out.Calls()
	if len(got) != 1 {
		t.Fatalf("output emitted %d times over the cycle, want exactly 1: %v", len(got), got)
	}
	if got[0] != "final transcript" {
		t.Errorf("emitted %q, want the final transcript", got[0])
	}
}

// preview.enabled = false suppresses the live preview; the key is documented
// as meaningful and must actually gate something.
func TestPreviewDisabledSuppressesOverlayText(t *testing.T) {
	ov := &overlay.Noop{}
	d, sock := newTestDaemon(t, func(c *Config) {
		c.Overlay = ov
		c.Transcriber = speech.NewMockStreamTranscriber("final transcript", "hel", "hello")
		c.PreviewEnabled = false
	})
	stop := runDaemon(t, d)
	defer stop()

	sendWithRetry(t, sock, "toggle")
	waitForState(t, sock, "recording")
	time.Sleep(120 * time.Millisecond)

	for _, txt := range ov.Texts() {
		if txt != "" {
			t.Fatalf("preview.enabled = false still set overlay text %q, want none", txt)
		}
	}
}

// Capture has already stopped by the time Transcribing begins, so media must
// come back up then rather than at the end of the tail.
func TestDuckingRestoresOnEnteringTranscribing(t *testing.T) {
	ducker := &audio.MockDucker{}
	d, sock := newTestDaemon(t, func(c *Config) {
		c.Ducker = ducker
		c.Transcriber = &speech.Mock{Text: "hello world", Delay: 300 * time.Millisecond}
	})
	stop := runDaemon(t, d)
	defer stop()

	sendWithRetry(t, sock, "toggle")
	waitForState(t, sock, "recording")
	d.waitDucking()
	if !ducker.IsDucked() {
		t.Fatalf("ducker should be ducked while Recording")
	}

	sendWithRetry(t, sock, "toggle")
	waitForState(t, sock, "transcribing")
	d.waitDucking()
	if ducker.IsDucked() {
		t.Fatalf("ducker should be restored on entering Transcribing, not held through the tail")
	}
}

// Every completed transcript is recorded before it is typed, so text that never
// reaches the focused window can still be recovered.
func TestTranscriptIsRecordedToHistory(t *testing.T) {
	dir := t.TempDir()
	store := &history.Store{Path: filepath.Join(dir, "history.jsonl")}
	d, sock := newTestDaemon(t, func(c *Config) {
		c.History = store
		c.Transcriber = &speech.Mock{Text: "recover me"}
	})
	stop := runDaemon(t, d)
	defer stop()

	sendWithRetry(t, sock, "toggle")
	waitForState(t, sock, "recording")
	sendWithRetry(t, sock, "toggle")
	waitForState(t, sock, "idle")

	got, err := store.Recent(0)
	if err != nil {
		t.Fatalf("Recent: %v", err)
	}
	if len(got) != 1 || got[0].Text != "recover me" {
		t.Fatalf("history = %v, want one entry %q", got, "recover me")
	}
}

// Output failure is exactly when recovery matters, so the record must already
// be on disk by then.
func TestTranscriptRecordedEvenWhenOutputFails(t *testing.T) {
	dir := t.TempDir()
	store := &history.Store{Path: filepath.Join(dir, "history.jsonl")}
	d, sock := newTestDaemon(t, func(c *Config) {
		c.History = store
		c.Output = &output.Mock{Err: errors.New("no window focused")}
		c.Transcriber = &speech.Mock{Text: "lost text"}
	})
	stop := runDaemon(t, d)
	defer stop()

	sendWithRetry(t, sock, "toggle")
	waitForState(t, sock, "recording")
	sendWithRetry(t, sock, "toggle")
	waitForState(t, sock, "idle")

	got, err := store.Recent(0)
	if err != nil {
		t.Fatalf("Recent: %v", err)
	}
	if len(got) != 1 || got[0].Text != "lost text" {
		t.Fatalf("history = %v, want the transcript recorded despite output failure", got)
	}
}

func TestOutputFailureShowsErrorOverlay(t *testing.T) {
	t.Run("with history saved", func(t *testing.T) {
		dir := t.TempDir()
		store := &history.Store{Path: filepath.Join(dir, "history.jsonl")}
		ov := &overlay.Noop{}
		d, sock := newTestDaemon(t, func(c *Config) {
			c.History = store
			c.Overlay = ov
			c.ErrorDuration = 30 * time.Millisecond
			c.Output = &output.Mock{Err: errors.New("wl-copy failed")}
			c.Transcriber = &speech.Mock{Text: "lost text"}
		})
		stop := runDaemon(t, d)
		defer stop()

		sendWithRetry(t, sock, "toggle")
		waitForState(t, sock, "recording")
		sendWithRetry(t, sock, "toggle")
		waitForState(t, sock, "idle")

		hasError := false
		for _, v := range ov.Calls() {
			if v == overlay.Error {
				hasError = true
				break
			}
		}
		if !hasError {
			t.Fatalf("expected overlay to show Error on output failure, got calls: %v", ov.Calls())
		}
		hasMsg := false
		for _, txt := range ov.Texts() {
			if strings.Contains(txt, "Output failed") && strings.Contains(txt, "mavor history") {
				hasMsg = true
				break
			}
		}
		if !hasMsg {
			t.Fatalf("expected overlay text mentioning output failure and mavor history, got: %v", ov.Texts())
		}

		// Error pill must auto-clear to Hidden after ErrorDuration.
		deadline := time.Now().Add(time.Second)
		for time.Now().Before(deadline) {
			calls := ov.Calls()
			if len(calls) > 0 && calls[len(calls)-1] == overlay.Hidden {
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
		t.Fatalf("overlay did not clear to Hidden after errorDuration; calls = %v", ov.Calls())
	})

	t.Run("without history", func(t *testing.T) {
		ov := &overlay.Noop{}
		d, sock := newTestDaemon(t, func(c *Config) {
			c.History = nil
			c.Overlay = ov
			c.ErrorDuration = 30 * time.Millisecond
			c.Output = &output.Mock{Err: errors.New("wl-copy failed")}
			c.Transcriber = &speech.Mock{Text: "lost text"}
		})
		stop := runDaemon(t, d)
		defer stop()

		sendWithRetry(t, sock, "toggle")
		waitForState(t, sock, "recording")
		sendWithRetry(t, sock, "toggle")
		waitForState(t, sock, "idle")

		hasMsg := false
		for _, txt := range ov.Texts() {
			if strings.Contains(txt, "Output failed: wl-copy failed") {
				hasMsg = true
				break
			}
		}
		if !hasMsg {
			t.Fatalf("expected overlay text with error detail, got: %v", ov.Texts())
		}
	})
}

// Whisper decodes near-silence to a non-speech annotation rather than to
// nothing, so "[BLANK_AUDIO]" arrives as an ordinary non-empty transcript. It
// must not be typed into the focused window, and it must not take up a slot in
// the recovery log either — there is nothing there to recover.
func TestNonSpeechMarkerIsNeverTypedOrRecorded(t *testing.T) {
	for _, marker := range []string{"[BLANK_AUDIO]", "(machine whirring)", "*coughs*", "[MUSIC]"} {
		t.Run(marker, func(t *testing.T) {
			dir := t.TempDir()
			store := &history.Store{Path: filepath.Join(dir, "history.jsonl")}
			out := &output.Mock{}
			d, sock := newTestDaemon(t, func(c *Config) {
				c.History = store
				c.Output = out
				c.Transcriber = &speech.Mock{Text: marker}
			})
			stop := runDaemon(t, d)
			defer stop()

			sendWithRetry(t, sock, "toggle")
			waitForState(t, sock, "recording")
			sendWithRetry(t, sock, "toggle")
			waitForState(t, sock, "idle")

			if calls := out.Calls(); len(calls) != 0 {
				t.Errorf("typed %q, want nothing emitted", calls)
			}
			got, err := store.Recent(0)
			if err != nil {
				t.Fatalf("Recent: %v", err)
			}
			if len(got) != 0 {
				t.Errorf("history = %v, want no entry recorded", got)
			}
		})
	}
}

// A marker sitting inside otherwise real speech is cut out, and what the user
// actually said is typed and recorded without it.
func TestNonSpeechMarkerIsStrippedFromRealSpeech(t *testing.T) {
	dir := t.TempDir()
	store := &history.Store{Path: filepath.Join(dir, "history.jsonl")}
	out := &output.Mock{}
	d, sock := newTestDaemon(t, func(c *Config) {
		c.History = store
		c.Output = out
		c.Transcriber = &speech.Mock{Text: "commit the fix (keyboard clacking) and push"}
	})
	stop := runDaemon(t, d)
	defer stop()

	sendWithRetry(t, sock, "toggle")
	waitForState(t, sock, "recording")
	sendWithRetry(t, sock, "toggle")
	waitForState(t, sock, "idle")

	const want = "commit the fix and push"
	if calls := out.Calls(); len(calls) != 1 || calls[0] != want {
		t.Errorf("typed %q, want [%q]", calls, want)
	}
	got, err := store.Recent(0)
	if err != nil {
		t.Fatalf("Recent: %v", err)
	}
	if len(got) != 1 || got[0].Text != want {
		t.Errorf("history = %v, want one entry %q", got, want)
	}
}

// whisper-cli writes one line per ~30 second window, so any dictation longer
// than that arrives as a multi-line transcript. Emit flattens it before typing,
// which left the history log holding a shape that was never typed — and
// recovering it pasted line breaks the user never dictated.
func TestHistoryRecordsTheTextThatWasTyped(t *testing.T) {
	dir := t.TempDir()
	store := &history.Store{Path: filepath.Join(dir, "history.jsonl")}
	out := &output.Mock{}
	d, sock := newTestDaemon(t, func(c *Config) {
		c.History = store
		c.Output = out
		c.Transcriber = &speech.Mock{Text: "first window of speech.\nsecond window of speech."}
	})
	stop := runDaemon(t, d)
	defer stop()

	sendWithRetry(t, sock, "toggle")
	waitForState(t, sock, "recording")
	sendWithRetry(t, sock, "toggle")
	waitForState(t, sock, "idle")

	const want = "first window of speech. second window of speech."
	got, err := store.Recent(0)
	if err != nil {
		t.Fatalf("Recent: %v", err)
	}
	if len(got) != 1 || got[0].Text != want {
		t.Fatalf("history = %q, want the flattened transcript %q", got, want)
	}
	if calls := out.Calls(); len(calls) != 1 || calls[0] != want {
		t.Errorf("typed %q, want %q — history and output must agree", calls, want)
	}
}
