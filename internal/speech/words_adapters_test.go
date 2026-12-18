package speech

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/mschulkind-oss/mavor/internal/config"
	"github.com/mschulkind-oss/mavor/internal/models"
)

func TestAdaptersImplementWordTranscriber(t *testing.T) {
	var _ WordTranscriber = (*WhisperCli)(nil)
	var _ WordTranscriber = (*ServerTranscriber)(nil)
	var _ WordTranscriber = (*SherpaTranscriber)(nil)
	var _ WordTranscriber = (*ChunkingTranscriber)(nil)
}

func writeTestPCM16WAV(t *testing.T, path string, sampleRate, channels int, samples []int16) {
	t.Helper()
	dataSize := uint32(len(samples) * 2)
	fileSize := 36 + dataSize

	f, err := os.Create(path)
	if err != nil {
		t.Fatalf("create wav %s: %v", path, err)
	}
	defer f.Close()

	hdr := make([]byte, 44)
	copy(hdr[0:4], "RIFF")
	binary.LittleEndian.PutUint32(hdr[4:8], fileSize)
	copy(hdr[8:12], "WAVE")
	copy(hdr[12:16], "fmt ")
	binary.LittleEndian.PutUint32(hdr[16:20], 16)
	binary.LittleEndian.PutUint16(hdr[20:22], 1)
	binary.LittleEndian.PutUint16(hdr[22:24], uint16(channels))
	binary.LittleEndian.PutUint32(hdr[24:28], uint32(sampleRate))
	byteRate := uint32(sampleRate * channels * 2)
	binary.LittleEndian.PutUint32(hdr[28:32], byteRate)
	binary.LittleEndian.PutUint16(hdr[32:34], uint16(channels*2))
	binary.LittleEndian.PutUint16(hdr[34:36], 16)
	copy(hdr[36:40], "data")
	binary.LittleEndian.PutUint32(hdr[40:44], dataSize)

	if _, err := f.Write(hdr); err != nil {
		t.Fatalf("write wav header: %v", err)
	}
	if len(samples) > 0 {
		if err := binary.Write(f, binary.LittleEndian, samples); err != nil {
			t.Fatalf("write wav samples: %v", err)
		}
	}
}

func TestWordCommandWithOpts(t *testing.T) {
	cmd := WordCommandWithOpts(context.Background(), "/m/ggml.bin", "/a/in.wav", "/tmp/scratch/out", WhisperOpts{
		Threads: 4,
		NoGPU:   true,
		Prompt:  "tillr, flapboard",
	})
	args := cmd.Args
	if slices.Contains(args, "-nt") {
		t.Fatalf("unexpected -nt in word command args: %v", args)
	}
	for _, want := range []string{"-ojf", "-sow", "-np", "-of", "/tmp/scratch/out", "-t", "4", "-ng", "--prompt", "tillr, flapboard"} {
		if !slices.Contains(args, want) {
			t.Fatalf("missing %q in word command args: %v", want, args)
		}
	}
}

func TestWhisperCliTranscribeWords(t *testing.T) {
	audioDir := t.TempDir()
	scratchParent := t.TempDir()
	wavPath := filepath.Join(audioDir, "clip.wav")
	writeTestPCM16WAV(t, wavPath, 16000, 1, make([]int16, 16000)) // 1.0s

	const whisperJSON = `{"transcription":[{"text":" hello world","tokens":[
		{"text":"[_BEG_]","offsets":{"from":0,"to":0},"p":1.0},
		{"text":" hello","offsets":{"from":100,"to":450},"p":0.9},
		{"text":" world","offsets":{"from":500,"to":900},"p":0.8}
	]}]}`

	var gotPrefix string
	w := &WhisperCli{
		ModelPath:  "/unused/model.bin",
		ScratchDir: scratchParent,
		Logger:     slog.New(slog.NewTextHandler(io.Discard, nil)),
		WordBuild: func(ctx context.Context, model, wav, outPrefix string) *exec.Cmd {
			gotPrefix = outPrefix
			return exec.CommandContext(ctx, "sh", "-c", `printf '%s' "$1" > "$2.json"`, "sh", whisperJSON, outPrefix)
		},
	}

	res, err := w.TranscribeWords(context.Background(), wavPath)
	if err != nil {
		t.Fatalf("TranscribeWords failed: %v", err)
	}
	if res.Text != "hello world" || len(res.Words) != 2 {
		t.Fatalf("unexpected result: %+v", res)
	}
	if !strings.HasPrefix(gotPrefix, scratchParent) {
		t.Fatalf("expected outPrefix under %s, got %s", scratchParent, gotPrefix)
	}

	// Audio directory must contain only clip.wav (no .json or .txt sidecars).
	audioEntries, err := os.ReadDir(audioDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(audioEntries) != 1 || audioEntries[0].Name() != "clip.wav" {
		t.Fatalf("audio dir polluted: %v", audioEntries)
	}

	// Per-call temp dir under scratchParent must be cleaned up.
	scratchEntries, err := os.ReadDir(scratchParent)
	if err != nil {
		t.Fatal(err)
	}
	if len(scratchEntries) != 0 {
		t.Fatalf("scratch dir not cleaned up: %v", scratchEntries)
	}
}

func TestWhisperCliTranscribeWords_ValidationAndZeroLength(t *testing.T) {
	dir := t.TempDir()
	badWAV := filepath.Join(dir, "stereo44k.wav")
	writeTestPCM16WAV(t, badWAV, 44100, 2, make([]int16, 4410))

	called := false
	w := &WhisperCli{
		WordBuild: func(ctx context.Context, model, wav, outPrefix string) *exec.Cmd {
			called = true
			return exec.CommandContext(ctx, "true")
		},
	}

	_, err := w.TranscribeWords(context.Background(), badWAV)
	if err == nil || !strings.Contains(err.Error(), "16 kHz mono 16-bit PCM WAV") {
		t.Fatalf("expected format validation error, got %v", err)
	}
	if called {
		t.Fatal("WordBuild should not be called on invalid WAV format")
	}

	emptyWAV := filepath.Join(dir, "empty.wav")
	writeTestPCM16WAV(t, emptyWAV, 16000, 1, nil)
	res, err := w.TranscribeWords(context.Background(), emptyWAV)
	if err != nil {
		t.Fatalf("zero-length WAV failed: %v", err)
	}
	if len(res.Words) != 0 || res.Text != "" {
		t.Fatalf("expected empty result, got %+v", res)
	}
	if called {
		t.Fatal("WordBuild should not be called on zero-length WAV")
	}
}

func TestServerTranscriberTranscribeWords(t *testing.T) {
	dir := t.TempDir()
	wavPath := filepath.Join(dir, "clip.wav")
	writeTestPCM16WAV(t, wavPath, 16000, 1, make([]int16, 16000))

	t.Run("verbose_json with words", func(t *testing.T) {
		var gotFormat string
		var gotGranularities []string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if err := r.ParseMultipartForm(4 << 20); err != nil {
				t.Fatalf("ParseMultipartForm: %v", err)
			}
			gotFormat = r.FormValue("response_format")
			gotGranularities = r.MultipartForm.Value["timestamp_granularities[]"]
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"text": "hello world",
				"words": []map[string]any{
					{"word": "hello", "start": 0.1, "end": 0.4, "prob": 0.95},
					{"word": "world", "start": 0.5, "end": 0.9, "prob": 0.90},
				},
			})
		}))
		defer srv.Close()

		st := NewServerTranscriber(srv.URL)
		st.Logger = slog.New(slog.NewTextHandler(io.Discard, nil))
		res, err := st.TranscribeWords(context.Background(), wavPath)
		if err != nil {
			t.Fatalf("TranscribeWords: %v", err)
		}
		if gotFormat != "verbose_json" {
			t.Fatalf("expected response_format=verbose_json, got %q", gotFormat)
		}
		if !slices.Contains(gotGranularities, "word") {
			t.Fatalf("expected timestamp_granularities[]=word, got %v", gotGranularities)
		}
		if res.Text != "hello world" || len(res.Words) != 2 {
			t.Fatalf("unexpected result: %+v", res)
		}
	})

	t.Run("omitted timings fails loudly", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"text":"hello world"}`))
		}))
		defer srv.Close()

		st := NewServerTranscriber(srv.URL)
		st.Logger = slog.New(slog.NewTextHandler(io.Discard, nil))
		if _, err := st.TranscribeWords(context.Background(), wavPath); err == nil {
			t.Fatal("expected error when server omits word/token timings")
		}
	})
}

func TestSherpaTranscriberTranscribeWords(t *testing.T) {
	dir := t.TempDir()
	shortWAV := filepath.Join(dir, "short.wav")
	writeTestPCM16WAV(t, shortWAV, 16000, 1, make([]int16, 16000)) // 1s

	t.Run("offline TDT with durations and logprobs", func(t *testing.T) {
		mock := &MockSherpaRecognizer{
			TokenResult: SherpaTokenResult{
				Text:       "hello world",
				Tokens:     []string{"\u2581hel", "lo", "\u2581world"},
				Timestamps: []float32{0.10, 0.25, 0.50},
				Durations:  []float32{0.15, 0.15, 0.30},
				YsLogProbs: []float32{-0.05, -0.05, -0.10},
			},
		}
		st := &SherpaTranscriber{
			Recognizer: mock,
			started:    true,
			Logger:     slog.New(slog.NewTextHandler(io.Discard, nil)),
		}
		res, err := st.TranscribeWords(context.Background(), shortWAV)
		if err != nil {
			t.Fatalf("TranscribeWords: %v", err)
		}
		if res.Text != "hello world" || len(res.Words) != 2 {
			t.Fatalf("unexpected result: %+v", res)
		}
		if res.Words[0].EndSecInferred || res.Words[0].Prob == nil {
			t.Fatalf("expected exact endSec and non-nil prob: %+v", res.Words[0])
		}
	})

	t.Run("online streaming without durations or logprobs", func(t *testing.T) {
		mock := &MockSherpaRecognizer{
			TokenResult: SherpaTokenResult{
				Text:       "hi there",
				Tokens:     []string{"\u2581hi", "\u2581there"},
				Timestamps: []float32{0.10, 0.45},
			},
		}
		st := &SherpaTranscriber{
			Recognizer: mock,
			started:    true,
			Logger:     slog.New(slog.NewTextHandler(io.Discard, nil)),
		}
		res, err := st.TranscribeWords(context.Background(), shortWAV)
		if err != nil {
			t.Fatalf("TranscribeWords: %v", err)
		}
		if len(res.Words) != 2 || !res.Words[0].EndSecInferred || res.Words[0].Prob != nil {
			t.Fatalf("unexpected online result: %+v", res.Words)
		}
	})

	t.Run("zero-length audio returns empty result", func(t *testing.T) {
		emptyWAV := filepath.Join(dir, "empty.wav")
		writeTestPCM16WAV(t, emptyWAV, 16000, 1, nil)
		called := false
		mock := &MockSherpaRecognizer{
			DecodeWordsFunc: func(ctx context.Context, sampleRate int, samples []float32) (SherpaTokenResult, error) {
				called = true
				return SherpaTokenResult{}, nil
			},
		}
		st := &SherpaTranscriber{
			Recognizer: mock,
			started:    true,
			Logger:     slog.New(slog.NewTextHandler(io.Discard, nil)),
		}
		res, err := st.TranscribeWords(context.Background(), emptyWAV)
		if err != nil {
			t.Fatalf("TranscribeWords: %v", err)
		}
		if called || res.Text != "" || len(res.Words) != 0 {
			t.Fatalf("expected empty result without calling recognizer, got called=%v res=%+v", called, res)
		}
	})

	t.Run("long audio silence chunking and off mode", func(t *testing.T) {
		longWAV := filepath.Join(dir, "long35s.wav")
		const sr = 16000
		samples := make([]int16, 35*sr)
		for i := range samples {
			// Put 2 seconds of silence at 17s..19s, loud signal elsewhere.
			if i >= 17*sr && i < 19*sr {
				samples[i] = 0
			} else if i%2 == 0 {
				samples[i] = 8000
			} else {
				samples[i] = -8000
			}
		}
		writeTestPCM16WAV(t, longWAV, sr, 1, samples)

		var chunkCalls int
		mock := &MockSherpaRecognizer{
			DecodeWordsFunc: func(ctx context.Context, sampleRate int, s []float32) (SherpaTokenResult, error) {
				chunkCalls++
				if chunkCalls == 1 {
					return SherpaTokenResult{
						Tokens:     []string{"\u2581first"},
						Timestamps: []float32{0.5},
						Durations:  []float32{0.4},
					}, nil
				}
				return SherpaTokenResult{
					Tokens:     []string{"\u2581second"},
					Timestamps: []float32{0.5},
					Durations:  []float32{0.4},
				}, nil
			},
		}
		st := &SherpaTranscriber{
			Recognizer: mock,
			started:    true,
			Chunking:   "auto",
			Logger:     slog.New(slog.NewTextHandler(io.Discard, nil)),
		}
		res, err := st.TranscribeWords(context.Background(), longWAV)
		if err != nil {
			t.Fatalf("TranscribeWords auto: %v", err)
		}
		if chunkCalls != 2 {
			t.Fatalf("expected 2 silence-split chunks, got %d", chunkCalls)
		}
		if len(res.Words) != 2 || res.Words[1].StartSec < 17.0 {
			t.Fatalf("expected second word shifted past 17s, got %+v", res.Words)
		}

		// Chunking "off" runs a single pass.
		chunkCalls = 0
		st.Chunking = "off"
		if _, err := st.TranscribeWords(context.Background(), longWAV); err != nil {
			t.Fatalf("TranscribeWords off: %v", err)
		}
		if chunkCalls != 1 {
			t.Fatalf("expected 1 call in off mode, got %d", chunkCalls)
		}

		// Chunking "overlap" segments into overlapping windows.
		chunkCalls = 0
		st.Chunking = "overlap"
		resOverlap, err := st.TranscribeWords(context.Background(), longWAV)
		if err != nil {
			t.Fatalf("TranscribeWords overlap: %v", err)
		}
		if chunkCalls < 2 {
			t.Fatalf("expected >=2 calls in overlap mode, got %d", chunkCalls)
		}
		if len(resOverlap.Words) == 0 {
			t.Fatalf("expected non-empty words in overlap mode, got %+v", resOverlap)
		}
	})
}

type fakeWordTranscriber struct {
	fn func(ctx context.Context, wavPath string) (Result, error)
}

func (f *fakeWordTranscriber) Transcribe(ctx context.Context, wavPath string) (string, error) {
	return "", nil
}

func (f *fakeWordTranscriber) TranscribeWords(ctx context.Context, wavPath string) (Result, error) {
	return f.fn(ctx, wavPath)
}

func TestChunkingTranscriberTranscribeWords(t *testing.T) {
	audioDir := t.TempDir()
	scratchParent := t.TempDir()
	longWAV := filepath.Join(audioDir, "long35s.wav")
	// Constant non-silent signal so overlap mode slices 0..24s and 20..35s.
	samples := make([]int16, 35*16000)
	for i := range samples {
		if i%2 == 0 {
			samples[i] = 6000
		} else {
			samples[i] = -6000
		}
	}
	writeTestPCM16WAV(t, longWAV, 16000, 1, samples)

	var seenPaths []string
	wrapped := &fakeWordTranscriber{
		fn: func(ctx context.Context, wavPath string) (Result, error) {
			seenPaths = append(seenPaths, wavPath)
			if len(seenPaths) == 1 {
				return Result{
					Text: "one two three four",
					Words: []Word{
						{Text: "one", StartSec: 1.0, EndSec: 2.0},
						{Text: "two", StartSec: 2.0, EndSec: 3.0},
						{Text: "three", StartSec: 21.0, EndSec: 22.0},
						{Text: "four", StartSec: 22.0, EndSec: 23.0},
					},
				}, nil
			}
			return Result{
				Text: "three four five",
				Words: []Word{
					{Text: "three", StartSec: 1.0, EndSec: 2.0},
					{Text: "four", StartSec: 2.0, EndSec: 3.0},
					{Text: "five", StartSec: 4.0, EndSec: 5.0},
				},
			}, nil
		},
	}

	ct := NewChunkingTranscriber(wrapped, "overlap", slog.New(slog.NewTextHandler(io.Discard, nil))).(*ChunkingTranscriber)
	ct.ScratchDir = scratchParent

	res, err := ct.TranscribeWords(context.Background(), longWAV)
	if err != nil {
		t.Fatalf("ChunkingTranscriber.TranscribeWords: %v", err)
	}
	if len(seenPaths) != 2 {
		t.Fatalf("expected 2 chunk calls, got %d", len(seenPaths))
	}
	for _, p := range seenPaths {
		if !strings.HasPrefix(p, scratchParent) {
			t.Fatalf("chunk WAV %s not written under ScratchDir %s", p, scratchParent)
		}
	}
	if res.Text != "one two three four five" {
		t.Fatalf("expected deduplicated stitched text, got %q (%+v)", res.Text, res.Words)
	}

	entries, err := os.ReadDir(scratchParent)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("ScratchDir not cleaned up: %v", entries)
	}

	t.Run("rejects non-16kHz mono 16-bit WAV before slicing", func(t *testing.T) {
		stereo44k := filepath.Join(audioDir, "stereo44k_30s.wav")
		// 30s of 44.1 kHz stereo (exceeds 28s chunking threshold)
		writeTestPCM16WAV(t, stereo44k, 44100, 2, make([]int16, 30*44100*2))

		wrappedCalled := false
		ctReject := NewChunkingTranscriber(&fakeWordTranscriber{
			fn: func(ctx context.Context, wavPath string) (Result, error) {
				wrappedCalled = true
				return Result{}, nil
			},
		}, "auto", slog.New(slog.NewTextHandler(io.Discard, nil))).(*ChunkingTranscriber)
		ctReject.ScratchDir = scratchParent

		_, err := ctReject.TranscribeWords(context.Background(), stereo44k)
		if err == nil || !strings.Contains(err.Error(), "16 kHz mono 16-bit PCM WAV") {
			t.Fatalf("expected 16 kHz mono 16-bit PCM WAV error, got %v", err)
		}
		if wrappedCalled {
			t.Fatalf("wrapped transcriber should not be called on invalid WAV format")
		}
	})
}

func TestFactoryForWithOptions(t *testing.T) {
	cfg := config.Default()
	cfg.Model = "whisper-base.en"
	cfg.Advanced.Chunking = "auto"
	res := Resolution{
		Selection: models.Selection{
			Runtime:   models.RuntimeWhisper,
			Placement: models.PlacementSubprocess,
		},
		ModelPath: "/tmp/model.bin",
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	trDefault, err := FactoryFor(cfg, res, logger)
	if err != nil {
		t.Fatalf("FactoryFor: %v", err)
	}
	ctDefault, ok := trDefault.(*ChunkingTranscriber)
	if !ok {
		t.Fatalf("expected *ChunkingTranscriber, got %T", trDefault)
	}
	if ctDefault.ScratchDir != "" {
		t.Fatalf("expected empty ScratchDir from FactoryFor, got %q", ctDefault.ScratchDir)
	}

	scratch := t.TempDir()
	trOpts, err := FactoryForWithOptions(cfg, res, logger, FactoryOptions{
		PromptOverride: "tillr, flapboard",
		ScratchDir:     scratch,
		Chunking:       "overlap",
	})
	if err != nil {
		t.Fatalf("FactoryForWithOptions: %v", err)
	}
	ctOpts, ok := trOpts.(*ChunkingTranscriber)
	if !ok {
		t.Fatalf("expected *ChunkingTranscriber, got %T", trOpts)
	}
	if ctOpts.ScratchDir != scratch || ctOpts.mode != "overlap" {
		t.Fatalf("unexpected chunking options: ScratchDir=%q mode=%q", ctOpts.ScratchDir, ctOpts.mode)
	}
	cli, ok := ctOpts.Unwrap().(*WhisperCli)
	if !ok {
		t.Fatalf("expected *WhisperCli, got %T", ctOpts.Unwrap())
	}
	if cli.Prompt != "tillr, flapboard" || cli.ScratchDir != scratch {
		t.Fatalf("unexpected WhisperCli options: Prompt=%q ScratchDir=%q", cli.Prompt, cli.ScratchDir)
	}
}
