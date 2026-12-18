package speech

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/mschulkind-oss/mavor/internal/audio"
	"github.com/mschulkind-oss/mavor/internal/config"
	"github.com/mschulkind-oss/mavor/internal/models"
)

// SherpaModelType represents supported Sherpa ONNX model architectures.
type SherpaModelType string

const (
	ModelTypeAuto         SherpaModelType = "auto"
	ModelTypeTransducer   SherpaModelType = "transducer"    // Parakeet-TDT, Zipformer Transducer
	ModelTypeMoonshine    SherpaModelType = "moonshine"     // Useful Sensors Moonshine
	ModelTypeZipformerCTC SherpaModelType = "zipformer_ctc" // Zipformer CTC
	ModelTypeSenseVoice   SherpaModelType = "sensevoice"    // Alibaba SenseVoice
	ModelTypeParaformer   SherpaModelType = "paraformer"    // FunASR Paraformer
	ModelTypeNemoCTC      SherpaModelType = "nemo_ctc"      // NeMo CTC
	ModelTypeWhisper      SherpaModelType = "whisper"       // Whisper ONNX
	ModelTypeCanary       SherpaModelType = "canary"        // NVIDIA NeMo Canary
	ModelTypeCohere       SherpaModelType = "cohere"        // Cohere Transcribe
	ModelTypeQwen3ASR     SherpaModelType = "qwen3_asr"     // Alibaba Qwen3-ASR
)

// CanaryModelConfig configures NVIDIA's Canary models, which are attention
// encoder-decoders: an encoder and a decoder, and no joiner. That layout used
// to fall through to paraformer, which reads different metadata and failed on
// a missing lfr_window_size.
type CanaryModelConfig struct {
	Encoder string
	Decoder string
	SrcLang string
	TgtLang string
	UsePnc  bool
}

// CohereModelConfig configures Cohere Transcribe, which is the same shape of
// thing as Canary — an attention encoder-decoder, encoder and decoder and no
// joiner — reading a different set of ONNX metadata and a different decoder
// interface, so it gets its own sub-config rather than borrowing Canary's.
//
// Language has no useful zero value here. Canary infers a source language
// when SrcLang is empty; sherpa-onnx refuses to build a Cohere recognizer at
// all with "Please specify a language for Cohere Transcribe", and accepts
// only the fourteen it was trained on (ar, de, el, en, es, fr, it, ja, ko,
// nl, pl, pt, vi, zh).
type CohereModelConfig struct {
	Encoder                     string
	Decoder                     string
	Language                    string
	UsePunct                    bool
	UseInverseTextNormalization bool
}

// SherpaModelInfo is what the file layout says about a model directory: which
// architecture it holds, and whether it decodes incrementally.
//
// Streaming is a separate axis from Type rather than another Type value,
// because it selects a different sherpa-onnx recognizer entirely — an
// OnlineRecognizer instead of an OfflineRecognizer — while the architecture
// underneath is the same transducer either way.
type SherpaModelInfo struct {
	Type      SherpaModelType
	Streaming bool
}

// TransducerModelConfig configures offline transducer models (e.g. Parakeet-TDT, Zipformer Transducer).
type TransducerModelConfig struct {
	Encoder string
	Decoder string
	Joiner  string
}

// MoonshineModelConfig configures offline Moonshine models (v1 and v2).
type MoonshineModelConfig struct {
	Preprocessor    string
	Encoder         string
	UncachedDecoder string
	CachedDecoder   string
	MergedDecoder   string
}

// ZipformerCTCModelConfig configures offline Zipformer CTC models.
type ZipformerCTCModelConfig struct {
	Model string
}

// SenseVoiceModelConfig configures offline SenseVoice models.
type SenseVoiceModelConfig struct {
	Model                       string
	Language                    string
	UseInverseTextNormalization int
}

// ParaformerModelConfig configures offline Paraformer models.
type ParaformerModelConfig struct {
	Encoder string
	Decoder string
	Model   string
}

// NemoCTCModelConfig configures offline NeMo CTC models.
type NemoCTCModelConfig struct {
	Model string
}

// WhisperModelConfig configures offline Whisper ONNX models.
type WhisperModelConfig struct {
	Encoder  string
	Decoder  string
	Language string
	Task     string
}

// Qwen3ASRModelConfig configures offline Qwen3-ASR models.
type Qwen3ASRModelConfig struct {
	ConvFrontend string
	Encoder      string
	Decoder      string
	Tokenizer    string
	Hotwords     string
	MaxTotalLen  int
	MaxNewTokens int
	Temperature  float32
	TopP         float32
	Seed         int
}

// OnlineTransducerConfig configures online/streaming transducer models.
type OnlineTransducerConfig struct {
	Encoder string
	Decoder string
	Joiner  string
}

// OnlineZipformerCTCConfig configures online/streaming Zipformer CTC models.
type OnlineZipformerCTCConfig struct {
	Model string
}

// OnlineParaformerConfig configures online/streaming Paraformer models.
type OnlineParaformerConfig struct {
	Encoder string
	Decoder string
}

// SherpaOfflineConfig contains complete parameters for instantiating an OfflineRecognizer.
type SherpaOfflineConfig struct {
	ModelType      SherpaModelType
	Transducer     TransducerModelConfig
	Moonshine      MoonshineModelConfig
	ZipformerCTC   ZipformerCTCModelConfig
	SenseVoice     SenseVoiceModelConfig
	Paraformer     ParaformerModelConfig
	NemoCTC        NemoCTCModelConfig
	Whisper        WhisperModelConfig
	Canary         CanaryModelConfig
	Cohere         CohereModelConfig
	Qwen3ASR       Qwen3ASRModelConfig
	Tokens         string
	NumThreads     int
	Provider       string
	DecodingMethod string
	MaxActivePaths int
	HotwordsFile   string
	HotwordsScore  float32
	BlankPenalty   float32
	RuleFsts       string
	RuleFars       string
	SampleRate     int
	FeatureDim     int
}

// SherpaOnlineConfig contains complete parameters for instantiating an OnlineRecognizer.
type SherpaOnlineConfig struct {
	ModelType      SherpaModelType
	Transducer     OnlineTransducerConfig
	ZipformerCTC   OnlineZipformerCTCConfig
	Paraformer     OnlineParaformerConfig
	Tokens         string
	NumThreads     int
	Provider       string
	DecodingMethod string
	MaxActivePaths int
	HotwordsFile   string
	HotwordsScore  float32
	BlankPenalty   float32
	RuleFsts       string
	RuleFars       string
	SampleRate     int
	FeatureDim     int
}

// SherpaRecognizer is the common recognizer backend interface.
// It is implemented by real CGO recognizers (offline or online) and test mocks.
type SherpaRecognizer interface {
	DecodeAudio(ctx context.Context, sampleRate int, samples []float32) (string, error)
	Close() error
}

// SherpaTokenResult holds the raw token-level output from a sherpa-onnx
// recognizer (offline or online).
type SherpaTokenResult struct {
	Text       string
	Tokens     []string
	Timestamps []float32
	Durations  []float32
	YsLogProbs []float32
}

// SherpaWordRecognizer is an optional interface implemented by SherpaRecognizer
// backends that can return token-level timing results.
type SherpaWordRecognizer interface {
	DecodeAudioWords(ctx context.Context, sampleRate int, samples []float32) (SherpaTokenResult, error)
}

// SherpaStreamRecognizer is an optional interface implemented by recognizers that support chunk streaming.
type SherpaStreamRecognizer interface {
	StartStream(ctx context.Context) error
	FeedChunk(ctx context.Context, chunk []byte) (string, error)
	StopStream(ctx context.Context) (string, error)
}

// RecognizerBuilderFunc builds a SherpaRecognizer from configuration.
type RecognizerBuilderFunc func(cfg config.Config, sc SherpaOfflineConfig, logger *slog.Logger) (SherpaRecognizer, error)

// DefaultOfflineRecognizerBuilder is set by sherpa_cgo.go's init, which is
// unconditional: mavor has one build and it links sherpa-onnx. A test may
// still swap it for a fake.
var DefaultOfflineRecognizerBuilder RecognizerBuilderFunc

// OnlineRecognizerBuilderFunc builds a streaming SherpaRecognizer.
type OnlineRecognizerBuilderFunc func(cfg config.Config, sc SherpaOnlineConfig, logger *slog.Logger) (SherpaRecognizer, error)

// DefaultOnlineRecognizerBuilder is set the same way, and for the same reason.
//
// It was written, and then nothing called it: every model went through the
// offline builder, so no streaming model had ever been loaded and the
// streaming path had never run. Loading a streaming transducer offline is not
// a soft failure — sherpa-onnx rejects the encoder's input shapes and aborts
// the process — which is why both catalogued streaming models simply died.
var DefaultOnlineRecognizerBuilder OnlineRecognizerBuilderFunc

// SherpaTranscriber implements the Transcriber and StreamTranscriber interfaces for in-process sherpa-onnx inference.
type SherpaTranscriber struct {
	Config            config.Config
	SherpaConfig      SherpaOfflineConfig
	ModelDir          string
	Logger            *slog.Logger
	Recognizer        SherpaRecognizer
	RecognizerBuilder RecognizerBuilderFunc

	// Streaming and the online fields are set when the model decodes
	// incrementally, in which case Start builds an OnlineRecognizer and the
	// offline SherpaConfig is unused.
	Streaming               bool
	SherpaOnlineConfig      SherpaOnlineConfig
	OnlineRecognizerBuilder OnlineRecognizerBuilderFunc

	// Chunking controls in-memory segmentation for TranscribeWords
	// ("auto", "vad", "overlap", or "off"). Empty defaults to "auto".
	Chunking string

	mu      sync.Mutex
	started bool
}

// StartStream initializes a new streaming recognition session if supported by backend.
func (s *SherpaTranscriber) StartStream(ctx context.Context) error {
	s.mu.Lock()
	if !s.started || s.Recognizer == nil {
		s.mu.Unlock()
		if err := s.Start(ctx); err != nil {
			return err
		}
		s.mu.Lock()
	}
	rec := s.Recognizer
	s.mu.Unlock()

	if sr, ok := rec.(SherpaStreamRecognizer); ok {
		return sr.StartStream(ctx)
	}
	return nil
}

// FeedChunk sends raw PCM audio bytes (16kHz mono s16le) to the active streaming recognizer.
func (s *SherpaTranscriber) FeedChunk(ctx context.Context, chunk []byte) (string, error) {
	s.mu.Lock()
	rec := s.Recognizer
	s.mu.Unlock()

	if sr, ok := rec.(SherpaStreamRecognizer); ok {
		return sr.FeedChunk(ctx, chunk)
	}
	// Not a silent "": a SherpaTranscriber satisfies StreamTranscriber
	// whatever it loaded, so an offline recognizer reached here would feed
	// audio into nothing and return empty text forever, with no error and
	// nothing in the log. That is indistinguishable from a working preview
	// that has not spoken yet, and it is the reason this returns an error.
	return "", fmt.Errorf("speech: model %q cannot decode while you speak — it loaded an offline recognizer", s.ModelDir)
}

// StopStream concludes the active streaming session and returns any final accumulated text.
func (s *SherpaTranscriber) StopStream(ctx context.Context) (string, error) {
	s.mu.Lock()
	rec := s.Recognizer
	s.mu.Unlock()

	if sr, ok := rec.(SherpaStreamRecognizer); ok {
		return sr.StopStream(ctx)
	}
	return "", nil
}

// NewSherpaTranscriber constructs a SherpaTranscriber with resolved model directory and configuration.
func NewSherpaTranscriber(cfg config.Config, logger *slog.Logger) (*SherpaTranscriber, error) {
	if logger == nil {
		logger = slog.Default()
	}

	modelDir, err := ResolveSherpaModelDir(cfg)
	if err != nil {
		return nil, fmt.Errorf("speech: resolve sherpa model directory: %w", err)
	}

	modelName := cfg.Model

	// Streaming has to be decided before the model is opened. sherpa-onnx
	// offers no way to ask a file which recognizer it wants, and guessing
	// wrong aborts the process rather than returning an error.
	info, err := DetectSherpaModel(modelDir, modelName)
	if err != nil {
		return nil, fmt.Errorf("speech: identify sherpa model: %w", err)
	}

	t := &SherpaTranscriber{
		Config:                  cfg,
		ModelDir:                modelDir,
		Logger:                  logger,
		Streaming:               info.Streaming,
		RecognizerBuilder:       DefaultOfflineRecognizerBuilder,
		OnlineRecognizerBuilder: DefaultOnlineRecognizerBuilder,
	}

	if info.Streaming {
		oc, err := BuildSherpaOnlineConfig(cfg)
		if err != nil {
			return nil, fmt.Errorf("speech: build sherpa online config: %w", err)
		}
		t.SherpaOnlineConfig = oc
		// Carried so logs and callers can still ask what architecture this is.
		t.SherpaConfig = SherpaOfflineConfig{
			ModelType: oc.ModelType, Tokens: oc.Tokens,
			NumThreads: oc.NumThreads, Provider: oc.Provider,
		}
		return t, nil
	}

	sc, err := BuildSherpaOfflineConfig(cfg)
	if err != nil {
		return nil, fmt.Errorf("speech: build sherpa offline config: %w", err)
	}
	t.SherpaConfig = sc
	return t, nil
}

// Start warms up and initializes the underlying sherpa recognizer.
func (s *SherpaTranscriber) Start(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.started && s.Recognizer != nil {
		return nil
	}

	if s.Recognizer == nil {
		switch {
		case s.Streaming:
			if s.OnlineRecognizerBuilder == nil {
				return fmt.Errorf("speech: sherpa streaming recognizer not initialized (no injected recognizer, and the linked-in builder was cleared)")
			}
			rec, err := s.OnlineRecognizerBuilder(s.Config, s.SherpaOnlineConfig, s.Logger)
			if err != nil {
				return fmt.Errorf("speech: initialize sherpa streaming recognizer: %w", err)
			}
			s.Recognizer = rec
		default:
			if s.RecognizerBuilder == nil {
				return fmt.Errorf("speech: sherpa recognizer not initialized (no injected recognizer, and the linked-in builder was cleared)")
			}
			rec, err := s.RecognizerBuilder(s.Config, s.SherpaConfig, s.Logger)
			if err != nil {
				return fmt.Errorf("speech: initialize sherpa recognizer: %w", err)
			}
			s.Recognizer = rec
		}
	}

	s.started = true
	if s.Logger != nil {
		s.Logger.Info("speech: sherpa recognizer started",
			"model_type", s.SherpaConfig.ModelType,
			"streaming", s.Streaming,
			"model_dir", s.ModelDir,
			"threads", s.SherpaConfig.NumThreads,
			"provider", s.SherpaConfig.Provider,
		)
	}
	return nil
}

// Close releases resources held by the SherpaRecognizer.
func (s *SherpaTranscriber) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()

	var err error
	if s.Recognizer != nil {
		err = s.Recognizer.Close()
		s.Recognizer = nil
	}
	s.started = false
	return err
}

// IsStarted returns whether the transcriber has been started.
func (s *SherpaTranscriber) IsStarted() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.started
}

// Transcribe reads the audio file at wavPath and returns the transcribed text.
func (s *SherpaTranscriber) Transcribe(ctx context.Context, wavPath string) (string, error) {
	log := s.Logger
	if log == nil {
		log = slog.Default()
	}

	if err := ctx.Err(); err != nil {
		return "", err
	}

	s.mu.Lock()
	if !s.started || s.Recognizer == nil {
		s.mu.Unlock()
		if err := s.Start(ctx); err != nil {
			return "", err
		}
		s.mu.Lock()
	}
	rec := s.Recognizer
	s.mu.Unlock()

	sampleRate, samples, err := ReadWAVAudio(wavPath)
	if err != nil {
		return "", fmt.Errorf("speech: read wav %s: %w", wavPath, err)
	}

	durationSec := float64(len(samples)) / float64(sampleRate)
	log.Info("speech: running sherpa inference",
		"wav", wavPath,
		"sample_rate", sampleRate,
		"sample_count", len(samples),
		"duration_sec", fmt.Sprintf("%.2f", durationSec),
	)

	start := time.Now()
	text, err := rec.DecodeAudio(ctx, sampleRate, samples)
	elapsed := time.Since(start)

	if err != nil {
		return "", fmt.Errorf("speech: sherpa decode %s: %w", wavPath, err)
	}

	trimmed := strings.TrimSpace(text)
	log.Info("speech: sherpa transcript ready",
		"wav", wavPath,
		"duration_ms", elapsed.Milliseconds(),
		"text_len", len(trimmed),
		"text_preview", truncate(trimmed, 200),
	)

	return trimmed, nil
}

// TranscribeWords reads the audio file at wavPath, runs in-memory chunking if
// configured and longer than DefaultMaxChunkDuration, and returns word-level
// timestamps and optional probabilities.
func (s *SherpaTranscriber) TranscribeWords(ctx context.Context, wavPath string) (Result, error) {
	log := s.Logger
	if log == nil {
		log = slog.Default()
	}

	if err := ctx.Err(); err != nil {
		return Result{}, err
	}

	s.mu.Lock()
	if !s.started || s.Recognizer == nil {
		s.mu.Unlock()
		if err := s.Start(ctx); err != nil {
			return Result{}, err
		}
		s.mu.Lock()
	}
	rec := s.Recognizer
	s.mu.Unlock()

	wordRec, ok := rec.(SherpaWordRecognizer)
	if !ok {
		return Result{}, fmt.Errorf("speech: sherpa recognizer %T does not support word timestamps", rec)
	}

	sampleRate, samples, err := ReadWAVAudio(wavPath)
	if err != nil {
		return Result{}, fmt.Errorf("speech: read wav %s: %w", wavPath, err)
	}
	if len(samples) == 0 || sampleRate <= 0 {
		return Result{Words: []Word{}}, nil
	}

	durationSec := float64(len(samples)) / float64(sampleRate)
	mode := strings.ToLower(strings.TrimSpace(s.Chunking))
	if mode == "" {
		mode = "auto"
	}

	log.Info("speech: running sherpa word inference",
		"wav", wavPath,
		"sample_rate", sampleRate,
		"sample_count", len(samples),
		"duration_sec", fmt.Sprintf("%.2f", durationSec),
		"chunking", mode,
	)

	if durationSec <= DefaultMaxChunkDuration.Seconds() || mode == "off" {
		tokRes, err := wordRec.DecodeAudioWords(ctx, sampleRate, samples)
		if err != nil {
			return Result{}, fmt.Errorf("speech: sherpa decode %s: %w", wavPath, err)
		}
		words := AggregateSherpaTokensToWords(tokRes.Tokens, tokRes.Timestamps, tokRes.Durations, tokRes.YsLogProbs, durationSec)
		return Result{
			Text:  joinWordTexts(words),
			Words: words,
		}, nil
	}

	var slices [][2]int
	switch mode {
	case "overlap":
		slices = sherpaOverlapSlices(len(samples), sampleRate, DefaultSlidingWindowDuration, DefaultOverlapDuration)
	case "vad":
		slices = sherpaSilenceSlices(samples, sampleRate, DefaultMinChunkDuration, DefaultMaxChunkDuration, audio.SpeechRMSThreshold)
		if len(slices) == 0 {
			slices = [][2]int{{0, len(samples)}}
		}
	default: // "auto"
		slices = sherpaSilenceSlices(samples, sampleRate, DefaultMinChunkDuration, DefaultMaxChunkDuration, audio.SpeechRMSThreshold)
		if len(slices) == 0 {
			slices = sherpaOverlapSlices(len(samples), sampleRate, DefaultSlidingWindowDuration, DefaultOverlapDuration)
		}
	}

	chunks := make([]WordChunk, 0, len(slices))
	for i, sl := range slices {
		if err := ctx.Err(); err != nil {
			return Result{}, err
		}
		startSample, endSample := sl[0], sl[1]
		if endSample <= startSample {
			continue
		}
		chunkDur := float64(endSample-startSample) / float64(sampleRate)
		tokRes, err := wordRec.DecodeAudioWords(ctx, sampleRate, samples[startSample:endSample])
		if err != nil {
			return Result{}, fmt.Errorf("speech: sherpa decode chunk %d of %s: %w", i, wavPath, err)
		}
		words := AggregateSherpaTokensToWords(tokRes.Tokens, tokRes.Timestamps, tokRes.Durations, tokRes.YsLogProbs, chunkDur)
		chunks = append(chunks, WordChunk{
			StartSec: float64(startSample) / float64(sampleRate),
			EndSec:   float64(endSample) / float64(sampleRate),
			Result: Result{
				Text:  joinWordTexts(words),
				Words: words,
			},
		})
	}

	return StitchWordChunks(chunks, durationSec), nil
}

func sherpaSilenceSlices(samples []float32, sampleRate int, minChunk, maxChunk time.Duration, threshold float64) [][2]int {
	if sampleRate <= 0 || len(samples) == 0 {
		return nil
	}
	if threshold <= 0 {
		threshold = audio.SpeechRMSThreshold
	}
	frameSamples := int(time.Duration(sampleRate) * audio.FrameDuration / time.Second)
	if frameSamples <= 0 {
		frameSamples = 1
	}
	numFrames := len(samples) / frameSamples
	if numFrames == 0 {
		return nil
	}

	frameRMS := make([]float64, numFrames)
	for f := 0; f < numFrames; f++ {
		off := f * frameSamples
		var sumSq float64
		for _, s := range samples[off : off+frameSamples] {
			v := float64(s)
			sumSq += v * v
		}
		frameRMS[f] = math.Sqrt(sumSq / float64(frameSamples))
	}

	totalDur := time.Duration(float64(len(samples)) / float64(sampleRate) * float64(time.Second))
	var splitSamples []int
	curStart := time.Duration(0)

	for curStart+maxChunk < totalDur {
		searchStart := curStart + minChunk
		searchEnd := curStart + maxChunk
		if searchEnd > totalDur {
			searchEnd = totalDur
		}

		startFrame := int(searchStart / audio.FrameDuration)
		endFrame := int(searchEnd / audio.FrameDuration)
		if startFrame >= len(frameRMS) {
			break
		}
		if endFrame > len(frameRMS) {
			endFrame = len(frameRMS)
		}
		if startFrame >= endFrame {
			startFrame = endFrame - 1
			if startFrame < 0 {
				startFrame = 0
			}
		}

		bestFrame := -1
		minRMS := math.MaxFloat64
		longestRunStart := -1
		longestRunLen := 0
		curRunStart := -1
		curRunLen := 0

		for i := startFrame; i < endFrame; i++ {
			rms := frameRMS[i]
			if rms < minRMS {
				minRMS = rms
				bestFrame = i
			}
			if rms < threshold {
				if curRunStart == -1 {
					curRunStart = i
					curRunLen = 1
				} else {
					curRunLen++
				}
				if curRunLen > longestRunLen {
					longestRunLen = curRunLen
					longestRunStart = curRunStart
				}
			} else {
				curRunStart = -1
				curRunLen = 0
			}
		}

		splitFrame := bestFrame
		if longestRunLen >= 3 {
			splitFrame = longestRunStart + longestRunLen/2
		}

		splitSample := splitFrame * frameSamples
		splitTime := time.Duration(splitFrame) * audio.FrameDuration
		if splitTime <= curStart || (len(splitSamples) > 0 && splitSample <= splitSamples[len(splitSamples)-1]) {
			splitTime = curStart + maxChunk
			splitSample = int(splitTime.Seconds() * float64(sampleRate))
		}
		if splitSample >= len(samples) {
			break
		}
		splitSamples = append(splitSamples, splitSample)
		curStart = splitTime
	}

	if len(splitSamples) == 0 {
		return nil
	}

	slices := make([][2]int, 0, len(splitSamples)+1)
	prev := 0
	for _, sp := range splitSamples {
		if sp > prev {
			slices = append(slices, [2]int{prev, sp})
			prev = sp
		}
	}
	if prev < len(samples) {
		slices = append(slices, [2]int{prev, len(samples)})
	}
	return slices
}

func sherpaOverlapSlices(totalSamples, sampleRate int, window, overlap time.Duration) [][2]int {
	if totalSamples <= 0 || sampleRate <= 0 {
		return nil
	}
	winSamples := int(window.Seconds() * float64(sampleRate))
	ovSamples := int(overlap.Seconds() * float64(sampleRate))
	if winSamples <= 0 || winSamples >= totalSamples {
		return [][2]int{{0, totalSamples}}
	}
	step := winSamples - ovSamples
	if step <= 0 {
		step = winSamples
	}

	var slices [][2]int
	for start := 0; start < totalSamples; start += step {
		end := start + winSamples
		if end > totalSamples {
			end = totalSamples
		}
		slices = append(slices, [2]int{start, end})
		if end == totalSamples {
			break
		}
	}
	return slices
}

// ResolveSherpaModelDir locates the model directory according to standard resolution order:
// 1. cfg.Model as explicit path if exists
// 2. $XDG_DATA_HOME/mavor/models/sherpa/<model>
// 3. $XDG_DATA_HOME/mavor/models/<model>
// 4. cfg.Paths.Models/sherpa/<model>
// 5. cfg.Paths.Models/<model>
// 6. $XDG_DATA_HOME/mavor/models/sherpa/ (base)
// 7. cfg.Paths.Models/sherpa/ (base) or cfg.Paths.Models
func ResolveSherpaModelDir(cfg config.Config) (string, error) {
	modelName := cfg.Model

	// A catalog entry may live on disk under a different directory than its
	// name. `fastconformer-streaming` pins TargetDir to "parakeet" so the
	// rename did not orphan an existing multi-hundred-megabyte download —
	// and looking the model up by NAME then failed to find what `models
	// pull` had just written, so the model was unusable from a clean start.
	// The download and the lookup have to agree, and TargetDir is what the
	// download uses.
	if m, ok := models.Lookup(modelName); ok && m.TargetDir != "" {
		modelName = m.TargetDir
	}

	// 1. Check if modelName is an existing directory
	if modelName != "" {
		expanded := config.ExpandPath(modelName)
		if fi, err := os.Stat(expanded); err == nil && fi.IsDir() {
			return expanded, nil
		}
	}

	dataHome := config.XDGDataHome()
	var specificCandidates []string
	if modelName != "" {
		specificCandidates = append(specificCandidates,
			filepath.Join(dataHome, "mavor", "models", "sherpa", modelName),
			filepath.Join(dataHome, "mavor", "models", modelName),
		)
		if cfg.Paths.Models != "" {
			specificCandidates = append(specificCandidates,
				filepath.Join(cfg.Paths.Models, "sherpa", modelName),
				filepath.Join(cfg.Paths.Models, modelName),
			)
		}
	}

	for _, dir := range specificCandidates {
		if fi, err := os.Stat(dir); err == nil && fi.IsDir() {
			return dir, nil
		}
	}

	var baseCandidates []string
	baseCandidates = append(baseCandidates,
		filepath.Join(dataHome, "mavor", "models", "sherpa"),
	)
	if cfg.Paths.Models != "" {
		baseCandidates = append(baseCandidates,
			filepath.Join(cfg.Paths.Models, "sherpa"),
			cfg.Paths.Models,
		)
	}

	for _, dir := range baseCandidates {
		if fi, err := os.Stat(dir); err == nil && fi.IsDir() {
			if containsSherpaModelFiles(dir) {
				return dir, nil
			}
		}
	}

	allCandidates := append(specificCandidates, baseCandidates...)
	return "", fmt.Errorf("speech: sherpa model %q not found in candidate paths %v — run `mavor models pull %s`", modelName, allCandidates, modelName)
}

func containsSherpaModelFiles(dir string) bool {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	hasTokens := false
	hasOnnx := false
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := strings.ToLower(e.Name())
		if strings.HasSuffix(name, ".onnx") || strings.HasSuffix(name, ".ort") {
			hasOnnx = true
		}
		if name == "tokens.txt" || name == "bpe.model" || name == "vocab.txt" {
			hasTokens = true
		}
	}
	if hasOnnx && hasTokens {
		return true
	}
	return findFile(dir, "conv_frontend.onnx", "conv_frontend.int8.onnx") != "" &&
		findQwen3TokenizerDir(dir) != ""
}

// findQwen3TokenizerDir locates the tokenizer directory for Qwen3-ASR models,
// checking <modelDir>/tokenizer first and then <modelDir> itself. All three
// files sherpa-onnx's OfflineQwen3ASRModelConfig::Validate checks must exist.
func findQwen3TokenizerDir(modelDir string) string {
	for _, cand := range []string{filepath.Join(modelDir, "tokenizer"), modelDir} {
		ok := true
		for _, f := range []string{"vocab.json", "merges.txt", "tokenizer_config.json"} {
			fi, err := os.Stat(filepath.Join(cand, f))
			if err != nil || fi.IsDir() {
				ok = false
				break
			}
		}
		if ok {
			return cand
		}
	}
	return ""
}

// DetectSherpaModelType inspects the directory contents and model name to determine model architecture.
// DetectSherpaModelType reports the architecture of a model directory. It is
// the single-value form of DetectSherpaModel, kept because callers and
// configuration both speak in model types.
func DetectSherpaModelType(modelDir string, modelName string) (SherpaModelType, error) {
	info, err := DetectSherpaModel(modelDir, modelName)
	return info.Type, err
}

// DetectSherpaModel works out what is in a model directory by looking at the
// files, falling back to the model's name only where the files genuinely
// cannot tell two architectures apart.
//
// That order is the fix for a class of bug rather than one bug. The previous
// detector asked the name first, so `parakeet-ctc` — a CTC model with a single
// model.onnx — was declared a transducer because its name contains "parakeet",
// and then failed looking for a joiner that was never there. Ten of the
// thirteen catalogued sherpa models could not be loaded, and every failure
// traced back to evidence being consulted in the wrong order.
//
// Where the name is still consulted it is because the layout is honestly
// ambiguous: SenseVoice, NeMo CTC and a bare zipformer CTC can all ship as
// nothing but model.onnx plus tokens.txt. Those cases are marked below, and
// each has a layout signal tried first.
func DetectSherpaModel(modelDir string, modelName string) (SherpaModelInfo, error) {
	// modelName may be a catalog name or a full path — configuration accepts
	// either — so match on the base name only. Matching the whole path lets
	// any directory above the model decide its architecture: a model kept in
	// ~/streaming-models/ would be routed to the streaming recognizer no
	// matter what it actually is.
	cleanName := strings.ToLower(filepath.Base(strings.TrimRight(modelName, string(filepath.Separator))))

	// Moonshine is unmistakable: v1 ships a separate preprocessor and v2 ships
	// a merged decoder / .ort encoder+decoder layout.
	if findFile(modelDir, "preprocess.onnx", "preprocessor.onnx", "preprocess.int8.onnx",
		"preprocessor.int8.onnx", "merged_decoder.onnx", "merged_decoder.int8.onnx",
		"merged_decoder.ort", "decoder_model_merged.ort", "decoder_model_merged.onnx",
		"decoder_model_merged.int8.onnx", "encoder_model.ort", "uncached_decode*.onnx") != "" {
		return SherpaModelInfo{Type: ModelTypeMoonshine}, nil
	}

	// Qwen3-ASR always ships conv_frontend. Must run before
	// the encoder+decoder check below so it is not misread as Canary.
	if findFile(modelDir, "conv_frontend.onnx", "conv_frontend.int8.onnx") != "" {
		return SherpaModelInfo{Type: ModelTypeQwen3ASR}, nil
	}

	// Encoder + decoder + joiner is a transducer, whatever it is called. The
	// globs matter here: the zipformer artifacts name these files after the
	// training run, not after their role.
	encoder := findFile(modelDir, "encoder.onnx", "encoder.int8.onnx", "encoder-*.onnx", "encode.onnx", "encode.int8.onnx")
	decoder := findFile(modelDir, "decoder.onnx", "decoder.int8.onnx", "decoder-*.onnx")
	joiner := findFile(modelDir, "joiner.onnx", "joiner.int8.onnx", "joiner-*.onnx", "join.onnx")

	if encoder != "" && decoder != "" && joiner != "" {
		return SherpaModelInfo{
			Type:      ModelTypeTransducer,
			Streaming: isStreamingLayout(modelDir, cleanName),
		}, nil
	}

	// Encoder and decoder with no joiner is an attention encoder-decoder:
	// Whisper, Canary or Cohere Transcribe. Each needs its own reader; none of
	// them is a paraformer, which is what this layout used to be called.
	if encoder != "" && decoder != "" {
		if strings.Contains(cleanName, "whisper") {
			return SherpaModelInfo{Type: ModelTypeWhisper}, nil
		}
		// Ambiguous by layout, and this one is worth spelling out because a
		// signal that looks decisive is not. Cohere Transcribe extracts to
		// exactly what Canary extracts to — encoder.int8.onnx,
		// decoder.int8.onnx, tokens.txt and a test_wavs directory — with one
		// extra file: encoder.int8.onnx.data, the sidecar ONNX writes when a
		// graph's weights cross protobuf's 2 GB message limit. That sidecar is
		// a fact about how large this particular export happens to be, not
		// about its architecture: a bigger Canary export would grow one too,
		// and a detector keyed on it would then feed a Canary model to the
		// Cohere reader. That is the bug class this function is ordered to
		// prevent, so the sidecar is deliberately not consulted.
		//
		// The evidence sherpa-onnx itself uses is the encoder's ONNX metadata,
		// where model_type reads "cohere-transcribe-03-2026". Reaching it from
		// Go means an ONNX dependency or a byte scan over the tail of a
		// multi-gigabyte file, for a distinction the directory name already
		// makes — so the name decides, as it does for SenseVoice below.
		if strings.Contains(cleanName, "cohere") {
			return SherpaModelInfo{Type: ModelTypeCohere}, nil
		}
		return SherpaModelInfo{Type: ModelTypeCanary}, nil
	}

	// From here the directory holds a single model file, and the layout has
	// only two more things to say before the name has to decide.

	// A paraformer ships its FunASR configuration alongside the model. This
	// pair is what tells it apart from every other lone-model.onnx layout.
	if findFile(modelDir, "config.yaml") != "" && findFile(modelDir, "tokens.json") != "" {
		return SherpaModelInfo{Type: ModelTypeParaformer}, nil
	}

	// A zipformer CTC ships a word table next to its tokens.
	if findFile(modelDir, "words.txt") != "" {
		return SherpaModelInfo{Type: ModelTypeZipformerCTC}, nil
	}

	// Ambiguous by layout: SenseVoice and NeMo CTC are both a lone model.onnx
	// with a tokens.txt. The name is the only evidence left.
	if strings.Contains(cleanName, "sensevoice") || strings.Contains(cleanName, "sense_voice") {
		return SherpaModelInfo{Type: ModelTypeSenseVoice}, nil
	}
	if strings.Contains(cleanName, "paraformer") {
		return SherpaModelInfo{Type: ModelTypeParaformer}, nil
	}
	if strings.Contains(cleanName, "zipformer") {
		return SherpaModelInfo{Type: ModelTypeZipformerCTC}, nil
	}
	if strings.Contains(cleanName, "whisper") {
		return SherpaModelInfo{Type: ModelTypeWhisper}, nil
	}

	if findFile(modelDir, "model.onnx", "model.int8.onnx") != "" {
		return SherpaModelInfo{Type: ModelTypeNemoCTC}, nil
	}

	return SherpaModelInfo{}, fmt.Errorf("speech: cannot tell what kind of model %s holds — it has no recognised encoder/decoder/joiner, preprocessor or model.onnx. A model mavor cannot identify has to be installed the way `mavor models pull` installs one; there is no config key that describes a layout", modelDir)
}

// isStreamingLayout reports whether a transducer decodes incrementally.
//
// sherpa-onnx builds streaming and offline transducers from the same three
// files, and loading one as the other is not a graceful failure: the offline
// reader rejects a streaming encoder's inputs and aborts the process from C++.
// So this has to be decided before the model is opened, from the two signals
// that survive extraction — the chunk geometry sherpa bakes into streaming
// filenames, and the upstream artifact directory left behind by the tarball,
// whose name says "streaming" for exactly these models.
func isStreamingLayout(modelDir, cleanName string) bool {
	// Chunked filenames: encoder-epoch-99-avg-1-chunk-16-left-128.onnx.
	if findFile(modelDir, "*chunk-*.onnx") != "" {
		return true
	}
	if saysStreaming(cleanName) {
		return true
	}
	// The extracted tarball leaves its own top-level directory behind, and
	// sherpa-onnx names its releases for what they are. This is the only
	// evidence that identifies `parakeet`, whose own files carry no chunk
	// marker and whose catalog name says nothing either way.
	if entries, err := os.ReadDir(modelDir); err == nil {
		for _, e := range entries {
			n := strings.ToLower(e.Name())
			if strings.HasPrefix(n, "sherpa-onnx-") && saysStreaming(n) {
				return true
			}
		}
	}
	return false
}

// saysStreaming reports whether a name claims to be a streaming model.
//
// The "non-streaming" check is not defensive tidiness. sherpa-onnx ships
// parakeet-unified-en as sherpa-onnx-nemo-parakeet-unified-en-0.6b-int8-// non-streaming, and a plain substring test for "streaming" matches it —
// routing an offline model to the streaming recognizer, which then fails on a
// missing window_size. The word that is present says the opposite of what the
// naive match concludes, so it has to be ruled out first.
func saysStreaming(name string) bool {
	if strings.Contains(name, "non-streaming") || strings.Contains(name, "non_streaming") {
		return false
	}
	return strings.Contains(name, "streaming") || strings.Contains(name, "online")
}

// decoding is how a sherpa recognizer will search: the method, the hotwords
// file it reads if any, and the two numbers that only mean something under
// beam search.
type decoding struct {
	Method         string
	HotwordsFile   string
	HotwordsScore  float32
	MaxActivePaths int
}

// beamMaxActivePaths is the beam width used when vocabulary turns beam search
// on. It is upstream's default. It has to be stated rather than left at the
// zero value: the C API takes the number as given, and a beam of zero paths
// decodes nothing.
const beamMaxActivePaths = 4

// resolveDecoding picks the decoding method, hotwords file and boost for a
// sherpa recognizer, from the [vocabulary] table and the architecture of the
// model that will run.
//
// The user never chooses a decoding method: on LibriSpeech the zipformer
// transducer scores 2.17% word error rate greedy and 2.15% with modified beam
// search, for several times the decoder work, and every non-transducer model
// aborts on anything but greedy. The one thing beam search buys is hotwords,
// so configuring vocabulary is what turns it on — and only on the models that
// can use it. See docs/design/configuration-surface.md §7.
//
// A non-transducer model with a vocabulary configured is not an error. sherpa-onnx
// implements contextual biasing inside transducer beam search and nowhere
// else, so there is nothing to fail: the phrases are ignored, `mavor doctor`
// says so, and the model transcribes as it otherwise would.
func resolveDecoding(cfg config.Config, modelType SherpaModelType, logger *slog.Logger) decoding {
	if logger == nil {
		logger = slog.Default()
	}

	vocab := LoadVocabulary(cfg, logger)
	greedy := decoding{Method: "greedy_search", HotwordsScore: vocab.Boost}
	if vocab.Empty() {
		return greedy
	}

	if modelType == ModelTypeQwen3ASR {
		return greedy
	}

	if modelType != ModelTypeTransducer {
		logger.Info("speech: vocabulary is configured but this model cannot be biased; sherpa-onnx boosts phrases only inside transducer beam search",
			"model", cfg.Model, "model_type", string(modelType), "phrases", len(vocab.Phrases))
		return greedy
	}

	path, err := WriteHotwordsFile(cfg, vocab)
	if err != nil {
		// Beam search with no hotwords file is pure cost: it buys the extra
		// decoder work and none of the biasing that was the reason for it.
		logger.Warn("speech: could not write the hotwords file; decoding greedily without vocabulary biasing",
			"err", err)
		return greedy
	}

	logger.Info("speech: vocabulary biasing is on; decoding with modified beam search",
		"phrases", len(vocab.Phrases), "hotwords_file", path, "boost", vocab.Boost)
	return decoding{
		Method:         "modified_beam_search",
		HotwordsFile:   path,
		HotwordsScore:  vocab.Boost,
		MaxActivePaths: beamMaxActivePaths,
	}
}

// BuildSherpaOfflineConfig constructs a SherpaOfflineConfig from Config and model directory.
func BuildSherpaOfflineConfig(cfg config.Config) (SherpaOfflineConfig, error) {
	modelDir, err := ResolveSherpaModelDir(cfg)
	if err != nil {
		return SherpaOfflineConfig{}, err
	}

	modelName := cfg.Model

	// The architecture is detected from the directory's contents rather than
	// configured. Describing a model mavor cannot identify is a manual topic
	// that needs a walkthrough, not five keys sharing top billing with
	// `model` — see docs/design/configuration-surface.md §5.
	modelType, err := DetectSherpaModelType(modelDir, modelName)
	if err != nil {
		return SherpaOfflineConfig{}, err
	}

	var tokens string
	if modelType != ModelTypeQwen3ASR {
		tokens = findFile(modelDir, "tokens.txt", "bpe.model", "vocab.txt", "tokens.json")
		if tokens == "" {
			return SherpaOfflineConfig{}, fmt.Errorf("speech: sherpa tokens file (tokens.txt/bpe.model) not found in %s", modelDir)
		}
	}

	threads := cfg.Advanced.Threads
	if threads <= 0 {
		threads = 4
	}

	// The ONNX Runtime vendored by the sherpa-onnx Go binding is a CPU-only
	// build shipping no execution-provider libraries, and sherpa-onnx answers
	// a provider it cannot honour by logging "Fallback to cpu!" and carrying
	// on. A provider key on this build could only mislead, so there is none.
	provider := "cpu"

	dec := resolveDecoding(cfg, modelType, nil)

	sc := SherpaOfflineConfig{
		ModelType:      modelType,
		Tokens:         tokens,
		NumThreads:     threads,
		Provider:       provider,
		DecodingMethod: dec.Method,
		MaxActivePaths: dec.MaxActivePaths,
		HotwordsFile:   dec.HotwordsFile,
		HotwordsScore:  dec.HotwordsScore,
		SampleRate:     16000,
		FeatureDim:     80,
	}

	switch modelType {
	case ModelTypeTransducer:
		encoder := findFile(modelDir, "encoder.onnx", "encoder.int8.onnx", "encoder-*.onnx", "encode.onnx")
		decoder := findFile(modelDir, "decoder.onnx", "decoder.int8.onnx", "decoder-*.onnx", "decode.onnx")
		joiner := findFile(modelDir, "joiner.onnx", "joiner.int8.onnx", "joiner-*.onnx", "join.onnx")

		if encoder == "" || decoder == "" || joiner == "" {
			return SherpaOfflineConfig{}, fmt.Errorf("speech: transducer model in %s requires encoder, decoder, and joiner onnx files (found: encoder=%q, decoder=%q, joiner=%q)", modelDir, encoder, decoder, joiner)
		}
		sc.Transducer = TransducerModelConfig{
			Encoder: encoder,
			Decoder: decoder,
			Joiner:  joiner,
		}

	case ModelTypeMoonshine:
		pre := findFile(modelDir, "preprocess.onnx", "preprocessor.onnx", "preprocess.int8.onnx")
		enc := findFile(modelDir, "encode.onnx", "encoder.onnx", "encode.int8.onnx", "encoder.int8.onnx",
			"encoder_model.ort", "encoder_model.onnx", "encoder_model.int8.onnx")
		uncached := findFile(modelDir, "uncached_decode.onnx", "uncached_decoder.onnx", "uncached_decode.int8.onnx")
		cached := findFile(modelDir, "cached_decode.onnx", "cached_decoder.onnx", "cached_decode.int8.onnx")
		merged := findFile(modelDir, "merged_decoder.onnx", "merged_decode.onnx", "merged_decoder.int8.onnx",
			"merged_decoder.ort", "decoder_model_merged.ort", "decoder_model_merged.onnx", "decoder_model_merged.int8.onnx")

		if enc == "" {
			return SherpaOfflineConfig{}, fmt.Errorf("speech: moonshine model in %s missing encoder onnx file", modelDir)
		}
		if merged == "" && (uncached == "" || cached == "") {
			return SherpaOfflineConfig{}, fmt.Errorf("speech: moonshine model in %s requires either merged_decoder or (uncached_decoder + cached_decoder)", modelDir)
		}

		sc.Moonshine = MoonshineModelConfig{
			Preprocessor:    pre,
			Encoder:         enc,
			UncachedDecoder: uncached,
			CachedDecoder:   cached,
			MergedDecoder:   merged,
		}

	case ModelTypeZipformerCTC, ModelTypeNemoCTC:
		modelFile := findFile(modelDir, "model.onnx", "model.int8.onnx")
		if modelFile == "" {
			return SherpaOfflineConfig{}, fmt.Errorf("speech: CTC model in %s missing model.onnx", modelDir)
		}
		// Exactly one of these, never both. Setting the pair left sherpa-onnx
		// to choose a reader for itself, and for a zipformer model it chose
		// the NeMo one — which is where "'vocab_size' does not exist in the
		// metadata" came from.
		if modelType == ModelTypeZipformerCTC {
			sc.ZipformerCTC = ZipformerCTCModelConfig{Model: modelFile}
		} else {
			sc.NemoCTC = NemoCTCModelConfig{Model: modelFile}
		}

	case ModelTypeSenseVoice:
		modelFile := findFile(modelDir, "model.onnx", "model.int8.onnx", "sensevoice.onnx")
		if modelFile == "" {
			return SherpaOfflineConfig{}, fmt.Errorf("speech: sensevoice model in %s missing model.onnx", modelDir)
		}
		sc.SenseVoice = SenseVoiceModelConfig{
			Model:                       modelFile,
			Language:                    "auto",
			UseInverseTextNormalization: 1,
		}

	case ModelTypeParaformer:
		// An offline paraformer is a single model file. The encoder/decoder
		// fields belong to the streaming variant and stay empty here; filling
		// them from an offline directory is what made every encoder-decoder
		// layout look like a paraformer.
		modelFile := findFile(modelDir, "model.onnx", "model.int8.onnx")
		if modelFile == "" {
			return SherpaOfflineConfig{}, fmt.Errorf("speech: paraformer model in %s missing model.onnx", modelDir)
		}
		sc.Paraformer = ParaformerModelConfig{Model: modelFile}

	case ModelTypeCanary:
		enc := findFile(modelDir, "encoder.onnx", "encoder.int8.onnx", "encoder-*.onnx")
		dec := findFile(modelDir, "decoder.onnx", "decoder.int8.onnx", "decoder-*.onnx")
		if enc == "" || dec == "" {
			return SherpaOfflineConfig{}, fmt.Errorf("speech: canary model in %s requires encoder and decoder onnx files (found: encoder=%q, decoder=%q)", modelDir, enc, dec)
		}
		// UsePnc asks Canary for punctuation and capitalisation. It is the
		// whole reason to prefer it over a bare CTC model for dictation, so
		// it is on.
		sc.Canary = CanaryModelConfig{
			Encoder: enc, Decoder: dec,
			SrcLang: "en", TgtLang: "en", UsePnc: true,
		}

	case ModelTypeCohere:
		enc := findFile(modelDir, "encoder.onnx", "encoder.int8.onnx", "encoder-*.onnx")
		dec := findFile(modelDir, "decoder.onnx", "decoder.int8.onnx", "decoder-*.onnx")
		if enc == "" || dec == "" {
			return SherpaOfflineConfig{}, fmt.Errorf("speech: cohere transcribe model in %s requires encoder and decoder onnx files (found: encoder=%q, decoder=%q)", modelDir, enc, dec)
		}
		// The encoder's weights live beside it in encoder.int8.onnx.data and
		// are never named here: ONNX Runtime resolves an external-data sidecar
		// relative to the graph file it loaded, so pointing at the .onnx is
		// what loads both. Naming the .data file instead loads nothing.
		//
		// UsePunct is the same trade as Canary's UsePnc — punctuation and
		// capitalisation are the whole reason to dictate with a model this
		// size rather than a bare CTC one — and inverse text normalisation
		// gets spoken numbers typed as digits, which is what SenseVoice is
		// already configured for. Language is required rather than optional;
		// see CohereModelConfig.
		sc.Cohere = CohereModelConfig{
			Encoder:                     enc,
			Decoder:                     dec,
			Language:                    "en",
			UsePunct:                    true,
			UseInverseTextNormalization: true,
		}

	case ModelTypeWhisper:
		enc := findFile(modelDir, "encoder.onnx", "encoder.int8.onnx", "*-encoder.onnx", "*-encoder.int8.onnx")
		dec := findFile(modelDir, "decoder.onnx", "decoder.int8.onnx", "*-decoder.onnx", "*-decoder.int8.onnx")
		sc.Whisper = WhisperModelConfig{
			Encoder:  enc,
			Decoder:  dec,
			Language: "en",
			Task:     "transcribe",
		}

	case ModelTypeQwen3ASR:
		convFrontend := findFile(modelDir, "conv_frontend.onnx", "conv_frontend.int8.onnx")
		enc := findFile(modelDir, "encoder.onnx", "encoder.int8.onnx", "encoder-*.onnx")
		dec := findFile(modelDir, "decoder.onnx", "decoder.int8.onnx", "decoder-*.onnx")
		tokDir := findQwen3TokenizerDir(modelDir)
		if convFrontend == "" || enc == "" || dec == "" || tokDir == "" {
			return SherpaOfflineConfig{}, fmt.Errorf("speech: qwen3-asr model in %s requires conv_frontend, encoder, decoder, and tokenizer files (found: conv_frontend=%q, encoder=%q, decoder=%q, tokenizer=%q)",
				modelDir, convFrontend, enc, dec, tokDir)
		}
		vocab := LoadVocabulary(cfg, nil)
		hotwords := ""
		if !vocab.Empty() {
			hotwords = strings.Join(vocab.Phrases, ",")
		}
		sc.Qwen3ASR = Qwen3ASRModelConfig{
			ConvFrontend: convFrontend,
			Encoder:      enc,
			Decoder:      dec,
			Tokenizer:    tokDir,
			Hotwords:     hotwords,
			MaxTotalLen:  512,
			MaxNewTokens: 256,
			Temperature:  1e-6,
			TopP:         0.8,
			Seed:         42,
		}
	}

	return sc, nil
}

// BuildSherpaOnlineConfig constructs a SherpaOnlineConfig from Config and model directory.
func BuildSherpaOnlineConfig(cfg config.Config) (SherpaOnlineConfig, error) {
	modelDir, err := ResolveSherpaModelDir(cfg)
	if err != nil {
		return SherpaOnlineConfig{}, err
	}

	tokens := findFile(modelDir, "tokens.txt", "bpe.model", "vocab.txt")
	if tokens == "" {
		return SherpaOnlineConfig{}, fmt.Errorf("speech: online tokens file not found in %s", modelDir)
	}

	threads := cfg.Advanced.Threads
	if threads <= 0 {
		threads = 4
	}

	// The ONNX Runtime vendored by the sherpa-onnx Go binding is a CPU-only
	// build shipping no execution-provider libraries, and sherpa-onnx answers
	// a provider it cannot honour by logging "Fallback to cpu!" and carrying
	// on. A provider key on this build could only mislead, so there is none.
	provider := "cpu"

	// Every model that reaches the online recognizer is a streaming
	// transducer — BuildSherpaOnlineConfig requires the encoder/decoder/joiner
	// triple below — so the architecture that can take hotwords is the only
	// one here.
	dec := resolveDecoding(cfg, ModelTypeTransducer, nil)

	encoder := findFile(modelDir, "encoder.onnx", "encoder.int8.onnx", "encoder-*.onnx")
	decoder := findFile(modelDir, "decoder.onnx", "decoder.int8.onnx", "decoder-*.onnx")
	joiner := findFile(modelDir, "joiner.onnx", "joiner.int8.onnx", "joiner-*.onnx")
	if encoder == "" || decoder == "" || joiner == "" {
		return SherpaOnlineConfig{}, fmt.Errorf("speech: streaming transducer in %s requires encoder, decoder and joiner onnx files (found: encoder=%q, decoder=%q, joiner=%q)", modelDir, encoder, decoder, joiner)
	}

	return SherpaOnlineConfig{
		ModelType: ModelTypeTransducer,
		Transducer: OnlineTransducerConfig{
			Encoder: encoder,
			Decoder: decoder,
			Joiner:  joiner,
		},
		Tokens:         tokens,
		NumThreads:     threads,
		Provider:       provider,
		DecodingMethod: dec.Method,
		MaxActivePaths: dec.MaxActivePaths,
		HotwordsFile:   dec.HotwordsFile,
		HotwordsScore:  dec.HotwordsScore,
		SampleRate:     16000,
		FeatureDim:     80,
	}, nil
}

// findFile returns the first candidate that exists in dir. A candidate may be
// an exact filename or a glob.
//
// The glob support is not a convenience. sherpa-onnx ships its zipformer
// models with the training run baked into the filename —
// encoder-epoch-99-avg-1.onnx, and for the streaming variant
// encoder-epoch-99-avg-1-chunk-16-left-128.onnx — so an exact-match lookup for
// "encoder.onnx" finds nothing, the model reads as having no encoder, and a
// transducer gets misclassified as a CTC model with a missing model.onnx.
//
// Candidates are tried in order, so callers put exact names first and keep the
// precedence they had. Within one glob the matches are sorted and the first is
// taken: several files can match, and picking a different one between runs
// would mean two benchmarks silently compared two different models.
func findFile(dir string, candidates ...string) string {
	for _, c := range candidates {
		if !strings.ContainsAny(c, "*?[") {
			p := filepath.Join(dir, c)
			if fi, err := os.Stat(p); err == nil && !fi.IsDir() {
				return p
			}
			continue
		}
		matches, err := filepath.Glob(filepath.Join(dir, c))
		if err != nil {
			continue
		}
		sort.Strings(matches)
		for _, m := range matches {
			if fi, err := os.Stat(m); err == nil && !fi.IsDir() {
				return m
			}
		}
	}
	return ""
}

// ReadWAVAudio reads a standard PCM or IEEE float WAV file and returns sampleRate and mono []float32 samples in [-1.0, 1.0].
func ReadWAVAudio(wavPath string) (int, []float32, error) {
	data, err := os.ReadFile(wavPath)
	if err != nil {
		return 0, nil, fmt.Errorf("open %s: %w", wavPath, err)
	}

	if len(data) < 12 {
		return 0, nil, fmt.Errorf("wav file %s too short (%d bytes)", wavPath, len(data))
	}

	if string(data[0:4]) != "RIFF" || string(data[8:12]) != "WAVE" {
		return 0, nil, fmt.Errorf("%s is not a valid RIFF/WAVE file", wavPath)
	}

	r := bytes.NewReader(data[12:])
	var audioFormat uint16
	var numChannels uint16
	var sampleRate uint32
	var bitsPerSample uint16
	var rawData []byte
	foundFmt := false
	foundData := false

	for {
		var chunkHeader struct {
			ID   [4]byte
			Size uint32
		}
		if err := binary.Read(r, binary.LittleEndian, &chunkHeader); err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return 0, nil, fmt.Errorf("read chunk header: %w", err)
		}

		chunkID := string(chunkHeader.ID[:])
		chunkSize := int(chunkHeader.Size)

		if chunkID == "fmt " {
			var fmtChunk struct {
				AudioFormat   uint16
				NumChannels   uint16
				SampleRate    uint32
				ByteRate      uint32
				BlockAlign    uint16
				BitsPerSample uint16
			}
			if err := binary.Read(r, binary.LittleEndian, &fmtChunk); err != nil {
				return 0, nil, fmt.Errorf("read fmt chunk: %w", err)
			}
			audioFormat = fmtChunk.AudioFormat
			numChannels = fmtChunk.NumChannels
			sampleRate = fmtChunk.SampleRate
			bitsPerSample = fmtChunk.BitsPerSample
			foundFmt = true

			// Skip any remaining bytes in fmt chunk (e.g. cbSize)
			remaining := chunkSize - 16
			if remaining > 0 {
				if _, err := r.Seek(int64(remaining), io.SeekCurrent); err != nil {
					return 0, nil, err
				}
			}
		} else if chunkID == "data" {
			rawData = make([]byte, chunkSize)
			if _, err := io.ReadFull(r, rawData); err != nil {
				if !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
					return 0, nil, fmt.Errorf("read data chunk: %w", err)
				}
			}
			foundData = true
			break
		} else {
			// Skip other chunks (e.g. LIST, JUNK)
			if _, err := r.Seek(int64(chunkSize), io.SeekCurrent); err != nil {
				return 0, nil, err
			}
		}

		// WAV chunk padding to 2 bytes
		if chunkSize%2 != 0 {
			if _, err := r.Seek(1, io.SeekCurrent); err != nil {
				return 0, nil, err
			}
		}
	}

	if !foundFmt {
		return 0, nil, fmt.Errorf("%s missing fmt chunk", wavPath)
	}
	if !foundData || len(rawData) == 0 {
		return int(sampleRate), nil, nil
	}
	if numChannels == 0 {
		return 0, nil, fmt.Errorf("invalid channel count 0")
	}

	bytesPerSample := int(bitsPerSample / 8)
	if bytesPerSample == 0 {
		bytesPerSample = 2 // fallback 16-bit
	}
	totalSamples := len(rawData) / bytesPerSample
	frames := totalSamples / int(numChannels)
	samples := make([]float32, frames)

	switch {
	case audioFormat == 1 && bitsPerSample == 16: // 16-bit signed PCM
		for f := 0; f < frames; f++ {
			var sum float32
			for ch := 0; ch < int(numChannels); ch++ {
				idx := (f*int(numChannels) + ch) * 2
				if idx+2 <= len(rawData) {
					val := int16(binary.LittleEndian.Uint16(rawData[idx : idx+2]))
					sum += float32(val) / 32768.0
				}
			}
			samples[f] = sum / float32(numChannels)
		}

	case audioFormat == 1 && bitsPerSample == 24: // 24-bit signed PCM
		for f := 0; f < frames; f++ {
			var sum float32
			for ch := 0; ch < int(numChannels); ch++ {
				idx := (f*int(numChannels) + ch) * 3
				if idx+3 <= len(rawData) {
					b0 := rawData[idx]
					b1 := rawData[idx+1]
					b2 := rawData[idx+2]
					val := int32(b0) | (int32(b1) << 8) | (int32(int8(b2)) << 16)
					sum += float32(val) / 8388608.0
				}
			}
			samples[f] = sum / float32(numChannels)
		}

	case audioFormat == 1 && bitsPerSample == 32: // 32-bit signed PCM
		for f := 0; f < frames; f++ {
			var sum float32
			for ch := 0; ch < int(numChannels); ch++ {
				idx := (f*int(numChannels) + ch) * 4
				if idx+4 <= len(rawData) {
					val := int32(binary.LittleEndian.Uint32(rawData[idx : idx+4]))
					sum += float32(val) / 2147483648.0
				}
			}
			samples[f] = sum / float32(numChannels)
		}

	case audioFormat == 3 && bitsPerSample == 32: // 32-bit IEEE float
		for f := 0; f < frames; f++ {
			var sum float32
			for ch := 0; ch < int(numChannels); ch++ {
				idx := (f*int(numChannels) + ch) * 4
				if idx+4 <= len(rawData) {
					bits := binary.LittleEndian.Uint32(rawData[idx : idx+4])
					sum += math.Float32frombits(bits)
				}
			}
			samples[f] = sum / float32(numChannels)
		}

	default:
		return 0, nil, fmt.Errorf("unsupported wav format: audioFormat=%d, bitsPerSample=%d", audioFormat, bitsPerSample)
	}

	return int(sampleRate), samples, nil
}

// MockSherpaRecognizer is a mock implementation of SherpaRecognizer for unit tests.
type MockSherpaRecognizer struct {
	Text            string
	Err             error
	CloseErr        error
	LastSampleRate  int
	LastSamples     []float32
	Closed          bool
	DecodeFunc      func(ctx context.Context, sampleRate int, samples []float32) (string, error)
	TokenResult     SherpaTokenResult
	DecodeWordsFunc func(ctx context.Context, sampleRate int, samples []float32) (SherpaTokenResult, error)
	StreamPartials  []string
	StreamFinal     string
	streamIdx       int
	FeedFn          func(ctx context.Context, chunk []byte) (string, error)
}

func (m *MockSherpaRecognizer) DecodeAudio(ctx context.Context, sampleRate int, samples []float32) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	m.LastSampleRate = sampleRate
	m.LastSamples = samples
	if m.DecodeFunc != nil {
		return m.DecodeFunc(ctx, sampleRate, samples)
	}
	return m.Text, m.Err
}

func (m *MockSherpaRecognizer) DecodeAudioWords(ctx context.Context, sampleRate int, samples []float32) (SherpaTokenResult, error) {
	if err := ctx.Err(); err != nil {
		return SherpaTokenResult{}, err
	}
	m.LastSampleRate = sampleRate
	m.LastSamples = samples
	if m.DecodeWordsFunc != nil {
		return m.DecodeWordsFunc(ctx, sampleRate, samples)
	}
	if m.Err != nil {
		return SherpaTokenResult{}, m.Err
	}
	return m.TokenResult, nil
}

func (m *MockSherpaRecognizer) StartStream(ctx context.Context) error {
	m.streamIdx = 0
	return nil
}

func (m *MockSherpaRecognizer) FeedChunk(ctx context.Context, chunk []byte) (string, error) {
	if m.FeedFn != nil {
		return m.FeedFn(ctx, chunk)
	}
	if len(m.StreamPartials) > 0 {
		if m.streamIdx < len(m.StreamPartials) {
			txt := m.StreamPartials[m.streamIdx]
			m.streamIdx++
			return txt, nil
		}
		return m.StreamPartials[len(m.StreamPartials)-1], nil
	}
	return m.Text, m.Err
}

func (m *MockSherpaRecognizer) StopStream(ctx context.Context) (string, error) {
	if m.StreamFinal != "" {
		return m.StreamFinal, m.Err
	}
	return m.Text, m.Err
}

func (m *MockSherpaRecognizer) Close() error {
	m.Closed = true
	return m.CloseErr
}

func (s *SherpaTranscriber) AbortStream(ctx context.Context) error {
	s.mu.Lock()
	rec := s.Recognizer
	s.mu.Unlock()
	if a, ok := rec.(StreamAborter); ok {
		return a.AbortStream(ctx)
	}
	return fmt.Errorf("speech: recognizer does not support stream abort")
}
func (m *MockSherpaRecognizer) AbortStream(context.Context) error { return nil }
