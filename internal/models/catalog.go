// Package models is mavor's model catalog: the set of speech models mavor can
// download, what each one is, and which inference runtime executes it.
//
// It lives under internal/ rather than in cmd/mavor because the runtime a
// model belongs to is a fact the daemon needs. `internal/speech` derives the
// runtime and its placement from the model name, and a catalog that only
// package main could see would have forced that fact to be duplicated
// somewhere it could drift.
package models

import (
	"fmt"
	"sort"
	"strings"
)

// KnownModel describes one downloadable speech model: where it comes from,
// how to unpack it, and the properties a user picks between when choosing one.
type KnownModel struct {
	Name        string // canonical name, as typed to `mavor models pull`
	Engine      string // "whisper", "sherpa", "llama", or "crisp"
	Family      string // "Whisper", "Granite", "Voxtral", "Qwen3", "Gemma", "NeMo", "Nemotron", "Cohere", "Moonshine", "SenseVoice", "Paraformer", "Zipformer"
	Description string
	URL         string
	Format      string // "raw", "tar.bz2", "tar.gz", "tgz", "tar"
	TargetDir   string // subfolder under model_dir/sherpa/, model_dir/llama/, or model_dir/crisp/

	// Filename is the name a whisper model has in the model cache (or the
	// primary GGUF weights file inside TargetDir for a llama model): the
	// basename the URL serves, which is upstream's and not mavor's. Empty for
	// sherpa models, which unpack into a directory rather than landing as
	// named files.
	Filename string

	// MMProjURL and MMProjFilename locate the companion multimodal audio
	// projector GGUF required alongside Filename for Engine == "llama".
	MMProjURL      string
	MMProjFilename string

	// LlamaProtocol selects which llama-server API endpoint an Engine == "llama"
	// model speaks: "" or "chat" uses POST /v1/chat/completions with input_audio;
	// "realtime" uses WebSocket /v1/realtime?intent=transcription.
	LlamaProtocol string

	// DownloadSize is the artifact size in bytes as served by the URL above,
	// measured rather than estimated. It is the download cost, not the size
	// in memory: the sherpa archives expand to roughly twice this.
	DownloadSize int64

	// Languages is what the model transcribes: "en", "multi (99)", or an
	// explicit list for the small multilingual models.
	Languages string

	// Streaming reports whether the model decodes incrementally as audio
	// arrives, not whether mavor currently uses live final recognition. Offline
	// models may support mavor segment processing; see FinalCapabilities.
	Streaming bool

	// Transducer reports an RNN-T / TDT architecture. It decides whether the
	// model can take a hotwords file: sherpa-onnx implements contextual
	// biasing by boosting paths during transducer beam search, so the CTC and
	// encoder-decoder models cannot use one however they are configured.
	Transducer bool

	// PromptHotwords reports a Qwen3-ASR family model that accepts a
	// comma-separated hotwords list via OfflineQwen3ASRModelConfig.Hotwords
	// during greedy decoding, without transducer beam search or boost.
	PromptHotwords bool

	// Speed is a relative tier — "very fast" through "very slow" — ordering
	// the catalog by how long a transcription takes. It is a rough ordering
	// from architecture and parameter count, NOT a measurement. Where a real
	// benchmark exists, MeasuredRTF carries it.
	Speed string

	// MeasuredRTF is the real-time factor from docs/reports/model-benchmarks.md,
	// or 0 when the model has not been benchmarked. Below 1.0 is faster than
	// real time. Measured on CPU (`whisper-cli / cpu (stock)` and
	// `sherpa / cpu`) at 6 threads on a 12-core x86_64 CPU against 20 s of
	// speech, so treat it as one machine's number, not a spec.
	MeasuredRTF float64

	// Vocabulary describes what vocabulary biasing this model supports
	// through mavor, phrased for the listing.
	Vocabulary string
}

// Catalog is the set of distinct models mavor can download — one entry
// per artifact, and exactly one name per entry. Every name begins with its
// model family, so a listing sorts into families and a config value says which
// family of model the daemon will load without anyone having to look it up.
//
// The prefix names the model family, not the runtime: sherpa-onnx can also run
// Whisper in ONNX form, and such an entry would need a name of its own because
// whisper-base.en is taken by the GGML file that runs on whisper.cpp.
//
// Sizes were measured against the live URLs. Whisper artifacts come from the
// whisper.cpp GGML repository; sherpa artifacts from the sherpa-onnx release
// assets, which are pre-converted to ONNX and mostly INT8-quantized.
var Catalog = []KnownModel{
	// ---- OpenAI Whisper (GGML / whisper.cpp) -------------------------------
	// Whisper is encoder-decoder and transcribes in 30-second windows, so
	// none of these decode incrementally.
	{
		Name:   "whisper-tiny",
		Engine: "whisper", Family: "Whisper",
		Description:  "Whisper Tiny, 39M parameters — fastest, least accurate",
		URL:          "https://huggingface.co/ggerganov/whisper.cpp/resolve/main/ggml-tiny.bin",
		Filename:     "ggml-tiny.bin",
		Format:       "raw",
		DownloadSize: 77691713,
		Languages:    "multi (99)",
		Speed:        "very fast",
		MeasuredRTF:  0.047,
		Vocabulary:   "initial prompt — the [vocabulary] table becomes whisper's --prompt, capped at 224 tokens",
	},
	{
		Name:   "whisper-tiny.en",
		Engine: "whisper", Family: "Whisper",
		Description:  "Whisper Tiny, 39M parameters, English-only — what the test suite uses",
		URL:          "https://huggingface.co/ggerganov/whisper.cpp/resolve/main/ggml-tiny.en.bin",
		Filename:     "ggml-tiny.en.bin",
		Format:       "raw",
		DownloadSize: 77704715,
		Languages:    "en",
		Speed:        "very fast",
		MeasuredRTF:  0.051,
		Vocabulary:   "initial prompt — the [vocabulary] table becomes whisper's --prompt, capped at 224 tokens",
	},
	{
		Name:   "whisper-base",
		Engine: "whisper", Family: "Whisper",
		Description:  "Whisper Base, 74M parameters",
		URL:          "https://huggingface.co/ggerganov/whisper.cpp/resolve/main/ggml-base.bin",
		Filename:     "ggml-base.bin",
		Format:       "raw",
		DownloadSize: 147951465,
		Languages:    "multi (99)",
		Speed:        "fast",
		MeasuredRTF:  0.099,
		Vocabulary:   "initial prompt — the [vocabulary] table becomes whisper's --prompt, capped at 224 tokens",
	},
	{
		Name:   "whisper-base.en",
		Engine: "whisper", Family: "Whisper",
		Description:  "Whisper Base, 74M parameters, English-only — the default",
		URL:          "https://huggingface.co/ggerganov/whisper.cpp/resolve/main/ggml-base.en.bin",
		Filename:     "ggml-base.en.bin",
		Format:       "raw",
		DownloadSize: 147964211,
		Languages:    "en",
		Speed:        "fast",
		MeasuredRTF:  0.093,
		Vocabulary:   "initial prompt — the [vocabulary] table becomes whisper's --prompt, capped at 224 tokens",
	},
	{
		Name:   "whisper-small",
		Engine: "whisper", Family: "Whisper",
		Description:  "Whisper Small, 244M parameters",
		URL:          "https://huggingface.co/ggerganov/whisper.cpp/resolve/main/ggml-small.bin",
		Filename:     "ggml-small.bin",
		Format:       "raw",
		DownloadSize: 487601967,
		Languages:    "multi (99)",
		Speed:        "moderate",
		MeasuredRTF:  0.243,
		Vocabulary:   "initial prompt — the [vocabulary] table becomes whisper's --prompt, capped at 224 tokens",
	},
	{
		Name:   "whisper-small.en",
		Engine: "whisper", Family: "Whisper",
		Description:  "Whisper Small, 244M parameters, English-only",
		URL:          "https://huggingface.co/ggerganov/whisper.cpp/resolve/main/ggml-small.en.bin",
		Filename:     "ggml-small.en.bin",
		Format:       "raw",
		DownloadSize: 487614201,
		Languages:    "en",
		Speed:        "moderate",
		MeasuredRTF:  0.312,
		Vocabulary:   "initial prompt — the [vocabulary] table becomes whisper's --prompt, capped at 224 tokens",
	},
	{
		Name:   "whisper-medium",
		Engine: "whisper", Family: "Whisper",
		Description:  "Whisper Medium, 769M parameters",
		URL:          "https://huggingface.co/ggerganov/whisper.cpp/resolve/main/ggml-medium.bin",
		Filename:     "ggml-medium.bin",
		Format:       "raw",
		DownloadSize: 1533763059,
		Languages:    "multi (99)",
		Speed:        "slow",
		MeasuredRTF:  0.948,
		Vocabulary:   "initial prompt — the [vocabulary] table becomes whisper's --prompt, capped at 224 tokens",
	},
	{
		Name:   "whisper-medium.en",
		Engine: "whisper", Family: "Whisper",
		Description:  "Whisper Medium, 769M parameters, English-only",
		URL:          "https://huggingface.co/ggerganov/whisper.cpp/resolve/main/ggml-medium.en.bin",
		Filename:     "ggml-medium.en.bin",
		Format:       "raw",
		DownloadSize: 1533774781,
		Languages:    "en",
		Speed:        "slow",
		MeasuredRTF:  0.679,
		Vocabulary:   "initial prompt — the [vocabulary] table becomes whisper's --prompt, capped at 224 tokens",
	},
	{
		Name:   "whisper-large-v3",
		Engine: "whisper", Family: "Whisper",
		Description:  "Whisper Large v3, 1.55B parameters — most accurate, slowest",
		URL:          "https://huggingface.co/ggerganov/whisper.cpp/resolve/main/ggml-large-v3.bin",
		Filename:     "ggml-large-v3.bin",
		Format:       "raw",
		DownloadSize: 3095033483,
		Languages:    "multi (99)",
		Speed:        "very slow",
		MeasuredRTF:  1.199,
		Vocabulary:   "initial prompt — the [vocabulary] table becomes whisper's --prompt, capped at 224 tokens",
	},
	{
		Name:   "whisper-large-v3-turbo",
		Engine: "whisper", Family: "Whisper",
		Description:  "Whisper Large v3 Turbo, 809M parameters — large-v3 accuracy at a fraction of the decode cost",
		URL:          "https://huggingface.co/ggerganov/whisper.cpp/resolve/main/ggml-large-v3-turbo.bin",
		Filename:     "ggml-large-v3-turbo.bin",
		Format:       "raw",
		DownloadSize: 1624555275,
		Languages:    "multi (99)",
		Speed:        "slow",
		MeasuredRTF:  0.785,
		Vocabulary:   "initial prompt — the [vocabulary] table becomes whisper's --prompt, capped at 224 tokens",
	},
	{
		Name:   "whisper-distil-large-v3",
		Engine: "whisper", Family: "Whisper",
		Description:  "Distil-Whisper Large v3, 756M parameters, English-only",
		URL:          "https://huggingface.co/distil-whisper/distil-large-v3-ggml/resolve/main/ggml-distil-large-v3.bin",
		Filename:     "ggml-distil-large-v3.bin",
		Format:       "raw",
		DownloadSize: 1519521155,
		Languages:    "en",
		Speed:        "slow",
		MeasuredRTF:  0.783,
		Vocabulary:   "initial prompt — the [vocabulary] table becomes whisper's --prompt, capped at 224 tokens",
	},

	// ---- NVIDIA NeMo (sherpa-onnx) -----------------------------------------
	{
		// Named for the architecture it is, after sitting in the catalog as
		// "parakeet" beside the unrelated parakeet-tdt-0.6b. TargetDir is
		// pinned to the old name because it defaults to the catalog name:
		// without the pin the rename would move the directory this model is
		// expected at and orphan a 450 MB download that is already on disk.
		Name:   "fastconformer-streaming",
		Engine: "sherpa", Family: "NeMo",
		TargetDir:    "parakeet",
		Description:  "NeMo FastConformer transducer, 80ms chunk — decodes while you speak",
		URL:          "https://github.com/k2-fsa/sherpa-onnx/releases/download/asr-models/sherpa-onnx-nemo-streaming-fast-conformer-transducer-en-80ms.tar.bz2",
		Format:       "tar.bz2",
		DownloadSize: 450212918,
		Languages:    "en",
		Transducer:   true,
		Speed:        "fast",
		MeasuredRTF:  0.415,
		Vocabulary:   "hotwords supported (transducer)",
		Streaming:    true,
	},
	{
		Name:   "parakeet-tdt-0.6b",
		Engine: "sherpa", Family: "NeMo",
		Description:  "NeMo Parakeet TDT 0.6B v3, INT8 — 25 European languages",
		URL:          "https://github.com/k2-fsa/sherpa-onnx/releases/download/asr-models/sherpa-onnx-nemo-parakeet-tdt-0.6b-v3-int8.tar.bz2",
		Format:       "tar.bz2",
		DownloadSize: 487170055,
		Languages:    "multi (25)",
		Transducer:   true,
		Speed:        "moderate",
		MeasuredRTF:  0.275,
		Vocabulary:   "hotwords supported (transducer)",
	},
	{
		// v2 sits beside v3 rather than replacing it: v3 traded English
		// accuracy for 25 languages, and v2 is still the better transcriber
		// of the one language it knows. A user who dictates only in English
		// wants this row; the entry above is for everyone else.
		Name:   "parakeet-tdt-0.6b-v2",
		Engine: "sherpa", Family: "NeMo",
		Description:  "NeMo Parakeet TDT 0.6B v2, INT8 — English only, and ahead of v3 on English",
		URL:          "https://github.com/k2-fsa/sherpa-onnx/releases/download/asr-models/sherpa-onnx-nemo-parakeet-tdt-0.6b-v2-int8.tar.bz2",
		Format:       "tar.bz2",
		DownloadSize: 482468385,
		Languages:    "en",
		Transducer:   true,
		Speed:        "moderate",
		MeasuredRTF:  0.264,
		Vocabulary:   "hotwords supported (transducer)",
	},
	{
		Name:   "parakeet-tdt-0.6b-ultra",
		Engine: "sherpa", Family: "NeMo",
		Description:  "NeMo Parakeet TDT 0.6B Ultra (Moondream post-trained v3), INT8 — 25 European languages",
		URL:          "https://github.com/k2-fsa/sherpa-onnx/releases/download/asr-models/sherpa-onnx-nemo-parakeet-tdt-0.6b-ultra-int8.tar.bz2",
		Format:       "tar.bz2",
		DownloadSize: 487134290,
		Languages:    "multi (25)",
		Transducer:   true,
		Speed:        "moderate",
		Vocabulary:   "hotwords supported (transducer)",
	},
	{
		Name:   "parakeet-tdt-0.6b-redux",
		Engine: "sherpa", Family: "NeMo",
		Description:  "NeMo Parakeet TDT 0.6B Redux (Moondream compressed v3), INT8 — smaller footprint, 25 European languages",
		URL:          "https://github.com/k2-fsa/sherpa-onnx/releases/download/asr-models/sherpa-onnx-nemo-parakeet-tdt-0.6b-redux-int8.tar.bz2",
		Format:       "tar.bz2",
		DownloadSize: 327703955,
		Languages:    "multi (25)",
		Transducer:   true,
		Speed:        "moderate",
		Vocabulary:   "hotwords supported (transducer)",
	},
	{
		Name:   "parakeet-tdt-110m",
		Engine: "sherpa", Family: "NeMo",
		Description:  "NeMo Parakeet TDT 110M, INT8 — lightweight English transducer",
		URL:          "https://github.com/k2-fsa/sherpa-onnx/releases/download/asr-models/sherpa-onnx-nemo-parakeet_tdt_transducer_110m-en-36000-int8.tar.bz2",
		Format:       "tar.bz2",
		DownloadSize: 108035095,
		Languages:    "en",
		Transducer:   true,
		Speed:        "fast",
		Vocabulary:   "hotwords supported (transducer)",
	},
	{
		// Named for the artifact it actually downloads. The former name,
		// parakeet-tdt-1.1b, described a 1.1B model but fetched this 0.6B one.
		Name:   "parakeet-unified-en",
		Engine: "sherpa", Family: "NeMo",
		Description:  "NeMo Parakeet Unified 0.6B English, INT8, non-streaming",
		URL:          "https://github.com/k2-fsa/sherpa-onnx/releases/download/asr-models/sherpa-onnx-nemo-parakeet-unified-en-0.6b-int8-non-streaming.tar.bz2",
		Format:       "tar.bz2",
		DownloadSize: 501350460,
		Languages:    "en",
		Transducer:   true,
		Speed:        "moderate",
		MeasuredRTF:  0.316,
		Vocabulary:   "hotwords supported (transducer)",
	},
	{
		// The streaming export of the same unified model as the row above —
		// one training run, two ONNX exports. The name has to keep saying
		// "streaming" without ever reading as "non-streaming": that word is
		// the only thing speech.isStreamingLayout has to go on here, since
		// this export carries no chunk-* filename and leaves no upstream
		// sherpa-onnx-* directory behind. Reaching the offline reader with
		// these files aborts the daemon from C++, so the name is load-bearing
		// and TestCatalogNamesRouteToTheRecognizerTheRowClaims pins it.
		//
		// "very slow" is not a guess from the parameter count: this export
		// decodes several times slower than the audio it is fed, which is
		// worse than the non-streaming row above manages on the same clip.
		// It is in the catalog because it is the streaming counterpart users
		// will look for, not because it is usable for live dictation.
		Name:   "parakeet-unified-en-streaming-240ms",
		Engine: "sherpa", Family: "NeMo",
		Description:  "NeMo Parakeet Unified 0.6B English, INT8, 240ms chunk — decodes while you speak",
		URL:          "https://github.com/k2-fsa/sherpa-onnx/releases/download/asr-models/sherpa-onnx-nemo-parakeet-unified-en-0.6b-int8-streaming-240ms.tar.bz2",
		Format:       "tar.bz2",
		DownloadSize: 501358456,
		Languages:    "en",
		Transducer:   true,
		Speed:        "very slow",
		MeasuredRTF:  5.070,
		Vocabulary:   "hotwords supported (transducer)",
		Streaming:    true,
	},
	{
		Name:   "parakeet-ctc",
		Engine: "sherpa", Family: "NeMo",
		Description:  "NeMo Conformer CTC English Large",
		URL:          "https://github.com/k2-fsa/sherpa-onnx/releases/download/asr-models/sherpa-onnx-nemo-ctc-en-conformer-large.tar.bz2",
		Format:       "tar.bz2",
		DownloadSize: 610719312,
		Languages:    "en",
		Speed:        "moderate",
		MeasuredRTF:  0.111,
		Vocabulary:   "none — sherpa-onnx biasing needs a transducer",
	},
	{
		Name:   "canary-1b",
		Engine: "sherpa", Family: "NeMo",
		Description:  "NeMo Canary 1B v2, INT8 — transcribes and translates",
		URL:          "https://huggingface.co/Sarphix/canary-1b-v2-sherpa-onnx-int8/resolve/main/sherpa-onnx-nemo-canary-1b-v2-int8.tar.bz2",
		Format:       "tar.bz2",
		DownloadSize: 1144946025,
		Languages:    "multi (25)",
		Speed:        "slow",
		MeasuredRTF:  0.602,
		Vocabulary:   "none — sherpa-onnx biasing needs a transducer",
	},
	{
		Name:   "canary-180m",
		Engine: "sherpa", Family: "NeMo",
		Description:  "NeMo Canary 180M Flash, INT8",
		URL:          "https://github.com/k2-fsa/sherpa-onnx/releases/download/asr-models/sherpa-onnx-nemo-canary-180m-flash-en-es-de-fr-int8.tar.bz2",
		Format:       "tar.bz2",
		DownloadSize: 153692328,
		Languages:    "en, es, de, fr",
		Speed:        "moderate",
		MeasuredRTF:  0.165,
		Vocabulary:   "none — sherpa-onnx biasing needs a transducer",
	},

	// ---- NVIDIA Nemotron (sherpa-onnx) -------------------------------------
	// A separate family from NeMo above, not a sub-group of it: Nemotron is
	// its own NVIDIA model line, and every entry here is a streaming
	// transducer, which is the axis a user picking a dictation model cares
	// about. Keeping them apart is what makes `mavor models list` scan.
	//
	// The chunk size in each name is the export's decision, baked into the
	// ONNX graph — it is not a knob mavor turns. It buys the usual trade: the
	// 80 ms export updates the overlay six times as often, the 560 ms one
	// sees seven times as much audio before it commits to a word.
	{
		Name:   "nemotron-streaming-en-80ms",
		Engine: "sherpa", Family: "Nemotron",
		Description:  "Nemotron Speech Streaming 0.6B English, INT8, 80ms chunk — decodes while you speak",
		URL:          "https://github.com/k2-fsa/sherpa-onnx/releases/download/asr-models/sherpa-onnx-nemotron-speech-streaming-en-0.6b-80ms-int8-2026-04-25.tar.bz2",
		Format:       "tar.bz2",
		DownloadSize: 463945379,
		Languages:    "en",
		Transducer:   true,
		Speed:        "slow",
		MeasuredRTF:  1.409,
		Vocabulary:   "hotwords supported (transducer)",
		Streaming:    true,
	},
	{
		Name:   "nemotron-streaming-en-560ms",
		Engine: "sherpa", Family: "Nemotron",
		Description:  "Nemotron Speech Streaming 0.6B English, INT8, 560ms chunk — coarser updates, more context per step",
		URL:          "https://github.com/k2-fsa/sherpa-onnx/releases/download/asr-models/sherpa-onnx-nemotron-speech-streaming-en-0.6b-560ms-int8-2026-04-25.tar.bz2",
		Format:       "tar.bz2",
		DownloadSize: 463945051,
		Languages:    "en",
		Transducer:   true,
		Speed:        "moderate",
		MeasuredRTF:  0.395,
		Vocabulary:   "hotwords supported (transducer)",
		Streaming:    true,
	},
	{
		// The count is the distinct languages behind the 39 locale tags this
		// export's tokens.txt carries — NVIDIA's card advertises 40 locales,
		// and en-GB/en-US and the two Norwegians are one language each here.
		//
		// The encoder also takes a prompt_index input for choosing a language
		// per stream. mavor has no config key that reaches it, so the model
		// runs in its own auto-detect mode; nothing here should be read as
		// implying a language can be pinned.
		Name:   "nemotron-streaming-multi-560ms",
		Engine: "sherpa", Family: "Nemotron",
		Description:  "Nemotron 3.5 ASR Streaming 0.6B, INT8, 560ms chunk — multilingual, auto-detecting",
		URL:          "https://github.com/k2-fsa/sherpa-onnx/releases/download/asr-models/sherpa-onnx-nemotron-3.5-asr-streaming-0.6b-560ms-int8-2026-06-11.tar.bz2",
		Format:       "tar.bz2",
		DownloadSize: 475271763,
		Languages:    "multi (35)",
		Transducer:   true,
		Speed:        "moderate",
		MeasuredRTF:  0.313,
		Vocabulary:   "hotwords supported (transducer)",
		Streaming:    true,
	},

	// ---- Cohere (sherpa-onnx) ----------------------------------------------
	{
		// An attention encoder-decoder, so no hotwords however it is
		// configured — sherpa-onnx biases paths inside transducer beam search
		// and nowhere else.
		//
		// It is the largest download in the catalog, and the only entry whose
		// encoder ships its weights outside the ONNX graph: encoder.int8.onnx
		// is 3 MB of structure next to a 2.7 GB .onnx.data file. Both have to
		// survive extraction side by side or the model loads to nothing.
		Name:   "cohere-transcribe",
		Engine: "sherpa", Family: "Cohere",
		Description:  "Cohere Transcribe 03-2026, INT8 — 14 languages",
		URL:          "https://github.com/k2-fsa/sherpa-onnx/releases/download/asr-models/sherpa-onnx-cohere-transcribe-14-lang-int8-2026-04-01.tar.bz2",
		Format:       "tar.bz2",
		DownloadSize: 1699791751,
		Languages:    "multi (14)",
		Speed:        "slow",
		MeasuredRTF:  0.479,
		Vocabulary:   "none — sherpa-onnx biasing needs a transducer",
	},
	{
		Name:   "cohere-transcribe-2.0",
		Engine: "crisp", Family: "Cohere",
		Description:  "Cohere Transcribe 2.0 (Q4_K GGUF) — 14 languages via CrispASR",
		URL:          "https://huggingface.co/cstr/cohere-transcribe-2.0-GGUF/resolve/main/cohere-transcribe-2-q4_k.gguf",
		Filename:     "cohere-transcribe-2-q4_k.gguf",
		Format:       "raw",
		DownloadSize: 1251917792,
		Languages:    "multi (14)",
		Speed:        "fast",
		Vocabulary:   "none — Cohere Transcribe 2 does not take a vocabulary prompt",
	},
	{
		Name:   "cohere-transcribe-2.0-nano",
		Engine: "crisp", Family: "Cohere",
		Description:  "Cohere Transcribe 2.0 Nano (Q8_0 GGUF, 450M) — 14 languages via CrispASR",
		URL:          "https://huggingface.co/cstr/cohere-transcribe-2.0-nano-GGUF/resolve/main/cohere-transcribe-2-nano-q8_0.gguf",
		Filename:     "cohere-transcribe-2-nano-q8_0.gguf",
		Format:       "raw",
		DownloadSize: 504498240,
		Languages:    "multi (14)",
		Speed:        "very fast",
		Vocabulary:   "none — Cohere Transcribe 2 does not take a vocabulary prompt",
	},

	// ---- Streaming-family GGUF models (CrispASR) ---------------------------
	{
		Name:   "nemotron-3.5-asr-streaming",
		Engine: "crisp", Family: "Nemotron",
		Description:  "NVIDIA Nemotron 3.5 ASR Streaming 0.6B (Q4_K GGUF) — cache-aware FastConformer-RNNT via CrispASR",
		URL:          "https://huggingface.co/cstr/nemotron-3.5-asr-streaming-GGUF/resolve/main/nemotron-3.5-asr-streaming-0.6b-q4_k.gguf",
		Filename:     "nemotron-3.5-asr-streaming-0.6b-q4_k.gguf",
		Format:       "raw",
		DownloadSize: 440576928,
		Streaming:    true,
		Languages:    "multi (35)",
		Speed:        "fast",
		Vocabulary:   "none — CrispASR nemotron does not take a vocabulary prompt",
	},
	{
		Name:   "kyutai-stt-1b",
		Engine: "crisp", Family: "Kyutai",
		Description:  "Kyutai STT 1B (Q4_K GGUF) — Mimi-codec streaming Transformer via CrispASR",
		URL:          "https://huggingface.co/cstr/kyutai-stt-1b-GGUF/resolve/main/kyutai-stt-1b-q4_k.gguf",
		Filename:     "kyutai-stt-1b-q4_k.gguf",
		Format:       "raw",
		DownloadSize: 666565184,
		Streaming:    true,
		Languages:    "en, fr",
		Speed:        "fast",
		Vocabulary:   "none — Kyutai STT does not take a vocabulary prompt",
	},
	{
		Name:   "voxtral-mini-4b-realtime-crisp",
		Engine: "crisp", Family: "Voxtral",
		Description:  "Mistral Voxtral Mini 4B Realtime (Q4_K GGUF) — causal streaming audio encoder via CrispASR",
		URL:          "https://huggingface.co/cstr/voxtral-mini-4b-realtime-GGUF/resolve/main/voxtral-mini-4b-realtime-q4_k.gguf",
		Filename:     "voxtral-mini-4b-realtime-q4_k.gguf",
		Format:       "raw",
		DownloadSize: 2524137216,
		// CrispASR v0.8.57's voxtral4b_stream caps its encoder KV cache at
		// enc_max_T = 750 (15s including lookahead, ~12.5s of speech) and silently
		// drops subsequent audio until the 30s server turn reset, so route it
		// through batch /inference (segments / after-stop) until upstream
		// implements sliding-window eviction.
		Streaming:  false,
		Languages:  "multi (13)",
		Speed:      "moderate",
		Vocabulary: "none — Voxtral Realtime does not take a vocabulary prompt",
	},

	// ---- Useful Sensors Moonshine (sherpa-onnx) ----------------------------
	{
		Name:   "moonshine-tiny",
		Engine: "sherpa", Family: "Moonshine",
		Description:  "Moonshine Tiny, 27M parameters, INT8 — built for short utterances",
		URL:          "https://github.com/k2-fsa/sherpa-onnx/releases/download/asr-models/sherpa-onnx-moonshine-tiny-en-int8.tar.bz2",
		Format:       "tar.bz2",
		DownloadSize: 107600538,
		Languages:    "en",
		Speed:        "very fast",
		MeasuredRTF:  0.069,
		Vocabulary:   "none — sherpa-onnx biasing needs a transducer",
	},
	{
		Name:   "moonshine-base",
		Engine: "sherpa", Family: "Moonshine",
		Description:  "Moonshine Base, 62M parameters, INT8",
		URL:          "https://github.com/k2-fsa/sherpa-onnx/releases/download/asr-models/sherpa-onnx-moonshine-base-en-int8.tar.bz2",
		Format:       "tar.bz2",
		DownloadSize: 250807309,
		Languages:    "en",
		Speed:        "fast",
		MeasuredRTF:  0.096,
		Vocabulary:   "none — sherpa-onnx biasing needs a transducer",
	},
	{
		Name:   "moonshine-v2-tiny",
		Engine: "sherpa", Family: "Moonshine",
		Description:  "Moonshine v2 Tiny, 27M parameters, quantized ORT — merged decoder, compact footprint",
		URL:          "https://github.com/k2-fsa/sherpa-onnx/releases/download/asr-models/sherpa-onnx-moonshine-tiny-en-quantized-2026-02-27.tar.bz2",
		Format:       "tar.bz2",
		DownloadSize: 29858559,
		Languages:    "en",
		Speed:        "very fast",
		Vocabulary:   "none — sherpa-onnx biasing needs a transducer",
	},
	{
		Name:   "moonshine-v2-base",
		Engine: "sherpa", Family: "Moonshine",
		Description:  "Moonshine v2 Base, 62M parameters, quantized ORT — merged decoder",
		URL:          "https://github.com/k2-fsa/sherpa-onnx/releases/download/asr-models/sherpa-onnx-moonshine-base-en-quantized-2026-02-27.tar.bz2",
		Format:       "tar.bz2",
		DownloadSize: 111266225,
		Languages:    "en",
		Speed:        "fast",
		Vocabulary:   "none — sherpa-onnx biasing needs a transducer",
	},

	// ---- Alibaba Qwen3-ASR (sherpa-onnx) -----------------------------------
	// Note: Reson8 Rumble-2-Flash (2026-12-04, also Qwen3-ASR architecture)
	// requires k2-fsa/sherpa-onnx#4395 (merged after v2.0.3) to load its
	// added tokens and control prompt; add it once sherpa-onnx-go releases
	// v2.0.4+.
	{
		Name:   "qwen3-asr-0.6b",
		Engine: "sherpa", Family: "Qwen3",
		Description:    "Alibaba Qwen3-ASR 0.6B, INT8 — multilingual with prompt hotwords",
		URL:            "https://github.com/k2-fsa/sherpa-onnx/releases/download/asr-models/sherpa-onnx-qwen3-asr-0.6B-int8-2026-03-25.tar.bz2",
		Format:         "tar.bz2",
		DownloadSize:   878702423,
		Languages:      "multi (30+)",
		PromptHotwords: true,
		Speed:          "slow",
		Vocabulary:     "hotwords supported (comma-separated prompt list)",
	},

	// ---- FunASR (sherpa-onnx) ----------------------------------------------
	{
		Name:   "sensevoice-small",
		Engine: "sherpa", Family: "SenseVoice",
		Description:  "SenseVoice Small — five languages in one model",
		URL:          "https://github.com/k2-fsa/sherpa-onnx/releases/download/asr-models/sherpa-onnx-sense-voice-zh-en-ja-ko-yue-2024-07-17.tar.bz2",
		Format:       "tar.bz2",
		DownloadSize: 1047870769,
		Languages:    "zh, en, ja, ko, yue",
		Speed:        "moderate",
		MeasuredRTF:  0.107,
		Vocabulary:   "none — sherpa-onnx biasing needs a transducer",
	},
	{
		Name:   "paraformer",
		Engine: "sherpa", Family: "Paraformer",
		Description:  "Paraformer Chinese, non-streaming",
		URL:          "https://github.com/k2-fsa/sherpa-onnx/releases/download/asr-models/sherpa-onnx-paraformer-zh-2024-03-09.tar.bz2",
		Format:       "tar.bz2",
		DownloadSize: 996591364,
		Languages:    "zh",
		Speed:        "moderate",
		MeasuredRTF:  0.154,
		Vocabulary:   "none — sherpa-onnx biasing needs a transducer",
	},

	// ---- Zipformer (sherpa-onnx) -------------------------------------------
	{
		Name:   "zipformer-streaming",
		Engine: "sherpa", Family: "Zipformer",
		Description:  "Streaming Zipformer transducer — decodes while you speak",
		URL:          "https://github.com/k2-fsa/sherpa-onnx/releases/download/asr-models/sherpa-onnx-streaming-zipformer-en-2023-06-26.tar.bz2",
		Format:       "tar.bz2",
		DownloadSize: 310414022,
		Languages:    "en",
		Transducer:   true,
		Speed:        "fast",
		MeasuredRTF:  0.210,
		Vocabulary:   "hotwords supported (transducer)",
		Streaming:    true,
	},
	{
		Name:   "zipformer-streaming-20m",
		Engine: "sherpa", Family: "Zipformer",
		Description:  "Streaming Zipformer transducer, 20M parameters — small enough to run alongside another model as the live-preview source",
		URL:          "https://github.com/k2-fsa/sherpa-onnx/releases/download/asr-models/sherpa-onnx-streaming-zipformer-en-20M-2023-02-17.tar.bz2",
		Format:       "tar.bz2",
		DownloadSize: 127887156,
		Languages:    "en",
		Transducer:   true,
		Speed:        "fast",
		MeasuredRTF:  0.065,
		Vocabulary:   "hotwords supported (transducer)",
		Streaming:    true,
	},
	{
		Name:   "zipformer-offline",
		Engine: "sherpa", Family: "Zipformer",
		Description:  "Zipformer transducer, non-streaming",
		URL:          "https://github.com/k2-fsa/sherpa-onnx/releases/download/asr-models/sherpa-onnx-zipformer-en-2023-06-26.tar.bz2",
		Format:       "tar.bz2",
		DownloadSize: 307666046,
		Languages:    "en",
		Transducer:   true,
		Speed:        "fast",
		MeasuredRTF:  0.112,
		Vocabulary:   "hotwords supported (transducer)",
	},
	{
		Name:   "zipformer-ctc",
		Engine: "sherpa", Family: "Zipformer",
		Description:  "Zipformer CTC, non-streaming",
		URL:          "https://github.com/k2-fsa/sherpa-onnx/releases/download/asr-models/sherpa-onnx-zipformer-ctc-en-2023-10-02.tar.bz2",
		Format:       "tar.bz2",
		DownloadSize: 383165059,
		Languages:    "en",
		Speed:        "fast",
		MeasuredRTF:  0.073,
		Vocabulary:   "none — sherpa-onnx biasing needs a transducer",
	},

	// ---- Multimodal Audio LLMs (GGUF / llama.cpp) --------------------------
	// Served via a supervised warm llama-server (`-m <model> --mmproj <proj>`).
	// Note: bosonai/higgs-audio-v3-stt-GGUF awaits a llama.cpp release
	// supporting the `higgs_audio` multimodal projector.
	{
		Name:   "granite-speech-5.0-2b",
		Engine: "llama", Family: "Granite",
		Description:    "IBM Granite Speech 5.0 2B (Q4_K_M + F16 projector) — high-accuracy multilingual ASR via llama.cpp",
		URL:            "https://huggingface.co/ibm-granite/granite-speech-5.0-2b-GGUF/resolve/main/granite-speech-5.0-2b-Q4_K_M.gguf",
		Filename:       "granite-speech-5.0-2b-Q4_K_M.gguf",
		MMProjURL:      "https://huggingface.co/ibm-granite/granite-speech-5.0-2b-GGUF/resolve/main/mmproj-model-f16.gguf",
		MMProjFilename: "mmproj-model-f16.gguf",
		Format:         "raw",
		DownloadSize:   2298602112, // 1139247360 + 1159354752
		Languages:      "multi (en, fr, de, es, pt, ja)",
		Speed:          "moderate",
		LlamaProtocol:  "chat",
		Vocabulary:     "prompt — the [vocabulary] table is appended to the llama.cpp transcription instruction",
	},
	{
		Name:   "voxtral-mini-3b",
		Engine: "llama", Family: "Voxtral",
		Description:    "Mistral Voxtral Mini 3B 2507 (Q4_K_M + Q8_0 projector) — multilingual audio-LLM via llama.cpp",
		URL:            "https://huggingface.co/ggml-org/Voxtral-Mini-3B-2507-GGUF/resolve/main/Voxtral-Mini-3B-2507-Q4_K_M.gguf",
		Filename:       "Voxtral-Mini-3B-2507-Q4_K_M.gguf",
		MMProjURL:      "https://huggingface.co/ggml-org/Voxtral-Mini-3B-2507-GGUF/resolve/main/mmproj-Voxtral-Mini-3B-2507-Q8_0.gguf",
		MMProjFilename: "mmproj-Voxtral-Mini-3B-2507-Q8_0.gguf",
		Format:         "raw",
		DownloadSize:   3188716000, // 2473001920 + 715714080
		Languages:      "multi (en, es, fr, pt, hi, de, nl, it)",
		Speed:          "moderate",
		LlamaProtocol:  "chat",
		Vocabulary:     "prompt — the [vocabulary] table is appended to the llama.cpp transcription instruction",
	},
	{
		Name:   "voxtral-mini-4b-realtime",
		Engine: "llama", Family: "Voxtral",
		Description:    "Mistral Voxtral Mini 4B Realtime 2602 (Q4_K_M + Q8_0 projector) — streaming audio encoder via llama-server /v1/realtime",
		URL:            "https://huggingface.co/ggml-org/Voxtral-Mini-4B-Realtime-2602-GGUF/resolve/main/Voxtral-Mini-4B-Realtime-2602-Q4_K_M.gguf",
		Filename:       "Voxtral-Mini-4B-Realtime-2602-Q4_K_M.gguf",
		MMProjURL:      "https://huggingface.co/ggml-org/Voxtral-Mini-4B-Realtime-2602-GGUF/resolve/main/mmproj-Voxtral-Mini-4B-Realtime-2602-Q8_0.gguf",
		MMProjFilename: "mmproj-Voxtral-Mini-4B-Realtime-2602-Q8_0.gguf",
		Format:         "raw",
		DownloadSize:   3615000032, // 2551244000 + 1063756032
		Languages:      "multi (13)",
		Speed:          "moderate",
		LlamaProtocol:  "realtime",
		Vocabulary:     "none — Voxtral Realtime takes no prompt in llama.cpp",
	},
	{
		Name:   "qwen3-asr-1.7b",
		Engine: "llama", Family: "Qwen3",
		Description:    "Alibaba Qwen3-ASR 1.7B (Q8_0 + Q8_0 projector) — high-accuracy multilingual ASR via llama.cpp",
		URL:            "https://huggingface.co/ggml-org/Qwen3-ASR-1.7B-GGUF/resolve/main/Qwen3-ASR-1.7B-Q8_0.gguf",
		Filename:       "Qwen3-ASR-1.7B-Q8_0.gguf",
		MMProjURL:      "https://huggingface.co/ggml-org/Qwen3-ASR-1.7B-GGUF/resolve/main/mmproj-Qwen3-ASR-1.7B-Q8_0.gguf",
		MMProjFilename: "mmproj-Qwen3-ASR-1.7B-Q8_0.gguf",
		Format:         "raw",
		DownloadSize:   2520744608, // 2165035232 + 355709376
		Languages:      "multi (30+)",
		Speed:          "moderate",
		LlamaProtocol:  "chat",
		Vocabulary:     "prompt — the [vocabulary] table is appended to the llama.cpp transcription instruction",
	},
	{
		Name:   "gemma-4-e2b",
		Engine: "llama", Family: "Gemma",
		Description:    "Google Gemma 4 E2B IT (Q4_0 + Q8_0 projector) — multimodal audio-LLM via llama.cpp",
		URL:            "https://huggingface.co/ggml-org/gemma-4-E2B-it-GGUF/resolve/main/gemma-4-E2B-it-Q4_0.gguf",
		Filename:       "gemma-4-E2B-it-Q4_0.gguf",
		MMProjURL:      "https://huggingface.co/ggml-org/gemma-4-E2B-it-GGUF/resolve/main/mmproj-gemma-4-E2B-it-Q8_0.gguf",
		MMProjFilename: "mmproj-gemma-4-E2B-it-Q8_0.gguf",
		Format:         "raw",
		DownloadSize:   3398849280, // 2841481184 + 557368096
		Languages:      "multi",
		Speed:          "moderate",
		LlamaProtocol:  "chat",
		Vocabulary:     "prompt — the [vocabulary] table is appended to the llama.cpp transcription instruction",
	},
}

// index maps the catalog by name by name. There is exactly one name per
// model: a name that does not appear here does not resolve, and the caller
// says which real entries came closest rather than guessing a download.
var index = buildIndex()

func buildIndex() map[string]KnownModel {
	m := make(map[string]KnownModel, len(Catalog))
	for _, entry := range Catalog {
		spec := entry
		// A sherpa model unpacks into a directory named after the entry,
		// because that is what speech.ResolveSherpaModelDir looks for. An
		// entry that was renamed after the download already existed pins
		// TargetDir itself, and keeps the directory it had.
		if (spec.Engine == "sherpa" || spec.Engine == "llama" || spec.Engine == "crisp") && spec.TargetDir == "" {
			spec.TargetDir = spec.Name
		}
		m[spec.Name] = spec
	}
	return m
}

// Summary lists the downloadable names grouped by family. It is
// generated from modelCatalog so it cannot drift from what pull accepts.
func Summary() string {
	var families []string
	byFamily := map[string][]string{}
	for _, m := range Catalog {
		if _, seen := byFamily[m.Family]; !seen {
			families = append(families, m.Family)
		}
		byFamily[m.Family] = append(byFamily[m.Family], m.Name)
	}

	width := 0
	for _, f := range families {
		width = max(width, len(f)+1)
	}

	var b strings.Builder
	b.WriteString("Available models (`mavor models list` for sizes and languages):\n")
	for _, f := range families {
		fmt.Fprintf(&b, "  %-*s  %s\n", width, f+":", strings.Join(byFamily[f], ", "))
	}
	return b.String()
}

// UnknownModelError reports a name the catalog does not carry, naming the
// entries closest to what was typed. There is no fallback download: one name
// per model means a typo is an error, and an error that lists real candidates
// is more use than one that silently fetches something else.
func UnknownModelError(name string) error {
	near := Nearest(name, 3)
	if len(near) == 0 {
		return fmt.Errorf("unknown model %q\n\n%s", name, Summary())
	}
	return fmt.Errorf("unknown model %q — did you mean %s?\n\n%s",
		name, strings.Join(quoteAll(near), " or "), Summary())
}

func quoteAll(names []string) []string {
	out := make([]string, len(names))
	for i, n := range names {
		out[i] = fmt.Sprintf("%q", n)
	}
	return out
}

// Nearest ranks the catalog by how close each name is to what was
// typed and returns the best few. Closeness is edit distance, with a name that
// contains the typed string pulled to the front so that "base.en" still finds
// "whisper-base.en" after the family prefixes landed — that substring case is
// exactly the mistake the rename creates.
func Nearest(name string, limit int) []string {
	type scored struct {
		name     string
		contains bool
		dist     int
	}
	lower := strings.ToLower(name)

	var all []scored
	for _, m := range Catalog {
		cand := strings.ToLower(m.Name)
		all = append(all, scored{
			name:     m.Name,
			contains: strings.Contains(cand, lower) || strings.Contains(lower, cand),
			dist:     editDistance(lower, cand),
		})
	}
	sort.SliceStable(all, func(i, j int) bool {
		if all[i].contains != all[j].contains {
			return all[i].contains
		}
		return all[i].dist < all[j].dist
	})

	var out []string
	for _, s := range all {
		// A candidate that shares nothing with what was typed is noise; the
		// summary below the message already lists the whole catalog.
		if !s.contains && s.dist > len(lower) {
			break
		}
		out = append(out, s.name)
		if len(out) == limit {
			break
		}
	}
	return out
}

// editDistance is Levenshtein, iterative with a single row. The catalog has a
// couple of dozen short names, so the naive version is free.
func editDistance(a, b string) int {
	prev := make([]int, len(b)+1)
	curr := make([]int, len(b)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(a); i++ {
		curr[0] = i
		for j := 1; j <= len(b); j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			curr[j] = min(prev[j]+1, min(curr[j-1]+1, prev[j-1]+cost))
		}
		prev, curr = curr, prev
	}
	return prev[len(b)]
}

// Lookup returns the catalog entry for a name. There is exactly one name per
// model, so a name that does not resolve here is not a model mavor knows —
// the caller says which real entries came closest rather than guessing.
func Lookup(name string) (KnownModel, bool) {
	m, ok := index[name]
	return m, ok
}

// Count reports how many models the catalog carries.
func Count() int { return len(index) }
