---
status: accepted
stage: DECIDED
next: "Execute companion implementation plan batch-word-timestamp-cli-plan.md (starting with Task s1)"
---

# Headless batch transcription reuses the speech seam, never the daemon

**Status:** 2026-12-17. Nothing built; source inspected at `0ad0eed`. Scoped with `@explainers` in Flapboard `MAVOR-21-batch-word-timestamp-stt-for-explainers`.

> **In short.** `mavor transcribe` runs `mavor`'s existing local and remote ASR backends directly on WAV files with structured word-level timestamps and confidence, without starting a daemon, Wayland session, or PipeWire recorder.

**Why it matters.** `explainers` records 5–15 minute multi-take human voiceovers inside `yolo-jail` and needs domain-biased transcription (`matt-craft`, `tillr`, `flapboard`, `yolo-jail`, `doit`), verbatim disfluencies (`uh`/`um`), per-word timestamps, and per-word confidence to score and pick the cleanest take per beat.

**The shape.** A pure `speech.Word` / `speech.Result` contract (token-to-word aggregation and chunk-offset stitching) in `internal/speech`, exposed through an optional `speech.WordTranscriber` interface and a thin headless `cmd/mavor/transcribe_cmd.go` CLI shell.

**Cost.** Adds a second capability interface beside `speech.Transcriber` and requires `whisper.cpp` and `sherpa-onnx` adapters to parse token timing; runtimes that cannot produce word timestamps refuse `--word-timestamps` loudly rather than faking them.

**Start at [§1](#1-cli-contract)** — the headless command contract and JSON schema. Everything else falls out of it.

**Needs your ruling:** None (designer decisions recorded in [Decision Ledger](#decision-ledger); owner may overturn).

**Reads with:** [`batch-word-timestamp-cli-plan.md`](batch-word-timestamp-cli-plan.md) (completed companion implementation plan, ready for build), [`model-benchmarks.md`](../reports/model-benchmarks.md) (measured CPU/GPU speed and CER), [`how-mavor-works.md`](../reference/how-mavor-works.md) (existing speech and placement seams).

---

## 1. CLI Contract

```text
mavor transcribe <audio> [flags]
```

`mavor transcribe` is a standalone, headless command. It never connects to the daemon socket, never initializes Wayland, PipeWire, audio ducking, or overlays, and never appends to `mavor history`.

### Flags and precedence

CLI flags override `config.toml` for the current invocation only. When no `config.toml` exists on disk (such as a fresh container), `mavor transcribe` starts from `config.Default()` and applies flags on top.

| Flag | Type | Default | Behavior |
| :--- | :--- | :--- | :--- |
| `<audio>` | positional | required | Path to a single WAV file. Passing zero or multiple paths exits `1`. Stdin (`-`) is not supported in v1. |
| `--model` | string | config `model` | Catalog model name or hand-installed sherpa directory, resolved via `models.Select` and `speech.Resolve`. |
| `--json` | bool | `false` | Emit one JSON object to `stdout` instead of plain text. |
| `--word-timestamps` | bool | `false` | Include per-word timestamps and confidence in `words[]`. Requires `--json`; passing `--word-timestamps` without `--json` fails immediately before loading any model. |
| `--prompt` | string | `""` | Override Whisper initial prompt for this run (still capped at `speech.WhisperPromptTokenCap` = 224 tokens, warning on `stderr` if truncated). |
| `--hotwords` | string | `""` | Path to a newline-delimited hotwords file for `sherpa-onnx` transducer models. An unreadable file is a hard error (never silently ignored). |
| `--server-url` | string | `""` | Override `advanced.server` (`PlacementRemote`) to post audio to a remote or host-forwarded HTTP transcription server. |
| `--no-gpu` | bool | `false` | Force CPU execution (`gpu = "off"`). |
| `--threads` | int | `0` | Override CPU thread count (`0` keeps config/runtime default). |
| `--chunking` | string | `"auto"` | Long-audio segmentation mode: `auto`, `vad`, `overlap`, or `off`. |

### Output contract

- **Plain text (default):** writes the recognized transcript followed by a trailing newline to `stdout`, with `speech.StripNonSpeech` applied (matching `mavor`'s rule that `[BLANK_AUDIO]` is non-speech, not spoken text).
- **JSON (`--json`):** writes a single UTF-8 JSON object followed by a trailing newline to `stdout`:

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

- `text`: full transcript string with spoken disfluencies (`uh`, `um`, restarts) preserved verbatim.
- `model`, `runtime`, `placement`: resolved values from `speech.Resolution` (honest execution provenance).
- `durationSec`: input WAV duration in seconds (`float64`).
- `words`: present if and only if `--word-timestamps` is set. On silent or empty audio, emits `[]` (never `null`).
  - `text`: word surface text as recognized (verbatim disfluencies preserved; Whisper control tokens and non-speech annotations excluded).
  - `startSec`, `endSec`: non-negative offsets in seconds from the start of `<audio>`, satisfying `0 <= startSec <= endSec <= durationSec` and monotonic non-decreasing `startSec` across `words[]`.
  - `endSecInferred` (`bool`, `omitempty`): `true` only when the backend emitted token start times without durations and `endSec` was bounded from the next word's start or `durationSec`.
  - `prob` (`*float64`, `omitempty`): word confidence in `[0.0, 1.0]`. Omitted when the backend does not expose probabilities — never fabricated as `0` or `1`.

## 2. Pure Core vs. Effectful Shell and Ownership

### Pure decision and normalization layer (`internal/speech`)

All data shaping is pure (no filesystem, network, or subprocess I/O):

1. **Request resolution:** merges base `config.Config` and CLI overrides into an effective `config.Config` and validates flag compatibility (`--word-timestamps` requires `--json`; `--server-url` is rejected for `sherpa-onnx` models per `models.Select`; explicit `--hotwords` is rejected for non-sherpa runtimes; explicit `--prompt` is rejected for `sherpa-onnx`).
2. **Token-to-word aggregation (`AggregateTokensToWords`):** merges subword pieces into whole words using backend-specific token boundaries:
   - **`sherpa-onnx`:** starts a new word on tokens prefixed with SentencePiece `▁` (`\u2581`) or leading ASCII space, joining continuation subwords onto the current word. `startSec` is the first token's timestamp; `endSec` is the last token's `timestamp + duration` when `Durations` is populated (e.g. TDT models like `parakeet-tdt-0.6b-v2`), or the next word's `startSec` (capped at `durationSec`) with `EndSecInferred = true` when `Durations` is absent. `prob` is `exp(mean(YsLogProbs))` clamped to `[0.0, 1.0]` when `YsLogProbs` is present, or `nil` when absent.
   - **`whisper.cpp`:** skips special/control tokens (`[_BEG_]`, `[_TT_*]`, `<|...|>`), drops bracketed/parenthesised non-speech annotation spans (`[BLANK_AUDIO]`, `(music)`, `*coughs*`), groups subword tokens starting with a leading space into whole words, converts millisecond offsets (`from`/`to`) to seconds, and aggregates token probabilities `p` by geometric mean (`exp(mean(ln(max(p, 1e-12))))`).
3. **Chunk-offset shifting and overlap stitching (`StitchWordChunks`):** shifts every chunk's `startSec` and `endSec` by `slice.StartTime.Seconds()`. For silence-split chunks, concatenates word lists in order. For overlapping sliding-window chunks (24 s window, 4 s overlap), aligns the longest matching normalized word suffix/prefix across the boundary (mirroring `speech.StitchOverlappingTexts`), keeping the left chunk's words up to the overlap midpoint and the right chunk's words after it, then clamping timestamps to remain monotonic.

### Effectful shell (`cmd/mavor/transcribe_cmd.go` and adapters)

- **`WordTranscriber` interface:** an optional capability interface in `internal/speech` (`TranscribeWords(ctx context.Context, wavPath string) (Result, error)`) implemented by `WhisperCli`, `ServerTranscriber`, `SherpaTranscriber`, and `ChunkingTranscriber`. Existing `speech.Transcriber` callers in `internal/daemon` are untouched.
- **One-writer rules:**
  - `stdout` has one writer: `transcribe_cmd.go`, only after transcription completes with no error. Loggers, subprocesses, and warnings write exclusively to `stderr`.
  - Scratch files have one owner: each invocation creates a private temp directory (`os.MkdirTemp`) and removes it on exit (`defer os.RemoveAll`). `whisper-cli -ojf` writes its JSON sidecar via `-of <scratchDir>/out` so it never dirties the caller's audio directory and never races with another invocation on the same WAV. Temporary hotwords files (when derived from `config.toml` `[vocabulary]`) live in that same scratch directory, never in `speech.HotwordsPath` beside the daemon socket.
  - `mavor history` is never written by `mavor transcribe`.

## 3. Runtime & Audio Compatibility

### Audio input contract

- Accepts standard RIFF/WAVE files (16-, 24-, or 32-bit signed PCM, or 32-bit IEEE float; mono or multi-channel).
- **`sherpa-onnx`:** reads via `speech.ReadWAVAudio` (downmixing multi-channel to mono) and relies on `sherpa-onnx`'s `AcceptWaveform(sampleRate, samples)` internal resampler.
- **`whisper.cpp`:** requires 16 kHz mono 16-bit PCM WAV. If given a WAV with a different sample rate or channel count, `mavor transcribe` fails loudly with an actionable error naming the expected format (16 kHz mono 16-bit PCM WAV) rather than shelling out to `ffmpeg`.
- Non-WAV containers (MP3, M4A, FLAC, OGG) are rejected with an actionable error.

### Backend word-timestamp matrix

| Runtime / Placement | Plain & `--json` | `--json --word-timestamps` | Notes |
| :--- | :--- | :--- | :--- |
| `sherpa-onnx` offline (`parakeet-tdt-0.6b-v2`, `canary-1b`, `sensevoice`) | Yes | Yes | `OfflineRecognizerResult` exposes `Tokens`, `Timestamps`, `Durations`, `YsLogProbs`. TDT models give exact `endSec`; non-TDT models set `endSecInferred: true`. |
| `sherpa-onnx` online/streaming (`zipformer`, `nemotron`, `fastconformer`) | Yes | Yes | `OnlineRecognizerResult` exposes `Tokens` and `Timestamps` only: `endSecInferred: true`, `prob` omitted. |
| `whisper.cpp` subprocess (`whisper-cli`) | Yes | Yes | Runs `whisper-cli -ojf -sow -np -of <scratch>/out` (omitting `-nt`). Native token offsets and `p`. |
| `whisper.cpp` local-server / remote (`--server-url`) | Yes | Conditional | Requests `response_format=verbose_json` (and `timestamp_granularities[]=word`). Succeeds when the response carries word or token timings; fails loudly if the server returns only plain text or segment-only timestamps. |
| `crispasr` / `llama.cpp` | Yes | Refused (`EX_CONFIG` 78) | Neither runtime currently returns word-level timestamps in `mavor`. Fails loudly naming supported runtimes (`whisper.cpp`, `sherpa-onnx`). |

### Long-audio chunking (5–15 minute recordings)

- **`whisper.cpp`:** wrapped in `ChunkingTranscriber` (default `auto`: silence splits between 15 s and 28 s, falling back to 24 s sliding windows with 4 s overlap) to prevent Whisper's 30-second window drops, using `StitchWordChunks` to preserve global timestamps.
- **`sherpa-onnx` offline:** has no 30-second window drop, but full-attention encoders scale quadratically in RAM on 10–15 minute clips. When `--chunking` is `auto` or `vad` and silence split points exist, `mavor transcribe` segments at silence boundaries (default max 28 s) and shifts timestamps cleanly; `--chunking off` decodes the whole file in one pass.

### Performance context

From [`model-benchmarks.md`](../reports/model-benchmarks.md) and live daemon telemetry:

- **CPU-only inside `yolo-jail`:** `whisper-base.en` runs at ~12× real time (~50 s for a 10-minute recording); `parakeet-tdt-0.6b-v2` runs at ~6.6× real time (~90 s for a 10-minute recording, 3.6% CER, zero 30 s-window drops).
- **GPU host (`--server-url`):** `whisper-medium.en` on Vulkan runs at ~13× real time (~46 s for 10 min) with native token timestamps; `cohere-transcribe-2.0-nano` via `crispasr` runs at ~27× real time (~22 s for 10 min) for plain-text transcription.

## 4. Failure Modes and Degenerate Inputs

| Condition | Behavior | Exit code |
| :--- | :--- | :--- |
| Missing/unreadable `<audio>` or non-WAV file | Error on `stderr`, nothing on `stdout` | `1` |
| Zero-length or pure-silence WAV | Succeeds with empty `text` and `words: []` (if `--word-timestamps`) | `0` |
| Model not installed locally | Error on `stderr` naming `mavor models pull <name>` | `78` (`EX_CONFIG`) |
| `--word-timestamps` without `--json` | Usage error on `stderr`, no model loaded | `1` |
| `--word-timestamps` with unsupported runtime (`crispasr`, `llama.cpp`) | Error on `stderr` naming the runtime and supported runtimes | `78` (`EX_CONFIG`) |
| Remote `--server-url` omits word timestamps when `--word-timestamps` is set | Error on `stderr` (no silent fallback to fake timestamps) | `1` |
| Incompatible flag/runtime (`--server-url` on `sherpa-onnx`, unreadable `--hotwords`) | Error on `stderr`, no model loaded | `78` (`EX_CONFIG`) |
| `SIGINT` / `SIGTERM` during decode | Cancels context, reaps any child process, deletes scratch dir, nothing on `stdout` | non-zero |
| Concurrent `mavor transcribe` runs on the same WAV | Isolated scratch dirs and ephemeral ports; no shared sidecar or hotwords contention | `0` |

## 5. Non-Goals

- **No dedicated GPU host HTTP daemon in `mavor`:** `--server-url` already reaches any host-forwarded `whisper-server` or OpenAI-compatible server without introducing a new long-lived service.
- **No `ffmpeg` container transcoding in v1:** WAV input only; callers transcode upstream if needed.
- **No stdin audio piping (`mavor transcribe -`) in v1:** WAV duration probing and chunk slicing require seekable files.
- **No take-scoring, pause-threshold editing, or speaker diarization:** `mavor` emits raw word timing and confidence; multi-take selection belongs in `explainers`.
- **No daemon, overlay, or history changes:** interactive dictation behavior is unchanged.

## 6. Alternatives Considered

| Alternative | Verdict |
| :--- | :--- |
| Dedicated GPU host HTTP endpoint as the primary interface ([`OQ-CLI1`](#decision-ledger) Option B) | **Rejected.** Couples `yolo-jail` batch runs to a running host service and forwarded port setup when CPU-only `parakeet-tdt-0.6b-v2` (~6.6× RT, 3.6% CER) already meets batch turnaround, and `--server-url` covers optional host GPU offloading via `mavor`'s existing `PlacementRemote`. |
| Route `mavor transcribe` through `mavor daemon` IPC | **Rejected.** Requires a running desktop daemon, Wayland/PipeWire setup, and contends with the single-utterance dictation FSM. |
| Change `speech.Transcriber.Transcribe` to return `(Result, error)` | **Rejected.** Forces every daemon caller, mock, and non-timestamp backend to carry word slices that only `mavor transcribe --word-timestamps` reads. |
| Synthesize uniform word timestamps when a backend omits them | **Rejected.** Violates no-silent-fallbacks and silently corrupts downstream audio cut points in `explainers`. |

## 7. Risks

| Risk | Mitigation |
| :--- | :--- |
| `sherpa-onnx` BPE/SentencePiece token boundaries vary across model families (leading space vs `▁` vs character-level) | Keep `AggregateTokensToWords` pure and table-tested against real token dumps from `parakeet-tdt-0.6b-v2`, `canary-1b`, and `whisper-base.en`. |
| `whisper-cli -ojf` JSON schema or `-sow` behavior shifts across `whisper.cpp` releases | Parse defensively in a dedicated pure parser with fixture tests from the packaged `whisper-cli`; fail loudly if expected token fields are missing. |
| 10–15 minute recordings hit high memory on full-attention `sherpa-onnx` offline models | Default `--chunking auto` segments at silence boundaries (`<= 28 s`) and shifts timestamps; `--chunking off` remains available for whole-file decoding. |
| Concurrent `mavor transcribe` runs clobber shared sidecars or daemon hotwords | Every invocation owns an isolated `os.MkdirTemp` directory for `-of` sidecars, chunk WAVs, and derived hotwords files, cleaned up on exit. |

## 8. What Done Looks Like

- Running `mavor transcribe <wav> --model parakeet-tdt-0.6b-v2 --json --word-timestamps` inside a headless `yolo-jail` (no `WAYLAND_DISPLAY`, no PipeWire, no running `mavor daemon`) exits `0` and prints one valid JSON object to `stdout` with monotonic `startSec <= endSec`, verbatim disfluencies, and `prob` in `[0, 1]`, leaving zero leftover files in the audio directory or runtime directory.
- Running the same command with `--model whisper-base.en --prompt "matt-craft, tillr, flapboard"` produces word timestamps and probabilities via `whisper-cli -ojf` and biases domain terms without writing `<wav>.json` beside `<audio>`.
- Running on a >60 s WAV segments across silence or overlap boundaries and emits continuous, globally offset word timestamps with no duplicated boundary words.
- Running with `--word-timestamps` on an unsupported runtime (`crispasr`, `llama.cpp`) or a remote `--server-url` that returns no word timings exits non-zero with an actionable message on `stderr` and empty `stdout`.

---

## Decision Ledger

*All rows below are designer decisions aligned with the `@explainers` request (`MAVOR-21-batch-word-timestamp-stt-for-explainers`) and `mavor`'s standing architecture; no owner ruling has been recorded yet, and the owner may overturn any row.*

| ID | Ruling / Decision | Date | Settled in | Built |
| :--- | :--- | :--- | :--- | :--- |
| OQ-CLI1 | Designer decision (aligned with `@explainers` `MAVOR-21`; owner may overturn): ship self-contained headless `mavor transcribe` (CPU-only in-jail via `sherpa-onnx` / `whisper.cpp`) as the primary interface, with optional `--server-url` mapping to existing `PlacementRemote` for host GPU offloading rather than standing up a dedicated GPU host HTTP daemon. | 2026-12-17 | [§1](#1-cli-contract), [§3](#3-runtime--audio-compatibility), [§6](#6-alternatives-considered) | No |
| D1 | Designer decision (owner may overturn): expose word timestamps through an optional `speech.WordTranscriber` interface beside `speech.Transcriber`, keeping daemon callers untouched and refusing `--word-timestamps` loudly (`EX_CONFIG` 78) on runtimes that cannot supply them. | 2026-12-17 | [§2](#2-pure-core-vs-effectful-shell-and-ownership), [§3](#3-runtime--audio-compatibility) | No |
| D2 | Designer decision (owner may overturn): require `--json` whenever `--word-timestamps` is set; omit `prob` when a backend provides no confidence scores and set `endSecInferred: true` when `endSec` is bounded without native durations (never fabricate values). | 2026-12-17 | [§1](#1-cli-contract), [§2](#2-pure-core-vs-effectful-shell-and-ownership) | No |
| D3 | Designer decision (owner may overturn): accept WAV input only in v1 (no `ffmpeg` dependency, no stdin `-`), and isolate all sidecars, chunk WAVs, and derived hotwords files inside a per-invocation temp directory cleaned up on exit. | 2026-12-17 | [§2](#2-pure-core-vs-effectful-shell-and-ownership), [§3](#3-runtime--audio-compatibility), [§5](#5-non-goals) | No |
