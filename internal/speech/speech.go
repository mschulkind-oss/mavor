// Package speech turns recorded audio into text. Transcriber is the one
// contract the daemon depends on, and Factory picks the implementation from
// configuration: an out-of-process whisper-cli, a warm whisper-server reached
// over HTTP or a Unix socket, or in-process sherpa-onnx recognizers. The
// interface also lets the daemon swap in a Mock for unit tests — deterministic
// text, no model load.
//
// Architecture and invariants: docs/reference/how-mavor-works.md
package speech

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/mschulkind-oss/mavor/internal/audio"
)

type Transcriber interface {
	// Transcribe runs the model against wavPath and returns the recognized
	// text, trimmed of leading/trailing whitespace. Cancelling ctx kills the
	// underlying process.
	Transcribe(ctx context.Context, wavPath string) (string, error)
}

// CommandFunc builds the exec.Cmd that runs whisper against wavPath. The
// command must write its result to wavPath + ".txt" (whisper-cli's `-otxt`
// behavior). Injected so tests can substitute a fake binary.
type CommandFunc func(ctx context.Context, model, wavPath string) *exec.Cmd

// WhisperOpts are the whisper.cpp invocation settings that come from
// configuration rather than from the recording.
type WhisperOpts struct {
	// Threads is the -t value; zero leaves whisper.cpp its own default.
	Threads int

	// NoGPU forces CPU execution (-ng).
	NoGPU bool

	// Prompt is the initial prompt (--prompt): the vocabulary, rendered as
	// text whisper reads as context preceding the audio. Empty means the
	// flag is not passed at all, which is what an unconfigured [vocabulary]
	// must produce — a prompt of punctuation biases towards punctuation.
	Prompt string
}

// DefaultCommand builds the whisper-cli invocation we use in production.
//
//	whisper-cli -m <model> -f <wav> -otxt -nt -np
//
// -otxt writes <wav>.txt; -nt suppresses timestamps; -np silences progress.
func DefaultCommand(ctx context.Context, model, wavPath string) *exec.Cmd {
	return DefaultCommandWithOpts(ctx, model, wavPath, WhisperOpts{})
}

// DefaultCommandWithOpts builds the whisper-cli invocation with a CPU thread
// count (-t), an optional GPU opt-out (-ng) and an optional initial prompt
// (--prompt).
//
// There is no layer-offload flag to pass. whisper.cpp uses whatever GPU
// backend its build loaded, all or nothing, and rejects -ngl outright:
// `whisper-cli -ngl 99` exits with "error: unknown argument: -ngl". The only
// GPU control it accepts is -ng/--no-gpu, which opts.NoGPU sets.
func DefaultCommandWithOpts(ctx context.Context, model, wavPath string, opts WhisperOpts) *exec.Cmd {
	args := []string{
		"-m", model,
		"-f", wavPath,
		"-otxt", "-nt", "-np",
	}
	if opts.Threads > 0 {
		args = append(args, "-t", fmt.Sprint(opts.Threads))
	}
	if opts.NoGPU {
		args = append(args, "-ng")
	}
	if opts.Prompt != "" {
		args = append(args, "--prompt", opts.Prompt)
	}
	return exec.CommandContext(ctx, resolveWhisperOrDefault("whisper-cli"), args...)
}

// WordCommandWithOpts builds the whisper-cli invocation for word-level
// timestamps:
//
//	whisper-cli -m <model> -f <wav> -ojf -sow -np -of <outPrefix>
//
// It omits -nt so token-level offsets and probabilities are written to
// <outPrefix>.json.
func WordCommandWithOpts(ctx context.Context, model, wavPath, outPrefix string, opts WhisperOpts) *exec.Cmd {
	args := []string{
		"-m", model,
		"-f", wavPath,
		"-ojf", "-sow", "-np",
		"-of", outPrefix,
	}
	if opts.Threads > 0 {
		args = append(args, "-t", fmt.Sprint(opts.Threads))
	}
	if opts.NoGPU {
		args = append(args, "-ng")
	}
	if opts.Prompt != "" {
		args = append(args, "--prompt", opts.Prompt)
	}
	return exec.CommandContext(ctx, resolveWhisperOrDefault("whisper-cli"), args...)
}

type WhisperCli struct {
	ModelPath string
	Threads   int
	// NoGPU forces CPU execution (-ng). Set from config gpu = "off"; the
	// zero value leaves whisper.cpp to use whatever backend it loaded.
	NoGPU bool

	// Prompt is the vocabulary as whisper's initial prompt. Empty passes no
	// --prompt flag; see speech.WhisperPrompt.
	Prompt string

	// ScratchDir is the parent directory for per-call temporary output
	// directories used by TranscribeWords. Empty uses os.TempDir().
	ScratchDir string

	Build     CommandFunc
	WordBuild func(ctx context.Context, model, wavPath, outPrefix string) *exec.Cmd
	Logger    *slog.Logger
}

func NewWhisperCli(modelPath string) *WhisperCli {
	return &WhisperCli{
		ModelPath: modelPath,
		Logger:    slog.Default(),
	}
}

// command builds the invocation this transcriber will run. It is separate
// from Transcribe so a test can read the argv the configuration produces
// without a whisper-cli binary to run it.
func (w *WhisperCli) command(ctx context.Context, wavPath string) *exec.Cmd {
	if w.Build != nil {
		return w.Build(ctx, w.ModelPath, wavPath)
	}
	return DefaultCommandWithOpts(ctx, w.ModelPath, wavPath, WhisperOpts{
		Threads: w.Threads,
		NoGPU:   w.NoGPU,
		Prompt:  w.Prompt,
	})
}

func (w *WhisperCli) Transcribe(ctx context.Context, wavPath string) (string, error) {
	log := w.Logger
	if log == nil {
		log = slog.Default()
	}
	cmd := w.command(ctx, wavPath)
	wavSize := int64(-1)
	if fi, err := os.Stat(wavPath); err == nil {
		wavSize = fi.Size()
	}
	log.Info("speech: launching whisper-cli",
		"argv", cmd.Args,
		"model", w.ModelPath,
		"wav", wavPath,
		"wav_size", wavSize,
	)
	start := time.Now()
	out, err := cmd.CombinedOutput()
	elapsed := time.Since(start)
	exitCode := 0
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		exitCode = exitErr.ExitCode()
	}
	log.Info("speech: whisper-cli exited",
		"exit_code", exitCode,
		"err", fmt.Sprint(err),
		"duration_ms", elapsed.Milliseconds(),
		"combined_output", truncate(string(out), 4000),
	)
	if err != nil {
		return "", fmt.Errorf("speech: whisper-cli: %w (output: %s)", err, strings.TrimSpace(string(out)))
	}
	sidecar := wavPath + ".txt"
	body, err := os.ReadFile(sidecar)
	if err != nil {
		log.Error("speech: sidecar missing", "path", sidecar, "err", err)
		return "", fmt.Errorf("speech: read sidecar %s: %w", sidecar, err)
	}
	text := strings.TrimSpace(string(body))
	log.Info("speech: transcript ready",
		"sidecar", sidecar,
		"text_len", len(text),
		"text_preview", truncate(text, 200),
	)
	return text, nil
}

func validatePCM16kMonoWAV(caller string, info audio.WAVInfo) error {
	if info.AudioFormat != 1 || info.Channels != 1 || info.SampleRate != 16000 || info.BitsPerSample != 16 {
		return fmt.Errorf(
			"speech: %s requires a 16 kHz mono 16-bit PCM WAV (got %d Hz, %d ch, %d-bit format %d)",
			caller, info.SampleRate, info.Channels, info.BitsPerSample, info.AudioFormat,
		)
	}
	return nil
}

// TranscribeWords runs whisper-cli with full JSON token output (-ojf -sow -np
// -of <scratchDir>/out) and returns word-level timestamps and probabilities.
// It requires a 16 kHz mono 16-bit PCM WAV and cleans up its per-call temp dir.
func (w *WhisperCli) TranscribeWords(ctx context.Context, wavPath string) (Result, error) {
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}

	info, err := audio.InspectWAV(wavPath)
	if err != nil {
		return Result{}, fmt.Errorf("speech: whisper: %w", err)
	}
	if err := validatePCM16kMonoWAV("whisper.cpp", info); err != nil {
		return Result{}, err
	}
	if info.DataBytes == 0 {
		return Result{Words: []Word{}}, nil
	}

	log := w.Logger
	if log == nil {
		log = slog.Default()
	}

	tmpDir, err := os.MkdirTemp(w.ScratchDir, "mavor-whisper-*")
	if err != nil {
		return Result{}, fmt.Errorf("speech: whisper create scratch dir: %w", err)
	}
	defer os.RemoveAll(tmpDir)

	outPrefix := filepath.Join(tmpDir, "out")
	var cmd *exec.Cmd
	if w.WordBuild != nil {
		cmd = w.WordBuild(ctx, w.ModelPath, wavPath, outPrefix)
	} else {
		cmd = WordCommandWithOpts(ctx, w.ModelPath, wavPath, outPrefix, WhisperOpts{
			Threads: w.Threads,
			NoGPU:   w.NoGPU,
			Prompt:  w.Prompt,
		})
	}

	wavSize := int64(-1)
	if fi, err := os.Stat(wavPath); err == nil {
		wavSize = fi.Size()
	}
	log.Info("speech: launching whisper-cli (words)",
		"argv", cmd.Args,
		"model", w.ModelPath,
		"wav", wavPath,
		"wav_size", wavSize,
	)
	start := time.Now()
	out, err := cmd.CombinedOutput()
	elapsed := time.Since(start)
	exitCode := 0
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		exitCode = exitErr.ExitCode()
	}
	log.Info("speech: whisper-cli (words) exited",
		"exit_code", exitCode,
		"err", fmt.Sprint(err),
		"duration_ms", elapsed.Milliseconds(),
		"combined_output", truncate(string(out), 4000),
	)
	if err != nil {
		return Result{}, fmt.Errorf("speech: whisper-cli: %w (output: %s)", err, strings.TrimSpace(string(out)))
	}

	jsonPath := outPrefix + ".json"
	body, err := os.ReadFile(jsonPath)
	if err != nil {
		log.Error("speech: whisper word json missing", "path", jsonPath, "err", err)
		return Result{}, fmt.Errorf("speech: read whisper json %s: %w", jsonPath, err)
	}

	return ParseWhisperFullJSON(body, info.Duration.Seconds())
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

// Mock returns Text on every call. Useful for unit tests of the daemon's
// orchestration without loading a model.
type Mock struct {
	Text string
	Err  error
	// Delay makes Transcribe block, so tests can observe the Transcribing
	// state rather than racing past it.
	Delay time.Duration
}

func (m *Mock) Transcribe(ctx context.Context, _ string) (string, error) {
	if m.Delay > 0 {
		select {
		case <-time.After(m.Delay):
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
	return m.Text, m.Err
}
