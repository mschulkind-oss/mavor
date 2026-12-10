package daemon

import (
	"context"
	"io"
	"log/slog"
	"path/filepath"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/mschulkind-oss/mavor/internal/audio"
	"github.com/mschulkind-oss/mavor/internal/ipc"
	"github.com/mschulkind-oss/mavor/internal/output"
	"github.com/mschulkind-oss/mavor/internal/overlay"
	"github.com/mschulkind-oss/mavor/internal/speech"
)

type gatedDucker struct {
	mu             sync.Mutex
	events         []string
	duckEntered    chan struct{}
	duckRelease    chan struct{}
	restoreEntered chan struct{}
	restoreRelease chan struct{}
	duckDelay      time.Duration
	restoreDelay   time.Duration
}

func (g *gatedDucker) Duck() error {
	g.mu.Lock()
	g.events = append(g.events, "duck")
	entered := g.duckEntered
	release := g.duckRelease
	delay := g.duckDelay
	g.mu.Unlock()
	if entered != nil {
		select {
		case <-entered:
		default:
			close(entered)
		}
	}
	if release != nil {
		<-release
	}
	if delay > 0 {
		time.Sleep(delay)
	}
	return nil
}

func (g *gatedDucker) Restore() error {
	g.mu.Lock()
	g.events = append(g.events, "restore")
	entered := g.restoreEntered
	release := g.restoreRelease
	delay := g.restoreDelay
	g.mu.Unlock()
	if entered != nil {
		select {
		case <-entered:
		default:
			close(entered)
		}
	}
	if release != nil {
		<-release
	}
	if delay > 0 {
		time.Sleep(delay)
	}
	return nil
}

func (g *gatedDucker) Events() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]string(nil), g.events...)
}

type signalTranscriber struct {
	started chan struct{}
	text    string
}

func (s *signalTranscriber) Transcribe(context.Context, string) (string, error) {
	select {
	case <-s.started:
	default:
		close(s.started)
	}
	return s.text, nil
}

// Start must launch capture and reply immediately even when Duck() is blocked on
// a slow sound server or unreachable OSC mixer.
func TestStartRecordingDoesNotWaitForSlowDuck(t *testing.T) {
	ducker := &gatedDucker{
		duckEntered: make(chan struct{}),
		duckRelease: make(chan struct{}),
	}
	d, sock := newTestDaemon(t, func(c *Config) {
		c.Ducker = ducker
	})
	stop := runDaemon(t, d)
	defer func() {
		close(ducker.duckRelease)
		stop()
	}()

	resp := sendWithRetry(t, sock, "start")
	if resp.State != "recording" || !resp.Recording {
		t.Fatalf("start returned %+v while Duck() is blocked, want recording", resp)
	}

	// Confirm Duck() is running concurrently in the background.
	select {
	case <-ducker.duckEntered:
	case <-time.After(time.Second):
		t.Fatal("Duck() was not launched asynchronously")
	}
}

// Stop must hand the flushed recording to the transcription worker immediately
// without waiting for Restore() to finish.
func TestStopRecordingDoesNotWaitForSlowRestore(t *testing.T) {
	ducker := &gatedDucker{
		restoreEntered: make(chan struct{}),
		restoreRelease: make(chan struct{}),
	}
	tr := &signalTranscriber{started: make(chan struct{}), text: "hello"}
	d, sock := newTestDaemon(t, func(c *Config) {
		c.Ducker = ducker
		c.Transcriber = tr
	})
	stop := runDaemon(t, d)
	defer func() {
		close(ducker.restoreRelease)
		stop()
	}()

	sendWithRetry(t, sock, "start")
	waitForState(t, sock, "recording")

	sendWithRetry(t, sock, "stop")

	// Transcription must start even though Restore() is still blocked.
	select {
	case <-tr.started:
	case <-time.After(time.Second):
		t.Fatal("transcription waited on blocked Restore()")
	}
	select {
	case <-ducker.restoreEntered:
	case <-time.After(time.Second):
		t.Fatal("Restore() was not launched asynchronously")
	}
}

// Rapid start/stop cycles must never reorder Restore ahead of Duck, even when
// Duck takes longer than the whole dictation.
func TestRapidStartStopPreservesDuckRestoreFIFO(t *testing.T) {
	ducker := &gatedDucker{
		duckDelay:    25 * time.Millisecond,
		restoreDelay: 10 * time.Millisecond,
	}
	d, sock := newTestDaemon(t, func(c *Config) {
		c.Ducker = ducker
		c.Transcriber = &speech.Mock{Text: "ok"}
	})
	stop := runDaemon(t, d)
	defer stop()

	const cycles = 3
	for range cycles {
		sendWithRetry(t, sock, "start")
		sendWithRetry(t, sock, "stop")
	}
	waitForState(t, sock, "idle")
	d.waitDucking()

	want := []string{"duck", "restore", "duck", "restore", "duck", "restore"}
	if got := ducker.Events(); !reflect.DeepEqual(got, want) {
		t.Fatalf("duck/restore order = %v, want %v", got, want)
	}
}

// Shutdown while recording must wait for an in-flight Duck() and then run
// Restore() before Run() returns, so audio is never left muted.
func TestShutdownDrainsInFlightDuckAndRestores(t *testing.T) {
	ducker := &gatedDucker{
		duckEntered: make(chan struct{}),
		duckRelease: make(chan struct{}),
	}
	d, sock := newTestDaemon(t, func(c *Config) {
		c.Ducker = ducker
	})
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- d.Run(ctx) }()

	sendWithRetry(t, sock, "start")
	select {
	case <-ducker.duckEntered:
	case <-time.After(time.Second):
		t.Fatal("Duck() never started")
	}

	cancel()
	// Run must wait for the in-flight Duck() + shutdown Restore() before returning.
	select {
	case err := <-done:
		t.Fatalf("Run() returned early (%v) while Duck() was still in flight", err)
	case <-time.After(30 * time.Millisecond):
	}

	close(ducker.duckRelease)
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Run() did not finish after releasing Duck()")
	}

	want := []string{"duck", "restore"}
	if got := ducker.Events(); !reflect.DeepEqual(got, want) {
		t.Fatalf("shutdown duck/restore order = %v, want %v", got, want)
	}
}

// BenchmarkRecordingOnsetWithSlowDuck measures hotkey IPC -> recording onset
// when ducking takes 50ms. Because ducking is decoupled onto the ordered async
// queue, onset latency stays sub-millisecond regardless of ducker speed.
func BenchmarkRecordingOnsetWithSlowDuck(b *testing.B) {
	ducker := &gatedDucker{duckDelay: 50 * time.Millisecond}
	sock := filepath.Join(b.TempDir(), "mavor.sock")
	d := New(Config{
		Socket:        sock,
		Recorder:      &audio.MockRecorder{FixturePath: "/tmp/fake.wav"},
		Transcriber:   &speech.Mock{Text: "hi"},
		Output:        &output.Mock{},
		Overlay:       &overlay.Noop{},
		Ducker:        ducker,
		Logger:        slog.New(slog.NewTextHandler(io.Discard, nil)),
		ErrorDuration: time.Millisecond,
	})
	ctx, cancel := context.WithCancel(b.Context())
	done := make(chan error, 1)
	go func() { done <- d.Run(ctx) }()
	defer func() {
		cancel()
		<-done
	}()

	// Wait for socket readiness.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := ipc.Send(sock, ipc.Request{Action: "status"}, time.Second); err == nil {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		resp, err := ipc.Send(sock, ipc.Request{Action: "start"}, 2*time.Second)
		if err != nil || resp.State != "recording" {
			b.Fatalf("start: resp=%+v err=%v", resp, err)
		}
		b.StopTimer()
		if _, err := ipc.Send(sock, ipc.Request{Action: "stop"}, 2*time.Second); err != nil {
			b.Fatalf("stop: %v", err)
		}
		d.waitDucking()
		b.StartTimer()
	}
}
