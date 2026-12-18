---
title: "Headless batch transcription (`mavor transcribe`)"
status: accepted
stage: CURRENT
verified: 2026-12-18
verified_commit: 182502f
covers:
  - cmd/mavor/transcribe_cmd.go
  - cmd/mavor/root.go
  - internal/audio/wavheader.go
  - internal/speech/words.go
  - internal/speech/speech.go
  - internal/speech/server.go
  - internal/speech/sherpa.go
  - internal/speech/sherpa_cgo.go
  - internal/speech/chunking.go
  - internal/speech/factory.go
tags: [cli, speech, batch, timestamps, reference]
summary: "As-built reference for headless WAV transcription via mavor transcribe: pure word-timestamp aggregation and chunk stitching, optional speech.WordTranscriber adapters, scratch isolation, and exit-code semantics."
---

# Headless batch transcription (`mavor transcribe`)

**Status:** Verified 2026-12-18 against `182502f`.

`mavor transcribe` runs `mavor`'s existing local and remote speech backends
directly on a WAV file, emitting either plain text or a structured JSON payload
with optional per-word timestamps and confidence scores. It is a standalone,
headless command: it never connects to the daemon socket, never initializes
Wayland, PipeWire, audio ducking, or overlays, and never writes to
`mavor history`.

| Component | Lives in | Key symbols |
| :--- | :--- | :--- |
| Headless CLI shell and single `stdout` writer | `cmd/mavor` | `newTranscribeCmd`, `runTranscribe`, `writeTranscribeOutput`, `cliExitError` |
| Pure request validation, token aggregation, and chunk stitching | `internal/speech` | `Word`, `Result`, `WordChunk`, `WordTranscriber`, `TranscribeRequest`, `ResolveTranscribeConfig`, `CapPromptString`, `AggregateSherpaTokensToWords`, `ParseWhisperFullJSON`, `ParseServerVerboseJSON`, `StitchWordChunks` |
| WAV header inspection without loading samples | `internal/audio` | `WAVInfo`, `InspectWAV` |
| Word-timestamp runtime adapters and factory seam | `internal/speech` | `WhisperCli`, `WordCommandWithOpts`, `ServerTranscriber`, `SherpaTranscriber`, `SherpaWordRecognizer`, `ChunkingTranscriber`, `FactoryOptions`, `FactoryForWithOptions` |

**Reads with:** [`how-mavor-works.md`](how-mavor-works.md) (daemon seams,
runtime vs. placement, and `speech.Transcriber`),
[`repository-and-cli.md`](repository-and-cli.md) (full CLI command summary).

---

## Invariants and ownership

- **Headless isolation.** `mavor transcribe` never dials the daemon IPC socket,
  never touches Wayland, PipeWire, audio ducking, or HUD presentation, and never
  appends to `mavor history`. Interactive dictation callers in `internal/daemon`
  remain on `speech.Transcriber` and `speech.StreamTranscriber`.
- **Single `stdout` writer.** `writeTranscribeOutput` in `cmd/mavor` is the only
  writer to `stdout`, and it writes only after transcription succeeds. All
  warnings, structured logs, and errors go exclusively to `stderr`.
- **Per-invocation scratch ownership.** Each non-empty invocation creates a
  private temporary directory (`os.MkdirTemp`) and removes it on exit or
  `SIGINT`/`SIGTERM`. Setting `cfg.Paths.Socket` inside that directory redirects
  derived hotwords files (`speech.HotwordsPath`) into the scratch directory,
  while `FactoryOptions.ScratchDir` keeps `whisper-cli` JSON sidecars and
  `ChunkingTranscriber` slice WAVs out of the caller's audio directory and
  isolated across concurrent runs.
- **Pure normalization core.** Flag resolution, prompt capping, subword-to-word
  aggregation, JSON parsing, and overlap stitching live in `internal/speech`
  with zero filesystem, network, or subprocess I/O.
- **No fabricated timestamps or confidence.** Backends that cannot produce word
  timings refuse `--word-timestamps` loudly. When a backend omits token
  probabilities, `prob` is omitted from JSON rather than filled with `0` or `1`.
  When a backend emits token start times without durations, `endSec` is bounded
  from the next word's start (or file duration) and marked with
  `endSecInferred: true`.
- **Non-speech stripping before emission.** Whisper non-speech annotations
  (`[BLANK_AUDIO]`, `(music)`, `*coughs*`) are stripped via
  `speech.StripNonSpeech` (and `stripNonSpeechWords` for word lists) while
  spoken disfluencies (`uh`, `um`, restarts) are preserved verbatim.

---

## Output contract

When no `config.toml` exists on disk, `mavor transcribe` starts from
`config.Default()` via `config.Load` and applies CLI overrides for the current
invocation only.

- **Plain text (default):** writes the stripped transcript followed by a
  trailing newline to `stdout`.
- **JSON (`--json`):** writes one UTF-8 JSON object (HTML escaping disabled)
  followed by a trailing newline to `stdout`:

```json
{
  "text": "hello um world",
  "model": "parakeet-tdt-0.6b-v2",
  "runtime": "sherpa-onnx",
  "placement": "in-process",
  "durationSec": 12.48,
  "words": [
    {"text": "hello", "startSec": 0.12, "endSec": 0.44, "prob": 0.96},
    {"text": "um", "startSec": 0.88, "endSec": 1.04, "prob": 0.81},
    {"text": "world", "startSec": 1.12, "endSec": 1.56, "prob": 0.94}
  ]
}
```

Field semantics:

- `text`: full transcript with non-speech annotations removed and spoken
  disfluencies preserved verbatim.
- `model`, `runtime`, `placement`: resolved values from `speech.Resolution`
  (honest execution provenance).
- `durationSec`: input WAV duration in seconds (`float64`), computed from the
  RIFF `fmt ` and `data` chunks by `audio.InspectWAV`.
- `words`: present if and only if `--word-timestamps` is set; emits `[]` (never
  `null`) on zero-length or silent audio.
  - `text`: surface word text (control tokens and non-speech spans excluded).
  - `startSec`, `endSec`: offsets in seconds from the start of the input file,
    clamped so `0 <= startSec <= endSec <= durationSec` with monotonically
    non-decreasing `startSec`.
  - `endSecInferred` (`bool`, omitted when false): `true` only when the backend
    did not provide per-token durations and `endSec` was bounded from the next
    word's start or `durationSec`.
  - `prob` (`*float64`, omitted when nil): word confidence in `[0.0, 1.0]`.

---

## Pure word aggregation and chunk stitching

`internal/speech` separates request validation and data shaping from backend
execution:

- **Request validation (`ResolveTranscribeConfig`):** merges CLI overrides onto
  the loaded `config.Config`, validates `--word-timestamps` requires `--json`,
  checks `--threads` is non-negative and `--chunking` is one of `auto`, `vad`,
  `overlap`, or `off`, resolves runtime and placement via `models.Select`, and
  rejects runtime-incompatible flags (`--server-url` on `sherpa-onnx`,
  `--hotwords` on non-sherpa runtimes, `--prompt` on `sherpa-onnx`).
- **`sherpa-onnx` token aggregation (`AggregateSherpaTokensToWords`):** starts
  a new word on tokens prefixed with SentencePiece `▁` (`\u2581`) or a leading
  ASCII space and joins continuation subwords onto the current word. When token
  durations are present (such as TDT models), `endSec` is the latest token
  `timestamp + duration`; otherwise `endSec` is inferred from the next word's
  `startSec` (or `durationSec` for the last word) with `EndSecInferred = true`.
  When `YsLogProbs` is present, `prob` is the exponentiated mean log-probability
  clamped to `[0.0, 1.0]`.
- **`whisper.cpp` token aggregation (`ParseWhisperFullJSON`):** skips control
  tokens (`[_*]` and `<|...|>`), groups leading-space or tab-prefixed subword
  tokens into words, converts millisecond offsets (or fractional second
  `start`/`end` fields) to seconds, computes per-word confidence as the
  geometric mean of token probabilities, and strips single-word and multi-word
  non-speech annotation spans.
- **Server `verbose_json` parsing (`ParseServerVerboseJSON`):** accepts
  top-level `words[]`, per-segment `words[]`, or per-segment `tokens[]`
  (decoded via the Whisper token aggregator). If the response contains speech
  text with no word or token timings, it returns an error rather than
  synthesizing timings.
- **Chunk stitching (`StitchWordChunks`):** shifts each chunk's word timestamps
  by the chunk's `StartSec`. Non-overlapping chunks concatenate in order.
  Overlapping chunks align the longest matching normalized word suffix/prefix
  across the boundary (mirroring `speech.StitchOverlappingTexts`), keeping left
  words up to the overlap midpoint and right words after it — or splitting at
  the midpoint timestamp when no lexical match exists — then clamp all words to
  monotonic `[0, durationSec]`.

> [!WARNING]
> Do not route raw `--prompt` strings through `CapPhrasesForPrompt` as a single
> element. `CapPhrasesForPrompt` treats each slice element as indivisible and
> drops the entire string once it exceeds the Whisper prompt token cap. Use
> `CapPromptString`, which splits on whitespace, truncates at a word boundary,
> and logs a warning to `stderr`.

---

## Runtime adapters and audio compatibility

**WordTranscriber** *(coined here)* is an optional capability interface
(`speech.WordTranscriber`) discovered by type assertion beside
`speech.Transcriber`, so backends that do not emit word timings and daemon
callers that do not consume them remain unaffected.

### Audio input contract

`audio.InspectWAV` walks RIFF/WAVE chunks (skipping `LIST`/`INFO` and similar
metadata chunks) to extract format parameters and exact duration without loading
audio samples into memory. Non-WAV containers are rejected.

- **`sherpa-onnx`:** reads 16-, 24-, or 32-bit signed PCM and 32-bit IEEE float
  WAVs (mono or multi-channel, downmixed to mono) via `speech.ReadWAVAudio` and
  relies on `sherpa-onnx`'s internal resampler.
- **`whisper.cpp` and `ChunkingTranscriber`:** require 16 kHz mono 16-bit PCM
  WAV. Any other sample rate, channel count, bit depth, or audio format fails
  loudly naming the required format rather than invoking `ffmpeg`.

> [!WARNING]
> `audio.AudioDuration`, `audio.SliceWAV`, and `audio.FindSilenceSplitPoints`
> assume 16 kHz mono 16-bit PCM. Never call them on arbitrary `sherpa-onnx`
> inputs: `SherpaTranscriber.TranscribeWords` chunks in memory over the
> `(sampleRate, []float32)` slice returned by `ReadWAVAudio`.

### Backend word-timestamp support

| Runtime / Placement | Plain & `--json` | `--json --word-timestamps` | Mechanism |
| :--- | :--- | :--- | :--- |
| `sherpa-onnx` offline | Yes | Yes | `cgoOfflineRecognizer.DecodeAudioWords` returns `Tokens`, `Timestamps`, `Durations`, `YsLogProbs`; TDT models yield exact `endSec`, others set `endSecInferred: true`. |
| `sherpa-onnx` online/streaming | Yes | Yes | `cgoOnlineRecognizer.DecodeAudioWords` returns `Tokens` and `Timestamps` only (`endSecInferred: true`, `prob` omitted). |
| `whisper.cpp` subprocess (`WhisperCli`) | Yes | Yes | Runs `whisper-cli` with full JSON output written to `<tmpDir>/out.json` (omitting `-nt`), then parses via `ParseWhisperFullJSON`. |
| `whisper.cpp` local-server / remote (`ServerTranscriber`) | Yes | Conditional | Posts `verbose_json` with word granularity via `runSupervisedWithGPUFallback`; fails loudly if the server omits word or token timings. |
| `crispasr` / `llama.cpp` | Yes | Refused (`EX_CONFIG`) | Rejected before model load, naming `whisper.cpp` and `sherpa-onnx` as supported runtimes. |

### Long-audio chunking

Recordings longer than the chunk threshold (roughly half a minute, keeping
below Whisper's 30-second internal window and bounding full-attention encoder
RAM on `sherpa-onnx`) are segmented according to `--chunking`:

- `auto` *(default)*: splits at silence boundaries when available, falling back
  to overlapping sliding windows.
- `vad`: splits at silence boundaries only; falls back to a single pass if none
  exist.
- `overlap`: always uses overlapping sliding windows.
- `off`: decodes the entire file in one pass.

`whisper.cpp` placements wrap in `ChunkingTranscriber`, writing temporary slice
WAVs under `ChunkingTranscriber.ScratchDir`. `sherpa-onnx` is not wrapped by
`FactoryForWithOptions`; `SherpaTranscriber.TranscribeWords` performs the same
modes in memory over `[]float32` samples.

> [!WARNING]
> Always pass `FactoryOptions.ScratchDir` when constructing batch transcribers.
> Without it, `ChunkingTranscriber` falls back to `config.SelectScratchDir`,
> which is shared across invocations.

---

## Failure modes and exit codes

`cmd/mavor/root.go` checks typed `cliExitError` before
`daemon.IsPermanentStartupError` so missing input audio exits `1` rather than
being misclassified as `EX_CONFIG` (`78`) via `os.ErrNotExist`.

> [!WARNING]
> Do not remove the `cliExitError` check ahead of
> `daemon.IsPermanentStartupError` in `exitCodeForError`. Because
> `IsPermanentStartupError` treats any wrapped `os.ErrNotExist` as `EX_CONFIG`,
> missing `<audio>` files would otherwise exit `78` instead of `1`.

| Condition | Behavior | Exit code |
| :--- | :--- | :--- |
| Valid WAV (including zero-length or pure silence) | Prints transcript or JSON (`words: []` when requested) to `stdout` | `0` |
| Wrong argument count, stdin `-`, `--word-timestamps` without `--json`, negative `--threads`, invalid `--chunking` | Usage error on `stderr`, empty `stdout`, no model loaded | `1` |
| Missing/unreadable `<audio>`, non-WAV file, or non-16 kHz mono 16-bit PCM WAV on `whisper.cpp` | Error on `stderr`, empty `stdout` | `1` |
| Remote `--server-url` omits word/token timings under `--word-timestamps`, or decode error | Error on `stderr`, empty `stdout` | `1` |
| Uninstalled model, config load failure, unreadable `--hotwords`, incompatible flag/runtime (`--server-url` on `sherpa-onnx`, `--hotwords` on non-sherpa, `--prompt` on `sherpa-onnx`), or `--word-timestamps` on `crispasr`/`llama.cpp` | Error on `stderr`, empty `stdout`, no model loaded | `78` (`EX_CONFIG`) |
| `SIGINT` or `SIGTERM` during decode | Cancels context, reaps child processes, removes scratch directory, empty `stdout` | non-zero |

---

## What is not here

- **No dedicated GPU host HTTP daemon in `mavor`:** `--server-url` targets any
  existing `whisper-server` or OpenAI-compatible HTTP endpoint via
  `PlacementRemote`.
- **No `ffmpeg` container transcoding:** WAV input only; callers transcode
  compressed formats upstream.
- **No stdin piping (`mavor transcribe -`):** WAV header inspection and chunk
  slicing require seekable files.
- **No take-scoring, pause-threshold editing, or speaker diarization:** `mavor`
  emits raw word timings and confidence; downstream consumers own editorial
  scoring.
- **No daemon, overlay, or history integration:** interactive dictation is
  untouched.

---

## Why it's this way

| ID | Ruling |
| :--- | :--- |
| OQ-CLI1 | Designer decision (owner may overturn): ship self-contained headless `mavor transcribe` (local `sherpa-onnx` / `whisper.cpp`) as the primary batch interface, with optional `--server-url` mapped to existing `PlacementRemote` for host GPU offloading rather than adding a dedicated GPU host HTTP daemon. |

---

## Current values

Verified at `182502f`. The prose above explains what each of these is for; this
table is the only place the exact values are stated. For the complete CLI flag
list and help text, run `mavor transcribe --help`.

| Value | Setting | Defined in |
| :--- | :--- | :--- |
| WAV header chunk scan limit | 64 KiB (`64 * 1024`) | `internal/audio` (`wavHeaderScanLimit`) |
| Whisper required audio format | 16 kHz, 1 channel, 16-bit PCM (`AudioFormat == 1`) | `internal/speech` (`validatePCM16kMonoWAV`) |
| Default chunking mode | `"auto"` | `internal/config` (`DefaultChunking`) |
| Silence-split chunk bounds | min `15s`, max `28s` | `internal/speech` (`DefaultMinChunkDuration`, `DefaultMaxChunkDuration`) |
| Sliding-window chunk bounds | window `24s`, overlap `4s` | `internal/speech` (`DefaultSlidingWindowDuration`, `DefaultOverlapDuration`) |
| Overlap lexical match window | max suffix `25` words, max right offset `12` words, min match `2` words | `internal/speech` (`stitchWordPair`) |
| Whisper initial prompt cap | `224` estimated tokens | `internal/speech` (`WhisperPromptTokenCap`) |
| Probability log floor | `1e-12` | `internal/speech` (`geometricMeanProb`) |
| `whisper-cli` word-timestamp flags | `-ojf -sow -np -of <tmpDir>/out` (omits `-nt`) | `internal/speech` (`WordCommandWithOpts`) |
| Server word-timestamp form fields | `response_format=verbose_json`, `timestamp_granularities[]=word` | `internal/speech` (`ServerTranscriber.transcribeWordsOnce`) |
| Scratch directory prefixes | `mavor-transcribe-*` (CLI), `mavor-whisper-*` (subprocess) | `cmd/mavor` (`runTranscribe`), `internal/speech` (`WhisperCli.TranscribeWords`) |
| Config/runtime error exit code | `78` (`EX_CONFIG`) | `cmd/mavor` (`exitConfig`) |
