package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/mschulkind-oss/mavor/internal/config"
	"github.com/mschulkind-oss/mavor/internal/models"
	"github.com/mschulkind-oss/mavor/internal/speech"
)

type fakeWordBackend struct {
	text      string
	result    speech.Result
	err       error
	wordErr   error
	closed    bool
	sawAudio  string
	sawCtx    context.Context
	onProcess func(ctx context.Context)
}

func (f *fakeWordBackend) Transcribe(ctx context.Context, wavPath string) (string, error) {
	f.sawCtx = ctx
	f.sawAudio = wavPath
	if f.onProcess != nil {
		f.onProcess(ctx)
	}
	if f.err != nil {
		return "", f.err
	}
	return f.text, nil
}

func (f *fakeWordBackend) TranscribeWords(ctx context.Context, wavPath string) (speech.Result, error) {
	f.sawCtx = ctx
	f.sawAudio = wavPath
	if f.onProcess != nil {
		f.onProcess(ctx)
	}
	if f.wordErr != nil {
		return speech.Result{}, f.wordErr
	}
	return f.result, nil
}

func (f *fakeWordBackend) Close() error {
	f.closed = true
	return nil
}

// writeTestWAV creates a minimal valid 16 kHz mono 16-bit PCM WAV file.
func writeTestWAV(t *testing.T, dir, name string, dataBytes int) string {
	t.Helper()
	path := filepath.Join(dir, name)
	const (
		sampleRate    = 16000
		channels      = 1
		bitsPerSample = 16
	)
	byteRate := sampleRate * channels * (bitsPerSample / 8)
	blockAlign := channels * (bitsPerSample / 8)

	var buf bytes.Buffer
	buf.WriteString("RIFF")
	_ = binary.Write(&buf, binary.LittleEndian, uint32(36+dataBytes))
	buf.WriteString("WAVE")
	buf.WriteString("fmt ")
	_ = binary.Write(&buf, binary.LittleEndian, uint32(16))
	_ = binary.Write(&buf, binary.LittleEndian, uint16(1))
	_ = binary.Write(&buf, binary.LittleEndian, uint16(channels))
	_ = binary.Write(&buf, binary.LittleEndian, uint32(sampleRate))
	_ = binary.Write(&buf, binary.LittleEndian, uint32(byteRate))
	_ = binary.Write(&buf, binary.LittleEndian, uint16(blockAlign))
	_ = binary.Write(&buf, binary.LittleEndian, uint16(bitsPerSample))
	buf.WriteString("data")
	_ = binary.Write(&buf, binary.LittleEndian, uint32(dataBytes))
	if dataBytes > 0 {
		buf.Write(make([]byte, dataBytes))
	}
	if err := os.WriteFile(path, buf.Bytes(), 0o600); err != nil {
		t.Fatalf("write test wav: %v", err)
	}
	return path
}

func execTranscribeWithStreams(t *testing.T, deps transcribeDeps, ctx context.Context, args ...string) (stdout, stderr string, err error) {
	t.Helper()
	root := newRootCmd()
	// Replace the registered transcribe command with one wired to test deps.
	for _, c := range root.Commands() {
		if c.Name() == "transcribe" {
			root.RemoveCommand(c)
			break
		}
	}
	tc := newTranscribeCmdWithDeps(deps)
	tc.GroupID = groupCore
	root.AddCommand(tc)

	var outBuf, errBuf bytes.Buffer
	root.SetOut(&outBuf)
	root.SetErr(&errBuf)
	root.SetArgs(append([]string{"transcribe"}, args...))
	if ctx != nil {
		err = root.ExecuteContext(ctx)
	} else {
		err = root.Execute()
	}
	return outBuf.String(), errBuf.String(), err
}

func TestTranscribeCLI_FlagValidationAndExitCodes(t *testing.T) {
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("XDG_RUNTIME_DIR", t.TempDir())

	// Zero positional args -> exit 1.
	if _, err := execCLI(t, "transcribe"); err == nil || exitCodeForError(err) != 1 {
		t.Fatalf("zero args: want exit 1, got err=%v code=%d", err, exitCodeForError(err))
	}
	// >1 positional args -> exit 1.
	if _, err := execCLI(t, "transcribe", "a.wav", "b.wav"); err == nil || exitCodeForError(err) != 1 {
		t.Fatalf("two args: want exit 1, got err=%v code=%d", err, exitCodeForError(err))
	}
	// Stdin "-" -> exit 1.
	if _, err := execCLI(t, "transcribe", "-"); err == nil || exitCodeForError(err) != 1 {
		t.Fatalf("stdin '-': want exit 1, got err=%v code=%d", err, exitCodeForError(err))
	}
	// --word-timestamps without --json fails with exit 1 before loading any model.
	if _, err := execCLI(t, "transcribe", "any.wav", "--word-timestamps"); err == nil || exitCodeForError(err) != 1 {
		t.Fatalf("--word-timestamps without --json: want exit 1, got err=%v code=%d", err, exitCodeForError(err))
	}
	// Invalid --chunking -> exit 1.
	if _, err := execCLI(t, "transcribe", "any.wav", "--chunking", "bogus"); err == nil || exitCodeForError(err) != 1 {
		t.Fatalf("invalid --chunking: want exit 1, got err=%v code=%d", err, exitCodeForError(err))
	}
	// Negative --threads -> exit 1.
	if _, err := execCLI(t, "transcribe", "any.wav", "--threads", "-1"); err == nil || exitCodeForError(err) != 1 {
		t.Fatalf("negative --threads: want exit 1, got err=%v code=%d", err, exitCodeForError(err))
	}

	// Missing audio file must exit 1, NOT 78 (EX_CONFIG).
	if _, err := execCLI(t, "transcribe", filepath.Join(t.TempDir(), "missing.wav")); err == nil || exitCodeForError(err) != 1 {
		t.Fatalf("missing wav: want exit 1, got err=%v code=%d", err, exitCodeForError(err))
	}

	// Non-WAV file must exit 1.
	nonWAV := filepath.Join(t.TempDir(), "clip.mp3")
	if err := os.WriteFile(nonWAV, []byte("ID3not-a-wav"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := execCLI(t, "transcribe", nonWAV); err == nil || exitCodeForError(err) != 1 {
		t.Fatalf("non-wav: want exit 1, got err=%v code=%d", err, exitCodeForError(err))
	}

	// Valid WAV with uninstalled model must exit 78 (EX_CONFIG).
	wavPath := writeTestWAV(t, t.TempDir(), "ok.wav", 3200)
	if _, err := execCLI(t, "transcribe", wavPath, "--model", "whisper-base.en"); err == nil || exitCodeForError(err) != exitConfig {
		t.Fatalf("uninstalled model: want exit %d, got err=%v code=%d", exitConfig, err, exitCodeForError(err))
	}

	// Incompatible flag/runtime combinations must exit 78 (EX_CONFIG).
	if _, err := execCLI(t, "transcribe", wavPath, "--model", "parakeet-tdt-0.6b-v2", "--server-url", "http://127.0.0.1:8080"); err == nil || exitCodeForError(err) != exitConfig {
		t.Fatalf("--server-url on sherpa-onnx: want exit %d, got err=%v code=%d", exitConfig, err, exitCodeForError(err))
	}
	if _, err := execCLI(t, "transcribe", wavPath, "--model", "parakeet-tdt-0.6b-v2", "--prompt", "hello"); err == nil || exitCodeForError(err) != exitConfig {
		t.Fatalf("--prompt on sherpa-onnx: want exit %d, got err=%v code=%d", exitConfig, err, exitCodeForError(err))
	}
	if _, err := execCLI(t, "transcribe", wavPath, "--model", "whisper-base.en", "--hotwords", "hw.txt"); err == nil || exitCodeForError(err) != exitConfig {
		t.Fatalf("--hotwords on whisper: want exit %d, got err=%v code=%d", exitConfig, err, exitCodeForError(err))
	}
	// Unreadable --hotwords file -> exit 78.
	if _, err := execCLI(t, "transcribe", wavPath, "--model", "parakeet-tdt-0.6b-v2", "--hotwords", filepath.Join(t.TempDir(), "missing.txt")); err == nil || exitCodeForError(err) != exitConfig {
		t.Fatalf("unreadable --hotwords: want exit %d, got err=%v code=%d", exitConfig, err, exitCodeForError(err))
	}
}

func TestTranscribeCLI_UnsupportedWordTimestampRuntimesExit78(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	wavPath := writeTestWAV(t, t.TempDir(), "ok.wav", 3200)

	for _, tc := range []struct {
		model   string
		runtime models.Runtime
	}{
		{model: "cohere-transcribe-2.0-nano", runtime: models.RuntimeCrisp},
		{model: "qwen3-asr-0.6b", runtime: models.RuntimeLlama},
	} {
		t.Run(string(tc.runtime), func(t *testing.T) {
			deps := transcribeDeps{
				loadConfig: config.Load,
				resolve: func(cfg config.Config) (speech.Resolution, error) {
					return speech.Resolution{
						Selection: models.Selection{
							Model:     cfg.Model,
							Runtime:   tc.runtime,
							Placement: models.PlacementLocalServer,
						},
					}, nil
				},
				factory: func(config.Config, speech.Resolution, *slog.Logger, speech.FactoryOptions) (speech.Transcriber, error) {
					t.Fatal("factory should not be called for unsupported runtime")
					return nil, nil
				},
			}
			stdout, _, err := execTranscribeWithStreams(t, deps, nil, wavPath, "--model", tc.model, "--json", "--word-timestamps")
			if err == nil || exitCodeForError(err) != exitConfig {
				t.Fatalf("want exit %d, got err=%v code=%d", exitConfig, err, exitCodeForError(err))
			}
			if stdout != "" {
				t.Fatalf("stdout must be empty on error, got %q", stdout)
			}
			if !strings.Contains(err.Error(), "whisper.cpp") || !strings.Contains(err.Error(), "sherpa-onnx") {
				t.Fatalf("error should name supported runtimes, got: %v", err)
			}
		})
	}
}

func TestTranscribeCLI_RemoteServerMissingWordTimingsExits1(t *testing.T) {
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	wavPath := writeTestWAV(t, t.TempDir(), "ok.wav", 3200)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"text":"hello world"}`)
	}))
	defer srv.Close()

	stdout, _, err := execTranscribeWithStreams(t, defaultTranscribeDeps, nil,
		wavPath, "--model", "whisper-base.en", "--server-url", srv.URL, "--json", "--word-timestamps")
	if err == nil || exitCodeForError(err) != 1 {
		t.Fatalf("want exit 1 when remote server omits word timings, got err=%v code=%d", err, exitCodeForError(err))
	}
	if stdout != "" {
		t.Fatalf("stdout must be empty on error, got %q", stdout)
	}
}

func TestTranscribeCLI_OutputsAndZeroLengthAndNoHistory(t *testing.T) {
	stateDir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_STATE_HOME", stateDir)
	t.Setenv("XDG_RUNTIME_DIR", t.TempDir())
	t.Setenv("WAYLAND_DISPLAY", "")

	// 1. Zero-length WAV with --json --word-timestamps -> exit 0, words: [] (never null), factory not called.
	zeroWAV := writeTestWAV(t, t.TempDir(), "zero.wav", 0)
	zeroDeps := transcribeDeps{
		loadConfig: config.Load,
		resolve: func(cfg config.Config) (speech.Resolution, error) {
			return speech.Resolution{
				Selection: models.Selection{
					Model:     cfg.Model,
					Runtime:   models.RuntimeSherpa,
					Placement: models.PlacementInProcess,
				},
			}, nil
		},
		factory: func(config.Config, speech.Resolution, *slog.Logger, speech.FactoryOptions) (speech.Transcriber, error) {
			t.Fatal("factory should not be called for zero-length WAV")
			return nil, nil
		},
	}
	stdout, stderr, err := execTranscribeWithStreams(t, zeroDeps, nil, zeroWAV, "--model", "parakeet-tdt-0.6b-v2", "--json", "--word-timestamps")
	if err != nil {
		t.Fatalf("zero-length wav: %v (stderr=%q)", err, stderr)
	}
	if stderr != "" {
		t.Fatalf("unexpected stderr: %q", stderr)
	}
	if !strings.Contains(stdout, `"words":[]`) {
		t.Fatalf("expected words:[] in JSON output, got: %s", stdout)
	}

	// 2. Non-zero WAV with plain text, --json, and --json --word-timestamps.
	wavPath := writeTestWAV(t, t.TempDir(), "speech.wav", 32000) // 1.0s at 16kHz mono 16-bit
	hwPath := filepath.Join(t.TempDir(), "hotwords.txt")
	if err := os.WriteFile(hwPath, []byte("mavor\ntillr\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	prob := 0.94
	backend := &fakeWordBackend{
		text: "hello [BLANK_AUDIO] world",
		result: speech.Result{
			Text: "hello um world",
			Words: []speech.Word{
				{Text: "hello", StartSec: 0.1, EndSec: 0.4, Prob: &prob},
				{Text: "um", StartSec: 0.5, EndSec: 0.7, EndSecInferred: true},
			},
		},
	}

	var gotCfg config.Config
	var gotOpts speech.FactoryOptions
	deps := transcribeDeps{
		loadConfig: config.Load,
		resolve: func(cfg config.Config) (speech.Resolution, error) {
			return speech.Resolution{
				Selection: models.Selection{
					Model:     cfg.Model,
					Runtime:   models.RuntimeSherpa,
					Placement: models.PlacementInProcess,
				},
			}, nil
		},
		factory: func(cfg config.Config, res speech.Resolution, logger *slog.Logger, opts speech.FactoryOptions) (speech.Transcriber, error) {
			gotCfg = cfg
			gotOpts = opts
			logger.Warn("test warning to stderr")
			return backend, nil
		},
	}

	// Plain text strips [BLANK_AUDIO] and writes warnings strictly to stderr.
	stdout, stderr, err = execTranscribeWithStreams(t, deps, nil,
		wavPath, "--model", "parakeet-tdt-0.6b-v2", "--hotwords", hwPath, "--no-gpu", "--threads", "4", "--chunking", "vad")
	if err != nil {
		t.Fatalf("plain text: %v", err)
	}
	if stdout != "hello world\n" {
		t.Fatalf("plain stdout = %q, want %q", stdout, "hello world\n")
	}
	if !strings.Contains(stderr, "test warning to stderr") {
		t.Fatalf("expected warning in stderr, got %q", stderr)
	}
	if strings.Contains(stdout, "test warning") {
		t.Fatalf("warning leaked into stdout: %q", stdout)
	}
	if !backend.closed {
		t.Fatal("expected backend.Close() to be called")
	}
	if gotCfg.Vocabulary.File != hwPath || !gotCfg.GPUOff() || gotCfg.Advanced.Threads != 4 || gotCfg.Advanced.Chunking != "vad" {
		t.Fatalf("unexpected resolved cfg: %+v", gotCfg)
	}
	if gotOpts.ScratchDir == "" || !strings.HasPrefix(gotCfg.Paths.Socket, gotOpts.ScratchDir) {
		t.Fatalf("expected cfg.Paths.Socket inside ScratchDir (%q), got %q", gotOpts.ScratchDir, gotCfg.Paths.Socket)
	}
	if _, err := os.Stat(gotOpts.ScratchDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("scratchDir %q was not cleaned up on exit (err=%v)", gotOpts.ScratchDir, err)
	}

	// --json without --word-timestamps omits "words".
	stdout, _, err = execTranscribeWithStreams(t, deps, nil, wavPath, "--model", "parakeet-tdt-0.6b-v2", "--json")
	if err != nil {
		t.Fatalf("--json: %v", err)
	}
	var raw map[string]any
	if err := json.Unmarshal([]byte(stdout), &raw); err != nil {
		t.Fatalf("unmarshal json: %v (%s)", err, stdout)
	}
	if _, hasWords := raw["words"]; hasWords {
		t.Fatalf("expected no words key without --word-timestamps, got: %s", stdout)
	}
	if raw["text"] != "hello world" || raw["model"] != "parakeet-tdt-0.6b-v2" || raw["runtime"] != "sherpa-onnx" || raw["placement"] != "in-process" {
		t.Fatalf("unexpected JSON metadata: %v", raw)
	}

	// --json --word-timestamps includes words[] and preserves disfluencies.
	stdout, _, err = execTranscribeWithStreams(t, deps, nil, wavPath, "--model", "parakeet-tdt-0.6b-v2", "--json", "--word-timestamps")
	if err != nil {
		t.Fatalf("--json --word-timestamps: %v", err)
	}
	var parsed transcribeJSONOutput
	if err := json.Unmarshal([]byte(stdout), &parsed); err != nil {
		t.Fatalf("unmarshal word json: %v (%s)", err, stdout)
	}
	if parsed.Words == nil || len(*parsed.Words) != 2 || (*parsed.Words)[1].Text != "um" {
		t.Fatalf("unexpected words payload: %+v", parsed)
	}

	// Pure silence (empty words) emits words: [], never null.
	backend.result = speech.Result{Text: "", Words: nil}
	stdout, _, err = execTranscribeWithStreams(t, deps, nil, wavPath, "--model", "parakeet-tdt-0.6b-v2", "--json", "--word-timestamps")
	if err != nil {
		t.Fatalf("silent --word-timestamps: %v", err)
	}
	if !strings.Contains(stdout, `"words":[]`) {
		t.Fatalf("expected words:[] on silent audio, got: %s", stdout)
	}

	// History file must never be created or written.
	if _, err := os.Stat(filepath.Join(stateDir, "mavor", "history.jsonl")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("mavor transcribe must never write history.jsonl (err=%v)", err)
	}
}

func TestTranscribeCLI_ScratchCleanupOnCancelAndConcurrentRuns(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	wavPath := writeTestWAV(t, t.TempDir(), "speech.wav", 3200)

	// Cancellation cleans up scratch dir and returns non-zero with empty stdout.
	var canceledScratch string
	cancelDeps := transcribeDeps{
		loadConfig: config.Load,
		resolve: func(cfg config.Config) (speech.Resolution, error) {
			return speech.Resolution{
				Selection: models.Selection{
					Model:     cfg.Model,
					Runtime:   models.RuntimeWhisper,
					Placement: models.PlacementSubprocess,
				},
			}, nil
		},
		factory: func(cfg config.Config, res speech.Resolution, logger *slog.Logger, opts speech.FactoryOptions) (speech.Transcriber, error) {
			canceledScratch = opts.ScratchDir
			return &fakeWordBackend{
				onProcess: func(ctx context.Context) {},
				err:       context.Canceled,
			}, nil
		},
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	stdout, _, err := execTranscribeWithStreams(t, cancelDeps, ctx, wavPath, "--model", "whisper-base.en", "--prompt", "matt-craft")
	if err == nil || exitCodeForError(err) == 0 {
		t.Fatalf("expected non-zero exit on canceled context, got err=%v", err)
	}
	if stdout != "" {
		t.Fatalf("expected empty stdout on cancel, got %q", stdout)
	}
	if canceledScratch == "" {
		t.Fatal("expected scratchDir to be created")
	}
	if _, statErr := os.Stat(canceledScratch); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("scratchDir %q not removed on cancel (err=%v)", canceledScratch, statErr)
	}

	// Concurrent invocations on the same WAV get distinct scratch dirs and sockets.
	var mu sync.Mutex
	var scratchDirs []string
	var sockets []string
	concDeps := transcribeDeps{
		loadConfig: config.Load,
		resolve: func(cfg config.Config) (speech.Resolution, error) {
			return speech.Resolution{
				Selection: models.Selection{
					Model:     cfg.Model,
					Runtime:   models.RuntimeSherpa,
					Placement: models.PlacementInProcess,
				},
			}, nil
		},
		factory: func(cfg config.Config, res speech.Resolution, logger *slog.Logger, opts speech.FactoryOptions) (speech.Transcriber, error) {
			mu.Lock()
			scratchDirs = append(scratchDirs, opts.ScratchDir)
			sockets = append(sockets, cfg.Paths.Socket)
			mu.Unlock()
			return &fakeWordBackend{text: "ok"}, nil
		},
	}

	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i := range 2 {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			_, _, errs[idx] = execTranscribeWithStreams(t, concDeps, nil, wavPath, "--model", "parakeet-tdt-0.6b-v2")
		}(i)
	}
	wg.Wait()
	for i, e := range errs {
		if e != nil {
			t.Fatalf("concurrent run %d failed: %v", i, e)
		}
	}
	if len(scratchDirs) != 2 || scratchDirs[0] == scratchDirs[1] || sockets[0] == sockets[1] {
		t.Fatalf("concurrent runs collided: dirs=%v sockets=%v", scratchDirs, sockets)
	}
}
