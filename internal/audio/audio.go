// Package audio captures speech from a PulseAudio/PipeWire source via parec.
// The Recorder interface keeps the daemon's state machine agnostic to the
// real capture process — tests use a Mock that returns canned WAV fixtures.
//
// Architecture and invariants: docs/reference/how-mavor-works.md
package audio

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

type Recorder interface {
	// Start begins capturing audio. Cancelling ctx is equivalent to Stop().
	// Returns an error if a capture is already in progress.
	Start(ctx context.Context) error
	// Stop ends the current capture and returns the path to the written
	// WAV file. Calling Stop without a prior Start returns an error.
	Stop() (wavPath string, err error)
	// Level returns the current instantaneous audio RMS energy level [0.0, 1.0].
	Level() float64
}

// ChunkReader is an optional interface implemented by Recorders that can
// stream newly captured raw PCM audio chunks while capture is in progress.
type ChunkReader interface {
	// ReadChunk returns raw PCM audio bytes captured since the last call.
	ReadChunk() ([]byte, error)
}

// ExitWatcher is an optional interface implemented by Recorders that can
// notify the daemon immediately when the underlying capture process exits
// before Stop() is called (for example, ENOSPC on open/write or PipeWire death).
type ExitWatcher interface {
	// UnexpectedExit returns a channel that receives one error if the active
	// capture exits prematurely, and is closed when capture ends.
	UnexpectedExit() <-chan error
}

// CommandFunc builds the exec.Cmd that captures audio to outPath. Injected
// so tests can substitute a fake recorder (e.g. shell that copies a fixture).
type CommandFunc func(outPath string) *exec.Cmd

// DefaultCommand builds the parec invocation we use in production. 16 kHz
// mono s16le matches whisper's native input format, so no transcoding is
// needed before passing the WAV to whisper-cli.
func DefaultCommand(outPath string) *exec.Cmd {
	return exec.Command(
		"parec",
		"--format=s16le",
		"--rate=16000",
		"--channels=1",
		"--file-format=wav",
		outPath,
	)
}

type captureProcess struct {
	cmd            *exec.Cmd
	stderr         *bytes.Buffer
	outPath        string
	started        time.Time
	done           chan struct{}
	waitErr        error
	stopping       atomic.Bool
	unexpectedExit chan error
}

type ParecRecorder struct {
	dir         string                 // fallback directory where WAV files land
	selectDir   func() (string, error) // optional dynamic dir selector per Start()
	build       CommandFunc            // overridable for tests
	logger      *slog.Logger
	mu          sync.Mutex
	proc        *captureProcess
	outPath     string
	readOffset  int64
	stopMonitor chan struct{}
	level       atomic.Uint64
}

func NewParecRecorder(dir string) *ParecRecorder {
	return &ParecRecorder{dir: dir, build: DefaultCommand, logger: slog.Default()}
}

// SetDirSelector configures a callback that picks the recording directory on
// each Start(). Used in production to check free space and fall back away from
// a full /tmp dynamically over a long-lived daemon session.
func (r *ParecRecorder) SetDirSelector(fn func() (string, error)) {
	r.mu.Lock()
	r.selectDir = fn
	r.mu.Unlock()
}

// UnexpectedExit implements ExitWatcher. It returns the channel for the active
// capture, or nil if no capture is currently running.
func (r *ParecRecorder) UnexpectedExit() <-chan error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.proc == nil {
		return nil
	}
	return r.proc.unexpectedExit
}

// SetLogger swaps the logger used for verbose diagnostics. Set to a
// no-op handler in tests if you want to silence output.
func (r *ParecRecorder) SetLogger(l *slog.Logger) { r.logger = l }

// SetCommand overrides the command builder. Test-only entry point.
func (r *ParecRecorder) SetCommand(fn CommandFunc) {
	r.build = fn
}

func (r *ParecRecorder) setLevel(lvl float64) {
	r.level.Store(math.Float64bits(lvl))
}

// SetLevel overrides the current level. Test-friendly helper.
func (r *ParecRecorder) SetLevel(lvl float64) {
	r.setLevel(lvl)
}

// Level returns the instantaneous audio energy level [0.0, 1.0].
func (r *ParecRecorder) Level() float64 {
	r.mu.Lock()
	started := r.proc != nil
	r.mu.Unlock()
	if !started {
		return 0.0
	}
	return math.Float64frombits(r.level.Load())
}

func (r *ParecRecorder) monitorLevel(outPath string, stop chan struct{}) {
	ticker := time.NewTicker(30 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-stop:
			return
		case <-ticker.C:
			samples, err := ReadRecentSamples(outPath, FrameSamples)
			if err == nil && len(samples) > 0 {
				rms := CalculateRMS(samples)
				r.setLevel(rms)
			}
		}
	}
}

func (r *ParecRecorder) Start(ctx context.Context) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.proc != nil {
		return errors.New("audio: capture already in progress")
	}
	dir := r.dir
	if r.selectDir != nil {
		selected, err := r.selectDir()
		if err != nil {
			return fmt.Errorf("audio: select recording dir: %w", err)
		}
		dir = selected
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("audio: mkdir %s: %w", dir, err)
	}
	out := filepath.Join(dir, fmt.Sprintf("rec-%d.wav", time.Now().UnixNano()))
	cmd := r.build(out)
	stderr := &bytes.Buffer{}
	cmd.Stderr = stderr
	r.logger.Info("audio: launching capture",
		"argv", cmd.Args,
		"pulse_source", os.Getenv("PULSE_SOURCE"),
		"out", out,
	)
	if err := cmd.Start(); err != nil {
		r.logger.Error("audio: parec start failed", "err", err, "argv", cmd.Args)
		return fmt.Errorf("audio: start: %w", err)
	}
	proc := &captureProcess{
		cmd:            cmd,
		stderr:         stderr,
		outPath:        out,
		started:        time.Now(),
		done:           make(chan struct{}),
		unexpectedExit: make(chan error, 1),
	}
	// 0, not 44: the real offset is read from the file's own header on the
	// first chunk, once parec has written one. See WAVDataOffset.
	r.proc, r.outPath, r.readOffset = proc, out, 0
	stopMon := make(chan struct{})
	r.stopMonitor = stopMon
	go r.monitorLevel(out, stopMon)
	r.logger.Info("audio: parec running", "pid", cmd.Process.Pid)

	// Reap parec in one place so we can surface an immediate or mid-recording
	// exit (e.g. ENOSPC on open/write) without waiting for the user to stop.
	go func() {
		err := cmd.Wait()
		proc.waitErr = err
		close(proc.done)
		if !proc.stopping.Load() {
			exitCode := 0
			var exitErr *exec.ExitError
			if errors.As(err, &exitErr) {
				exitCode = exitErr.ExitCode()
			}
			msg := strings.TrimSpace(truncate(stderr.String(), 500))
			if msg != "" {
				proc.unexpectedExit <- fmt.Errorf("audio: recorder exited unexpectedly (exit=%d): %s", exitCode, msg)
			} else if err != nil {
				proc.unexpectedExit <- fmt.Errorf("audio: recorder exited unexpectedly: %w", err)
			} else {
				proc.unexpectedExit <- errors.New("audio: recorder exited unexpectedly")
			}
		}
		close(proc.unexpectedExit)
	}()

	// Cancelling ctx is equivalent to calling Stop. Select on proc.done so
	// this goroutine exits promptly when capture finishes normally.
	if ctx != nil {
		go func() {
			select {
			case <-ctx.Done():
				proc.stopping.Store(true)
				r.signalCmd(proc.cmd, syscall.SIGINT)
			case <-proc.done:
			}
		}()
	}
	return nil
}

// ReadChunk returns raw PCM bytes appended to the active recording WAV since last read.
func (r *ParecRecorder) ReadChunk() ([]byte, error) {
	r.mu.Lock()
	out := r.outPath
	offset := r.readOffset
	r.mu.Unlock()

	if out == "" {
		return nil, nil
	}

	f, err := os.Open(out)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	stat, err := f.Stat()
	if err != nil {
		return nil, err
	}

	size := stat.Size()

	// Where the samples start is a property of the file, not a constant.
	// Until parec has written enough for the header to be parseable there is
	// nothing to read anyway.
	dataAt, err := WAVDataOffset(f)
	if err != nil {
		return nil, nil
	}
	if offset < dataAt {
		offset = dataAt
	}
	if size <= dataAt || size <= offset {
		return nil, nil
	}

	bytesToRead := size - offset
	buf := make([]byte, bytesToRead)
	n, err := f.ReadAt(buf, offset)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}

	r.mu.Lock()
	r.readOffset = offset + int64(n)
	r.mu.Unlock()

	return buf[:n], nil
}

func (r *ParecRecorder) Stop() (string, error) {
	r.mu.Lock()
	proc := r.proc
	stopMon := r.stopMonitor
	r.proc, r.outPath, r.readOffset, r.stopMonitor = nil, "", 0, nil
	r.setLevel(0.0)
	r.mu.Unlock()
	if stopMon != nil {
		close(stopMon)
	}
	if proc == nil {
		return "", errors.New("audio: not started")
	}
	cmd, out, stderr, started := proc.cmd, proc.outPath, proc.stderr, proc.started
	proc.stopping.Store(true)
	r.logger.Info("audio: stopping capture (SIGINT to parec)",
		"pid", cmd.Process.Pid, "elapsed_ms", time.Since(started).Milliseconds())
	// SIGINT lets parec flush its WAV header. SIGKILL would leave a truncated
	// file that whisper can't read. Only signal if not already reaped.
	select {
	case <-proc.done:
	default:
		r.signalCmd(cmd, syscall.SIGINT)
		<-proc.done
	}
	waitErr := proc.waitErr
	exitCode := 0
	var exitErr *exec.ExitError
	if errors.As(waitErr, &exitErr) {
		exitCode = exitErr.ExitCode()
	}
	stderrBytes := []byte(nil)
	if stderr != nil {
		stderrBytes = stderr.Bytes()
	}
	size := int64(-1)
	if fi, err := os.Stat(out); err == nil {
		size = fi.Size()
	}
	r.logger.Info("audio: parec exited",
		"exit_code", exitCode,
		"wait_err", fmt.Sprint(waitErr),
		"wav_path", out,
		"wav_size", size,
		"stderr", truncate(string(stderrBytes), 2000),
	)
	if waitErr != nil && !errors.As(waitErr, &exitErr) {
		return "", fmt.Errorf("audio: wait: %w", waitErr)
	}
	if size <= 0 {
		return "", fmt.Errorf("audio: empty WAV at %s (parec exit=%d, stderr=%q)", out, exitCode, truncate(string(stderrBytes), 500))
	}
	return out, nil
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

func (r *ParecRecorder) signalCmd(cmd *exec.Cmd, sig os.Signal) {
	if cmd.Process != nil {
		_ = cmd.Process.Signal(sig)
	}
}

// MockRecorder is the test-friendly implementation. Start/Stop just toggle a
// flag; Stop returns FixturePath. Useful for unit-testing the daemon's
// orchestration without needing PipeWire running.
type MockRecorder struct {
	FixturePath string
	LevelVal    float64
	ChunkData   []byte
	Chunks      [][]byte
	chunkIdx    int
	mu          sync.Mutex
	started     bool
}

func (m *MockRecorder) SetLevel(lvl float64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.LevelVal = lvl
}

func (m *MockRecorder) Level() float64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.started {
		return 0.0
	}
	return m.LevelVal
}

func (m *MockRecorder) SetChunks(chunks ...[]byte) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.Chunks = chunks
	m.chunkIdx = 0
}

func (m *MockRecorder) SetChunkData(data []byte) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ChunkData = data
}

func (m *MockRecorder) ReadChunk() ([]byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.started {
		return nil, nil
	}
	if len(m.Chunks) > 0 {
		if m.chunkIdx < len(m.Chunks) {
			c := m.Chunks[m.chunkIdx]
			m.chunkIdx++
			return c, nil
		}
		return nil, nil
	}
	if len(m.ChunkData) > 0 {
		return m.ChunkData, nil
	}
	return []byte{0, 0, 0, 0}, nil
}

func (m *MockRecorder) Start(context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.started {
		return errors.New("audio: capture already in progress")
	}
	m.started = true
	m.chunkIdx = 0
	return nil
}

func (m *MockRecorder) Stop() (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.started {
		return "", errors.New("audio: not started")
	}
	m.started = false
	return m.FixturePath, nil
}
