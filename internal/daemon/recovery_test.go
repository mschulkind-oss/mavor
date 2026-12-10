package daemon

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/mavor/internal/audio"
	"github.com/mschulkind-oss/mavor/internal/overlay"
	"github.com/mschulkind-oss/mavor/internal/speech"
	"github.com/mschulkind-oss/mavor/internal/state"
)

func TestDaemonAbortsImmediatelyWhenRecorderExitsUnexpectedly(t *testing.T) {
	rec := audio.NewParecRecorder(t.TempDir())
	rec.SetCommand(func(string) *exec.Cmd {
		return exec.Command("sh", "-c", `echo "open(): No space left on device" >&2; exit 1`)
	})

	ov := &overlay.Mock{}
	ducker := &audio.MockDucker{}
	d, sock := newTestDaemon(t, func(c *Config) {
		c.Recorder = rec
		c.Overlay = ov
		c.Ducker = ducker
		c.ErrorDuration = 20 * time.Millisecond
	})

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- d.Run(ctx) }()

	// Start recording — parec exits immediately with ENOSPC.
	sendWithRetry(t, sock, "start")

	// Daemon must automatically transition back to idle without the user
	// pressing stop, restore ducking, and show the error on the overlay.
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if d.machine.State() == state.Idle {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if got := d.machine.State(); got != state.Idle {
		t.Fatalf("daemon stayed in state %v after recorder exited unexpectedly, want idle", got)
	}

	var sawErrorText bool
	for _, txt := range ov.Texts() {
		if strings.Contains(txt, "No space left on device") {
			sawErrorText = true
			break
		}
	}
	if !sawErrorText {
		t.Errorf("overlay never showed recorder exit error; texts = %v", ov.Texts())
	}
	d.waitDucking()
	if ducker.IsDucked() {
		t.Errorf("expected ducking to be restored after unexpected recorder exit")
	}

	cancel()
	if err := <-done; err != nil {
		t.Fatalf("Run: %v", err)
	}
}

func TestDaemonPreservesRecordingOnTranscribeFailure(t *testing.T) {
	wavDir := t.TempDir()
	wav := filepath.Join(wavDir, "rec-12345.wav")
	if err := os.WriteFile(wav, []byte("RIFF....WAVEfake-audio"), 0o644); err != nil {
		t.Fatal(err)
	}
	failedDir := filepath.Join(t.TempDir(), "failed-recordings")
	ov := &overlay.Mock{}

	d, sock := newTestDaemon(t, func(c *Config) {
		c.Recorder = &audio.MockRecorder{FixturePath: wav}
		c.Transcriber = &speech.Mock{Err: errors.New("whisper crashed")}
		c.Overlay = ov
		c.ErrorDuration = 10 * time.Millisecond
		c.FailedRecordingsDir = failedDir
	})

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- d.Run(ctx) }()

	sendWithRetry(t, sock, "start")
	sendWithRetry(t, sock, "stop")

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if d.machine.State() == state.Idle {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if got := d.machine.State(); got != state.Idle {
		t.Fatalf("state = %v, want idle", got)
	}

	saved := filepath.Join(failedDir, "rec-12345.wav")
	body, err := os.ReadFile(saved)
	if err != nil {
		t.Fatalf("expected failed recording to be preserved at %s: %v", saved, err)
	}
	if string(body) != "RIFF....WAVEfake-audio" {
		t.Errorf("preserved body = %q, want original WAV bytes", string(body))
	}
	if _, err := os.Stat(wav); !os.IsNotExist(err) {
		t.Errorf("original scratch WAV %s should have been moved away", wav)
	}

	cancel()
	if err := <-done; err != nil {
		t.Fatalf("Run: %v", err)
	}
}

func TestDaemonDeletesRecordingOnTranscribeSuccess(t *testing.T) {
	wavDir := t.TempDir()
	wav := filepath.Join(wavDir, "rec-ok.wav")
	if err := os.WriteFile(wav, []byte("RIFF....WAVEfake-audio"), 0o644); err != nil {
		t.Fatal(err)
	}
	failedDir := filepath.Join(t.TempDir(), "failed-recordings")

	d, sock := newTestDaemon(t, func(c *Config) {
		c.Recorder = &audio.MockRecorder{FixturePath: wav}
		c.Transcriber = &speech.Mock{Text: "hello world"}
		c.FailedRecordingsDir = failedDir
	})

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- d.Run(ctx) }()

	sendWithRetry(t, sock, "start")
	sendWithRetry(t, sock, "stop")

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if d.machine.State() == state.Idle {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}

	if _, err := os.Stat(wav); !os.IsNotExist(err) {
		t.Errorf("scratch WAV %s should be removed on success", wav)
	}
	if _, err := os.Stat(failedDir); !os.IsNotExist(err) {
		t.Errorf("failedRecordingsDir %s should not be created on success", failedDir)
	}

	cancel()
	if err := <-done; err != nil {
		t.Fatalf("Run: %v", err)
	}
}

func TestPruneFailedRecordingsKeepsNewest(t *testing.T) {
	dir := t.TempDir()
	base := time.Now().Add(-time.Hour)
	for i := 0; i < 15; i++ {
		p := filepath.Join(dir, fmt.Sprintf("rec-%02d.wav", i))
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		ts := base.Add(time.Duration(i) * time.Minute)
		if err := os.Chtimes(p, ts, ts); err != nil {
			t.Fatal(err)
		}
	}

	pruneFailedRecordings(dir, maxFailedRecordings)

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != maxFailedRecordings {
		t.Fatalf("len(entries) = %d, want %d", len(entries), maxFailedRecordings)
	}
	for i := 0; i < 5; i++ {
		old := filepath.Join(dir, fmt.Sprintf("rec-%02d.wav", i))
		if _, err := os.Stat(old); !os.IsNotExist(err) {
			t.Errorf("expected old recording %s to be pruned", old)
		}
	}
	for i := 5; i < 15; i++ {
		kept := filepath.Join(dir, fmt.Sprintf("rec-%02d.wav", i))
		if _, err := os.Stat(kept); err != nil {
			t.Errorf("expected recent recording %s to be kept: %v", kept, err)
		}
	}
}
