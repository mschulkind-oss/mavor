package speech

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"math"
	"strings"
	"testing"

	"github.com/mschulkind-oss/mavor/internal/config"
)

func float64Ptr(v float64) *float64 { return &v }

func TestWordJSONSemantics(t *testing.T) {
	// With prob and EndSecInferred=false: endSecInferred omitted, prob present.
	w1 := Word{
		Text:     "hello",
		StartSec: 0.12,
		EndSec:   0.44,
		Prob:     float64Ptr(0.96),
	}
	b1, err := json.Marshal(w1)
	if err != nil {
		t.Fatal(err)
	}
	s1 := string(b1)
	if strings.Contains(s1, "endSecInferred") {
		t.Fatalf("expected endSecInferred omitted when false, got %s", s1)
	}
	if !strings.Contains(s1, `"prob":0.96`) {
		t.Fatalf("expected prob present, got %s", s1)
	}

	// Without prob and EndSecInferred=true: prob omitted, endSecInferred present.
	w2 := Word{
		Text:           "there",
		StartSec:       0.50,
		EndSec:         1.00,
		EndSecInferred: true,
	}
	b2, err := json.Marshal(w2)
	if err != nil {
		t.Fatal(err)
	}
	s2 := string(b2)
	if strings.Contains(s2, "prob") {
		t.Fatalf("expected prob omitted when nil, got %s", s2)
	}
	if !strings.Contains(s2, `"endSecInferred":true`) {
		t.Fatalf("expected endSecInferred present when true, got %s", s2)
	}
}

func TestResolveTranscribeConfig(t *testing.T) {
	base := config.Default()

	tests := []struct {
		name      string
		req       TranscribeRequest
		wantModel string
		wantGPU   string
		wantChunk string
		wantErr   string
	}{
		{
			name:      "default valid",
			req:       TranscribeRequest{JSON: true, WordTimestamps: true},
			wantModel: base.Model,
			wantGPU:   base.Advanced.GPU,
			wantChunk: "auto",
		},
		{
			name:    "word-timestamps requires json",
			req:     TranscribeRequest{WordTimestamps: true},
			wantErr: "--word-timestamps",
		},
		{
			name:    "invalid chunking mode",
			req:     TranscribeRequest{Chunking: "bogus"},
			wantErr: "chunking",
		},
		{
			name:      "valid chunking vad",
			req:       TranscribeRequest{Chunking: "vad"},
			wantModel: base.Model,
			wantGPU:   base.Advanced.GPU,
			wantChunk: "vad",
		},
		{
			name:      "valid chunking overlap",
			req:       TranscribeRequest{Chunking: "overlap"},
			wantModel: base.Model,
			wantGPU:   base.Advanced.GPU,
			wantChunk: "overlap",
		},
		{
			name:      "valid chunking off",
			req:       TranscribeRequest{Chunking: "off"},
			wantModel: base.Model,
			wantGPU:   base.Advanced.GPU,
			wantChunk: "off",
		},
		{
			name:    "server-url rejected on sherpa-onnx",
			req:     TranscribeRequest{Model: "parakeet-tdt-0.6b-v2", ServerURL: "http://127.0.0.1:8080"},
			wantErr: "sherpa-onnx",
		},
		{
			name:      "server-url accepted on whisper",
			req:       TranscribeRequest{Model: "whisper-base.en", ServerURL: "http://127.0.0.1:8080"},
			wantModel: "whisper-base.en",
			wantGPU:   base.Advanced.GPU,
			wantChunk: "auto",
		},
		{
			name:    "explicit hotwords rejected on whisper",
			req:     TranscribeRequest{Model: "whisper-base.en", Hotwords: "/tmp/hw.txt"},
			wantErr: "--hotwords",
		},
		{
			name:      "explicit hotwords accepted on sherpa-onnx",
			req:       TranscribeRequest{Model: "parakeet-tdt-0.6b-v2", Hotwords: "/tmp/hw.txt"},
			wantModel: "parakeet-tdt-0.6b-v2",
			wantGPU:   base.Advanced.GPU,
			wantChunk: "auto",
		},
		{
			name:    "explicit prompt rejected on sherpa-onnx",
			req:     TranscribeRequest{Model: "parakeet-tdt-0.6b-v2", Prompt: "tillr, flapboard"},
			wantErr: "--prompt",
		},
		{
			name:      "explicit prompt accepted on whisper with no-gpu",
			req:       TranscribeRequest{Model: "whisper-base.en", Prompt: "tillr, flapboard", NoGPU: true},
			wantModel: "whisper-base.en",
			wantGPU:   "off",
			wantChunk: "auto",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ResolveTranscribeConfig(base, tc.req)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("expected error containing %q, got %v", tc.wantErr, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got.Model != tc.wantModel || got.Advanced.GPU != tc.wantGPU || got.Advanced.Chunking != tc.wantChunk {
				t.Fatalf("got model=%q gpu=%q chunk=%q, want %q/%q/%q",
					got.Model, got.Advanced.GPU, got.Advanced.Chunking,
					tc.wantModel, tc.wantGPU, tc.wantChunk)
			}
		})
	}
}

func TestCapPromptString(t *testing.T) {
	var buf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&buf, nil))

	short := "tillr, flapboard, yolo-jail"
	if got := CapPromptString(short, logger); got != short {
		t.Fatalf("got %q, want %q", got, short)
	}
	if buf.Len() != 0 {
		t.Fatalf("expected no warning for short prompt, got %s", buf.String())
	}

	// Build a prompt exceeding WhisperPromptTokenCap (224 tokens).
	words := make([]string, 200)
	for i := range words {
		words[i] = "longword"
	}
	long := strings.Join(words, " ")
	capped := CapPromptString(long, logger)
	if len(capped) >= len(long) || capped == "" {
		t.Fatalf("expected truncated non-empty prompt, got len=%d (orig=%d)", len(capped), len(long))
	}
	if !strings.Contains(buf.String(), "WARN") {
		t.Fatalf("expected warning on truncation, got %q", buf.String())
	}
}

func TestAggregateSherpaTokensToWords_TDTAndInferred(t *testing.T) {
	// TDT with durations + log probs
	words := AggregateSherpaTokensToWords(
		[]string{"▁hel", "lo", "▁um", "▁world"},
		[]float32{0.12, 0.28, 0.88, 1.12},
		[]float32{0.16, 0.16, 0.16, 0.44},
		[]float32{-0.04, -0.04, -0.21, -0.06},
		2.0,
	)
	if len(words) != 3 || words[0].Text != "hello" || words[1].Text != "um" || words[2].Text != "world" {
		t.Fatalf("got %+v", words)
	}
	if words[0].EndSecInferred || words[0].Prob == nil {
		t.Fatalf("expected exact endSec and non-nil prob: %+v", words[0])
	}
	// Streaming without durations or log probs
	inferred := AggregateSherpaTokensToWords(
		[]string{"▁hi", "▁there"},
		[]float32{0.10, 0.50},
		nil, nil, 1.0,
	)
	if len(inferred) != 2 || !inferred[0].EndSecInferred || inferred[0].EndSec != 0.50 || inferred[0].Prob != nil {
		t.Fatalf("got %+v", inferred)
	}
	if !inferred[1].EndSecInferred || inferred[1].EndSec != 1.0 {
		t.Fatalf("expected last word endSec clamped to durationSec=1.0, got %+v", inferred[1])
	}
}

func TestAggregateSherpaTokensToWords_Table(t *testing.T) {
	t.Run("empty tokens", func(t *testing.T) {
		got := AggregateSherpaTokensToWords(nil, nil, nil, nil, 1.5)
		if got == nil || len(got) != 0 {
			t.Fatalf("expected non-nil empty slice, got %#v", got)
		}
	})

	t.Run("leading ASCII space and clamping", func(t *testing.T) {
		got := AggregateSherpaTokensToWords(
			[]string{" uh", " hello", " world"},
			[]float32{-0.10, 0.50, 0.40},  // negative & non-monotonic start
			[]float32{0.20, 0.30, 0.90},   // exceeds duration 1.0
			[]float32{0.10, -0.10, -0.20}, // positive log prob clamps to 1.0
			1.0,
		)
		if len(got) != 3 {
			t.Fatalf("got %d words: %+v", len(got), got)
		}
		if got[0].Text != "uh" || got[0].StartSec != 0 {
			t.Fatalf("got[0] = %+v", got[0])
		}
		if *got[0].Prob != 1.0 {
			t.Fatalf("expected prob clamped to 1.0, got %v", *got[0].Prob)
		}
		if got[2].StartSec < got[1].StartSec || got[2].EndSec > 1.0 {
			t.Fatalf("expected monotonic clamping <= 1.0, got %+v", got)
		}
	})
}

func TestParseWhisperFullJSON(t *testing.T) {
	raw := []byte(`{
		"transcription": [
			{
				"text": " [BLANK_AUDIO] hello, um (music) world *coughs*",
				"tokens": [
					{"text": "[_BEG_]", "offsets": {"from": 0, "to": 0}, "p": 0.99},
					{"text": " [", "offsets": {"from": 10, "to": 20}, "p": 0.90},
					{"text": "BLANK", "offsets": {"from": 20, "to": 30}, "p": 0.90},
					{"text": "_AUDIO]", "offsets": {"from": 30, "to": 40}, "p": 0.90},
					{"text": " hel", "offsets": {"from": 120, "to": 250}, "p": 0.81},
					{"text": "lo,", "offsets": {"from": 250, "to": 440}, "p": 1.0},
					{"text": "[_TT_22]", "offsets": {"from": 440, "to": 440}, "p": 0.99},
					{"text": " um", "offsets": {"from": 500, "to": 680}, "p": 0.75},
					{"text": " (music)", "offsets": {"from": 700, "to": 900}, "p": 0.80},
					{"text": " world", "offsets": {"from": 950, "to": 1400}, "p": 0.92},
					{"text": " *coughs*", "offsets": {"from": 1450, "to": 1600}, "p": 0.85},
					{"text": "<|endoftext|>", "offsets": {"from": 1600, "to": 1600}, "p": 0.99}
				]
			}
		]
	}`)

	res, err := ParseWhisperFullJSON(raw, 1.5)
	if err != nil {
		t.Fatalf("ParseWhisperFullJSON: %v", err)
	}
	if len(res.Words) != 3 {
		t.Fatalf("got %d words: %+v", len(res.Words), res.Words)
	}
	if res.Words[0].Text != "hello," || res.Words[1].Text != "um" || res.Words[2].Text != "world" {
		t.Fatalf("unexpected words: %+v", res.Words)
	}
	// Geometric mean of 0.81 and 1.0 is 0.90.
	if res.Words[0].Prob == nil || math.Abs(*res.Words[0].Prob-0.90) > 1e-6 {
		t.Fatalf("expected geometric mean prob 0.90, got %v", res.Words[0].Prob)
	}
	// Clamped to durationSec=1.5
	if res.Words[2].EndSec > 1.5 || res.Words[2].EndSec != 1.4 {
		t.Fatalf("unexpected endSec: %+v", res.Words[2])
	}
	if res.Text != "hello, um world" {
		t.Fatalf("got text %q, want %q", res.Text, "hello, um world")
	}
}

func TestParseServerVerboseJSON(t *testing.T) {
	t.Run("OpenAI words array without prob", func(t *testing.T) {
		raw := []byte(`{
			"text": "hello um world",
			"words": [
				{"word": "hello", "start": 0.10, "end": 0.40},
				{"word": "um", "start": 0.50, "end": 0.70},
				{"word": "world", "start": 0.80, "end": 1.20}
			]
		}`)
		res, err := ParseServerVerboseJSON(raw, 1.5)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(res.Words) != 3 || res.Words[0].Prob != nil {
			t.Fatalf("got %+v", res)
		}
	})

	t.Run("segments tokens with probs", func(t *testing.T) {
		raw := []byte(`{
			"text": "hello world",
			"segments": [{
				"text": "hello world",
				"tokens": [
					{"text": "[_BEG_]", "offsets": {"from": 0, "to": 0}, "p": 0.99},
					{"text": " hello", "offsets": {"from": 100, "to": 400}, "p": 0.90},
					{"text": " world", "offsets": {"from": 500, "to": 900}, "p": 0.80}
				]
			}]
		}`)
		res, err := ParseServerVerboseJSON(raw, 1.0)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(res.Words) != 2 || res.Words[0].Prob == nil {
			t.Fatalf("got %+v", res)
		}
	})

	t.Run("refuses when timings absent", func(t *testing.T) {
		raw := []byte(`{"text": "hello world", "segments": [{"text": "hello world", "start": 0, "end": 1.0, "tokens": [50364, 2425]}]}`)
		if _, err := ParseServerVerboseJSON(raw, 1.0); err == nil {
			t.Fatal("expected error when server omits word/token timings")
		}
	})
}

func TestStitchWordChunks(t *testing.T) {
	t.Run("silence split concatenation", func(t *testing.T) {
		chunks := []WordChunk{
			{
				StartSec: 0,
				EndSec:   18,
				Result: Result{
					Text: "first chunk",
					Words: []Word{
						{Text: "first", StartSec: 1.0, EndSec: 1.5},
						{Text: "chunk", StartSec: 1.6, EndSec: 2.0},
					},
				},
			},
			{
				StartSec: 18,
				EndSec:   30,
				Result: Result{
					Text: "second chunk",
					Words: []Word{
						{Text: "second", StartSec: 0.5, EndSec: 1.0},
						{Text: "chunk", StartSec: 1.1, EndSec: 1.5},
					},
				},
			},
		}
		got := StitchWordChunks(chunks, 30.0)
		if len(got.Words) != 4 {
			t.Fatalf("got %d words: %+v", len(got.Words), got.Words)
		}
		if got.Words[2].StartSec != 18.5 || got.Words[3].EndSec != 19.5 {
			t.Fatalf("expected shifted timestamps 18.5..19.5, got %+v", got.Words[2:])
		}
		if got.Text != "first chunk second chunk" {
			t.Fatalf("got text %q", got.Text)
		}
	})

	t.Run("overlap midpoint stitching", func(t *testing.T) {
		// Chunk 0: [0, 24], Chunk 1: [20, 40] -> overlap [20, 24], midpoint = 22.0.
		chunks := []WordChunk{
			{
				StartSec: 0,
				EndSec:   24,
				Result: Result{
					Words: []Word{
						{Text: "alpha", StartSec: 19.0, EndSec: 19.5},
						{Text: "bravo", StartSec: 20.5, EndSec: 21.0},
						{Text: "charlie", StartSec: 21.5, EndSec: 22.0},
						{Text: "delta", StartSec: 22.5, EndSec: 23.0},
					},
				},
			},
			{
				StartSec: 20,
				EndSec:   40,
				Result: Result{
					Words: []Word{
						{Text: "bravo", StartSec: 0.4, EndSec: 0.9},   // 20.4
						{Text: "charlie", StartSec: 1.4, EndSec: 1.9}, // 21.4
						{Text: "delta", StartSec: 2.6, EndSec: 3.1},   // 22.6
						{Text: "echo", StartSec: 4.5, EndSec: 5.0},    // 24.5
					},
				},
			},
		}
		got := StitchWordChunks(chunks, 40.0)
		wantTexts := []string{"alpha", "bravo", "charlie", "delta", "echo"}
		if len(got.Words) != len(wantTexts) {
			t.Fatalf("got %d words: %+v", len(got.Words), got.Words)
		}
		for i, w := range wantTexts {
			if got.Words[i].Text != w {
				t.Fatalf("word[%d] = %q, want %q", i, got.Words[i].Text, w)
			}
		}
		// delta came from chunk 1 (22.6) since chunk 0's delta was at 22.5 > 22.0 midpoint.
		if math.Abs(got.Words[3].StartSec-22.6) > 1e-6 {
			t.Fatalf("expected delta from right chunk at 22.6, got %+v", got.Words[3])
		}
	})
}
