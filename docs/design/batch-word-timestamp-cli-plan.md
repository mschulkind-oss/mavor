---
status: accepted
stage: BUILT
planning-actions: none
depends-on:
  - batch-word-timestamp-cli.md
next: "None — all tasks (s1–s4) landed"
---

# Plan: Headless batch word-timestamp CLI (`mavor transcribe`)

**Status:** 2026-12-18. Built and landed (Tasks s1–s4).
**Design:** [`batch-word-timestamp-cli.md`](batch-word-timestamp-cli.md).

## Landing notes

- **Task s1–s3:** Landed `audio.InspectWAV`, pure word-timestamp core (`internal/speech/words.go`), `WordTranscriber` adapters (`WhisperCli`, `ServerTranscriber`, `SherpaTranscriber`, `ChunkingTranscriber`), `speech.FactoryForWithOptions`, and headless `mavor transcribe <audio> [flags]` (`cmd/mavor/transcribe_cmd.go`, commit `6b57db2`).
- **Task s4:** Updated `docs/reference/repository-and-cli.md`, `docs/reference/how-mavor-works.md`, `docs/design/batch-word-timestamp-cli.md`, and this plan to `stage: BUILT`.

**Precedence:**
1. The design doc wins on behavior. If this plan implies different behavior, the plan is wrong.
2. The tree wins on fact — cosmetic drift only (moved line, renamed helper with the same role). Follow the tree and note it in the report and commit.
3. This plan is advice and is the first thing to be wrong. Never twist code to match the plan.

**Stop and report (do not commit)** when any non-cosmetic assumption breaks: a predicted red test does not fail as expected, a named file is dirty with unrelated work, a named symbol is gone, the fix requires files outside the task's fence, or an unrelated gate fails outside the task's scope.

## Map

| Path | Change |
| :--- | :--- |
| `internal/audio/wavheader.go` | Add `WAVInfo` and `InspectWAV(path string) (WAVInfo, error)` parsing `fmt ` + `data` chunks for exact duration and format metadata |
| `internal/audio/wavheader_test.go` | Add unit tests for `InspectWAV` across PCM/float bit depths, sample rates, channel counts, `LIST`/`INFO` chunks, zero-length `data`, and non-WAV inputs |
| `internal/speech/words.go` | **new** — `Word`, `Result`, `WordChunk`, `WordTranscriber`, `TranscribeRequest`, `ResolveTranscribeConfig`, `CapPromptString`, `AggregateSherpaTokensToWords`, `ParseWhisperFullJSON`, `ParseServerVerboseJSON`, `StitchWordChunks` |
| `internal/speech/words_test.go` | **new** — table tests for request resolution/validation, token aggregation, Whisper/server JSON parsing, and overlap/silence word stitching |
| `internal/speech/speech.go` | Add `ScratchDir` and `WordBuild` fields on `WhisperCli`, `WordCommandWithOpts`, and `(*WhisperCli).TranscribeWords` |
| `internal/speech/server.go` | Add `(*ServerTranscriber).TranscribeWords` posting `response_format=verbose_json` + `timestamp_granularities[]=word` |
| `internal/speech/sherpa.go` | Add `SherpaTokenResult`, `SherpaWordRecognizer`, `(*SherpaTranscriber).TranscribeWords` (including in-memory silence/overlap chunking for `[]float32`), and mock support on `MockSherpaRecognizer` |
| `internal/speech/sherpa_cgo.go` | Implement `DecodeAudioWords` on `cgoOfflineRecognizer` and `cgoOnlineRecognizer` |
| `internal/speech/chunking.go` | Add `ScratchDir` on `ChunkingTranscriber` and implement `(*ChunkingTranscriber).TranscribeWords` |
| `internal/speech/factory.go` | Add `FactoryOptions` and `FactoryForWithOptions` wiring `PromptOverride` and `ScratchDir` without changing `FactoryFor` |
| `internal/speech/words_adapters_test.go` | **new** — unit tests for `WhisperCli`, `ServerTranscriber`, `SherpaTranscriber`, and `ChunkingTranscriber` `TranscribeWords` |
| `cmd/mavor/transcribe_cmd.go` | **new** — headless `mavor transcribe <audio> [flags]` command, signal cleanup, isolated scratch dir, and single `stdout` writer |
| `cmd/mavor/transcribe_cmd_test.go` | **new** — CLI unit tests for flags, JSON schema, exit codes (`0`, `1`, `78`), `stderr`/`stdout` isolation, scratch cleanup, and concurrent runs |
| `cmd/mavor/root.go` | Register `newTranscribeCmd()` in `groupCore`; handle typed `cliExitError` before `daemon.IsPermanentStartupError` in `exitCodeForError` |
| `cmd/mavor/cli_test.go` | Add `"transcribe"` to `TestRootHelpListsEveryCommand` and flag help assertions |
| `docs/reference/repository-and-cli.md` | Document `mavor transcribe <audio> [flags]` in `## CLI commands` |
| `docs/reference/how-mavor-works.md` | Document `speech.WordTranscriber` beside `speech.Transcriber` and note standalone headless `mavor transcribe` |
| `docs/design/batch-word-timestamp-cli.md` | Mark Decision Ledger `Built` as `Yes` and stage as `BUILT` after landing |
| `docs/design/batch-word-timestamp-cli-plan.md` | Stamp `stage: BUILT` at landing |

## Reuse

- `config.Load("")` (`internal/config/config.go:702`) already falls back to `config.Default()` + `Resolve()` when `config.toml` is absent (`LoadFile` at `internal/config/config.go:658-660`). Reuse it directly; do not re-implement missing-config fallback.
- `models.Select` (`internal/models/runtime.go:89`) and `speech.Resolve` (`internal/speech/factory.go:44`) already validate model/placement/server combinations and return actionable `mavor models pull <name>` errors when models are missing.
- `speech.StripNonSpeech` (`internal/speech/nonspeech.go:41`) and `nonSpeechSpan` (`internal/speech/nonspeech.go:18`) already define the exact `[...]`, `(...)`, `*...*` annotation rule. Reuse `StripNonSpeech` for plain-text output and `nonSpeechSpan` for filtering Whisper annotation tokens.
- `speech.ReadWAVAudio` (`internal/speech/sherpa.go:1148`) already parses 16/24/32-bit PCM and 32-bit IEEE float WAVs and downmixes multi-channel to mono `[]float32`.
- `speech.HotwordsPath` (`internal/speech/vocabulary.go:153`) derives the hotwords file path from `filepath.Dir(cfg.Paths.Socket)`. Setting `cfg.Paths.Socket = filepath.Join(scratchDir, "mavor.sock")` isolates derived hotwords inside the invocation's temp dir with zero changes to `vocabulary.go`.
- `speech.StitchOverlappingTexts` and `cleanWordToken` (`internal/speech/chunking.go:38-122`) define the normalized suffix/prefix matching window (`maxK <= 25`, `maxStart2 <= 12`, minimum 2-word match). Mirror this normalization in `StitchWordChunks`.
- `execCLI` (`cmd/mavor/cli_test.go:13`) runs the full Cobra tree with fresh flag state per test. Mirror `cmd/mavor/paths_cmd.go` for `cmd.OutOrStdout()` / `json.NewEncoder` structure.
- `sherpa_onnx.OfflineRecognizerResult` (`Tokens`, `Timestamps`, `Durations`, `YsLogProbs`) and `sherpa_onnx.OnlineRecognizerResult` (`Tokens`, `Timestamps`) are already exposed by `github.com/k2-fsa/sherpa-onnx-go/v2` (`v2.0.3` in `go.mod`).

## Traps

- **Missing `<audio>` exits `78` instead of `1` if it wraps `os.ErrNotExist`.** `exitCodeForError` (`cmd/mavor/root.go:95`) delegates to `daemon.IsPermanentStartupError` (`internal/daemon/daemon.go:706`), which treats any `os.ErrNotExist` as `exitConfig` (`78`). **Constraint:** check a typed `cliExitError{code int, err error}` first in `exitCodeForError` so missing `<audio>` exits `1` while missing models, unsupported runtimes, and unreadable `--hotwords` exit `78`.
- **`audio.AudioDuration`, `audio.SliceWAV`, and `audio.FindSilenceSplitPoints` hardcode 16 kHz mono 16-bit PCM** (`internal/audio/slice.go:36,88-93,144`). Calling them on a 44.1 kHz stereo or 24-bit WAV produces wrong durations and corrupt slices. **Constraint:** use `audio.InspectWAV` for true `durationSec` and Whisper format validation, and chunk `SherpaTranscriber` in memory over `(sampleRate, samples []float32)` from `ReadWAVAudio` instead of calling `audio.SliceWAV`.
- **`FactoryFor` does not wrap `sherpa-onnx` in `ChunkingTranscriber`** (`internal/speech/factory.go:349-350`). Handling `--chunking` for `sherpa-onnx` inside `SherpaTranscriber` (silence-split in `auto`/`vad`, sliding-window in `overlap`, single-pass in `off`) satisfies §3 without altering daemon behavior.
- **`CapPhrasesForPrompt` treats each phrase as indivisible** (`internal/speech/vocabulary.go:113`). Passing a single long `--prompt` string as `[]string{prompt}` drops the entire prompt if it exceeds 224 estimated tokens. **Constraint:** add `CapPromptString` that truncates raw `--prompt` text at a word boundary to `WhisperPromptTokenCap` tokens and warns via `logger.Warn`.
- **`ChunkingTranscriber.transcribeSlices` writes to `config.SelectScratchDir`** (`internal/speech/chunking.go:271`), which is shared across invocations. **Constraint:** honor `ChunkingTranscriber.ScratchDir` when set so `mavor transcribe` keeps all chunk WAVs inside its per-invocation `os.MkdirTemp` directory.
- **`whisper-cli` packaged here supports `-ojf`, `-sow`, `-np`, `-of <prefix>`** (verified via `whisper-cli --help` at `55e0a60`). Omit `-nt` when requesting word timestamps; `-of <scratchDir>/out` writes `<scratchDir>/out.json`, leaving `<audio>`'s directory untouched.
- **No `stdout` pollution.** Any `slog.Logger` constructed by `mavor transcribe` must write to `cmd.ErrOrStderr()` (or `os.Stderr`), never `os.Stdout`.

## Tasks

### Task s1: WAV inspection and pure word-timestamp core

- **After:** none
- **Seat:** build
- **Waits on questions:** none
- **Criteria:**
  - **c1:** `audio.InspectWAV` returns accurate `SampleRate`, `Channels`, `BitsPerSample`, `AudioFormat`, `DataBytes`, and `Duration` for 16/24/32-bit PCM and 32-bit IEEE float WAVs (mono and multi-channel, with or without `LIST`/`INFO` chunks, and zero-length `data` returning `Duration == 0`), and rejects non-WAV inputs.
  - **c2:** `speech.Word`, `speech.Result`, and `speech.WordTranscriber` match the design's JSON/field semantics (`text`, `startSec`, `endSec`, `endSecInferred` omitempty, `prob` `*float64` omitempty).
  - **c3:** `speech.ResolveTranscribeConfig` validates flag combinations (`--word-timestamps` requires `--json`, `--chunking` in `{auto,vad,overlap,off}`, `--server-url` rejected on `sherpa-onnx`, explicit `--hotwords` rejected on non-sherpa, explicit `--prompt` rejected on `sherpa-onnx`).
  - **c4:** `speech.AggregateSherpaTokensToWords`, `speech.ParseWhisperFullJSON`, `speech.ParseServerVerboseJSON`, and `speech.StitchWordChunks` pass table tests covering verbatim disfluencies, non-speech stripping, inferred `endSec`, omitted `prob`, overlap midpoint stitching, and monotonic clamping (`0 <= startSec <= endSec <= durationSec`).
- **Settled (do not re-open):**
  - JSON word fields: `text`, `startSec`, `endSec`, `endSecInferred` (`bool`, `omitempty`), `prob` (`*float64`, `omitempty`, omitted when backend lacks probabilities — never fabricated as `0` or `1`).
  - `sherpa-onnx` token aggregation: start new word on SentencePiece `▁` (`\u2581`) or leading ASCII space; `endSec` is last token's `timestamp + duration` when `Durations` is populated, else next word's `startSec` (capped at `durationSec`) with `EndSecInferred = true`; `prob` is `exp(mean(YsLogProbs))` clamped to `[0.0, 1.0]` when `YsLogProbs` is present, else `nil`.
  - `whisper.cpp` token aggregation: skip `[_BEG_]`, `[_TT_*]`, `<|...|>`; drop `[BLANK_AUDIO]`, `(music)`, `*coughs*`; group leading-space subwords; convert ms `from`/`to` to seconds; geometric mean `exp(mean(ln(max(p, 1e-12))))`.
  - `StitchWordChunks`: shift by chunk `StartSec`; concatenate silence-split chunks; for overlapping chunks align longest matching normalized suffix/prefix, keep left words up to overlap midpoint and right words after, clamp monotonic `0 <= startSec <= endSec <= durationSec`.
- **Preconditions:** clean worktree on `44e7e39`; stop and report on non-cosmetic drift.
- **Tests first:** add `TestInspectWAV` in `internal/audio/wavheader_test.go` and `internal/speech/words_test.go`:

```go
// internal/speech/words_test.go (red test excerpt)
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
}
```

  Run `go test ./internal/audio ./internal/speech -run 'TestInspectWAV|TestAggregateSherpaTokensToWords'` (red: undefined symbols).
- **Change:**
  - `internal/audio/wavheader.go`: add `WAVInfo` struct (`AudioFormat uint16`, `Channels uint16`, `SampleRate uint32`, `BitsPerSample uint16`, `DataOffset int64`, `DataBytes int64`, `Duration time.Duration`) and `InspectWAV(path string) (WAVInfo, error)`. Reuse chunk-walking pattern from `WAVDataOffset` (`~line 34`); handle zero-length `data` chunk as `Duration: 0`.
  - `internal/speech/words.go` (new): declare `Word`, `Result`, `WordChunk`, `WordTranscriber`, `TranscribeRequest`, `ResolveTranscribeConfig`, `CapPromptString`, `AggregateSherpaTokensToWords`, `ParseWhisperFullJSON`, `ParseServerVerboseJSON`, `StitchWordChunks`. Keep all functions pure (zero I/O).
- **Gates:** `go test ./internal/audio/... ./internal/speech/...`
- **Fences:** only `internal/audio/wavheader*.go` and `internal/speech/words*.go`; do not touch `internal/daemon`, `cmd/mavor`, or existing adapter files (tier-3).
- **Commit message:** `feat(speech): add WAV inspection and pure word-timestamp core`
- **Report:** red test output, green gate output, and any tree drift.

### Task s2: WordTranscriber adapters for Whisper, Server, Sherpa, and Chunking

- **After:** s1
- **Seat:** build
- **Waits on questions:** none
- **Criteria:**
  - **c1:** `WhisperCli`, `ServerTranscriber`, `SherpaTranscriber`, and `ChunkingTranscriber` all satisfy `speech.WordTranscriber`.
  - **c2:** `WhisperCli.TranscribeWords` runs `-ojf -sow -np -of <scratchDir>/out` (without `-nt`), validates 16 kHz mono 16-bit PCM WAVs loudly before exec, leaves zero files in `<audio>`'s directory, and cleans up its per-call temp dir.
  - **c3:** `ServerTranscriber.TranscribeWords` sends `response_format=verbose_json` and `timestamp_granularities[]=word`, parses via `ParseServerVerboseJSON`, and fails loudly if the server omits word/token timings.
  - **c4:** `SherpaTranscriber.TranscribeWords` extracts `Tokens`, `Timestamps`, `Durations`, `YsLogProbs` from `OfflineRecognizerResult` and `Tokens`, `Timestamps` from `OnlineRecognizerResult`, handles zero-length audio as empty `Result{Words: []Word{}}`, and chunks in-memory `[]float32` samples across silence boundaries when `Chunking` is `auto`/`vad` (or overlap when `overlap`, single-pass when `off`).
  - **c5:** `ChunkingTranscriber.TranscribeWords` writes slice WAVs under `ScratchDir` (cleaned up on exit) and merges chunk `Result`s via `StitchWordChunks`.
  - **c6:** `FactoryForWithOptions` wires `PromptOverride` and `ScratchDir` while keeping `FactoryFor` unchanged for daemon callers.
- **Settled (do not re-open):**
  - `whisper-cli` invocation for words: `-ojf -sow -np -of <scratch>/out` (no `-nt`).
  - Non-(16 kHz mono 16-bit PCM) WAVs passed to `whisper.cpp` fail loudly naming `16 kHz mono 16-bit PCM WAV` (no `ffmpeg`).
  - Remote `--server-url` omitting word timings under `--word-timestamps` returns an error (no fabricated timestamps).
  - Daemon `speech.Transcriber` callers remain untouched.
- **Preconditions:** Task `s1` landed; `go test ./internal/speech/...` green. Stop and report on non-cosmetic drift.
- **Tests first:** add `internal/speech/words_adapters_test.go` asserting interface satisfaction and adapter behavior (fake `WordBuild` writing `-of` JSON, `httptest.Server` returning `verbose_json` vs plain-text error, `MockSherpaRecognizer` with token results + >30 s multi-chunk silence slicing, and `ChunkingTranscriber` overlap word stitching inside a private `t.TempDir()`):

```go
// internal/speech/words_adapters_test.go (red test excerpt)
func TestAdaptersImplementWordTranscriber(t *testing.T) {
	var _ WordTranscriber = (*WhisperCli)(nil)
	var _ WordTranscriber = (*ServerTranscriber)(nil)
	var _ WordTranscriber = (*SherpaTranscriber)(nil)
	var _ WordTranscriber = (*ChunkingTranscriber)(nil)
}
```

  Run `go test ./internal/speech -run TestAdaptersImplementWordTranscriber` (red: missing `TranscribeWords` methods).
- **Change:**
  - `internal/speech/speech.go`: add `ScratchDir string` and `WordBuild func(ctx context.Context, model, wavPath, outPrefix string) *exec.Cmd` on `WhisperCli` (`~line 85`); add `WordCommandWithOpts` alongside `DefaultCommandWithOpts` (`~line 67`); add `(*WhisperCli).TranscribeWords`.
  - `internal/speech/server.go`: generalize `runSupervisedWithGPUFallback` (generic `[T any]` or helper) so both `Transcribe` and `TranscribeWords` share GPU fallback; add `(*ServerTranscriber).TranscribeWords` sending `response_format=verbose_json` and `timestamp_granularities[]=word`.
  - `internal/speech/sherpa.go` & `internal/speech/sherpa_cgo.go`: add `SherpaTokenResult` and optional `SherpaWordRecognizer` interface (`DecodeAudioWords`); implement on `cgoOfflineRecognizer` (`~line 38`), `cgoOnlineRecognizer` (`~line 134`), and `MockSherpaRecognizer` (`~line 1317`); add `Chunking string` on `SherpaTranscriber` and implement `(*SherpaTranscriber).TranscribeWords` with in-memory float32 silence/overlap segmentation (advice: reuse 30 ms frame RMS logic from `internal/audio/slice.go:158-243` on `samples` at `sampleRate` so any WAV format `ReadWAVAudio` accepts chunks cleanly without temp files).
  - `internal/speech/chunking.go`: add `ScratchDir string` on `ChunkingTranscriber` (`~line 126`) and use it in `transcribeSlices` (`~line 271`) when non-empty; implement `(*ChunkingTranscriber).TranscribeWords`.
  - `internal/speech/factory.go`: add `FactoryOptions{PromptOverride string, ScratchDir string, Chunking string}` and `FactoryForWithOptions` (`~line 199`); have `FactoryFor` delegate to it with zero `FactoryOptions`.
- **Gates:** `go test ./internal/speech/...` and `just lint-tagged`
- **Fences:** only `internal/speech/*.go`; do not touch `internal/daemon/` or `cmd/mavor/` (tier-3).
- **Commit message:** `feat(speech): implement WordTranscriber across whisper, server, sherpa, and chunking`
- **Report:** red test output, green gate output, and any tree drift.

### Task s3: Headless `mavor transcribe` CLI and exit-code wiring

- **After:** s2
- **Seat:** build
- **Waits on questions:** none
- **Criteria:**
  - **c1:** `mavor transcribe <audio> [flags]` parses all flags from §1 (`--model`, `--json`, `--word-timestamps`, `--prompt`, `--hotwords`, `--server-url`, `--no-gpu`, `--threads`, `--chunking`) and rejects zero or >1 positional args with exit `1`.
  - **c2:** Never connects to daemon socket, never initializes Wayland/PipeWire/overlay/ducking, and never writes `mavor history`.
  - **c3:** Exit codes match §4: `0` on success (including zero-length/silent WAV with `words: []`); `1` on missing/unreadable `<audio>`, non-WAV, `--word-timestamps` without `--json`, or remote server omitting word timings; `78` (`EX_CONFIG`) on uninstalled model, `--word-timestamps` on `crispasr`/`llama.cpp`, unreadable `--hotwords`, or incompatible flag/runtime (`--server-url` on `sherpa-onnx`).
  - **c4:** `stdout` has one writer (only on success); all logs and warnings go strictly to `stderr`.
  - **c5:** Each invocation owns an isolated `os.MkdirTemp` directory cleaned up on exit (and on `SIGINT`/`SIGTERM`), with `cfg.Paths.Socket` pointed inside it so derived hotwords never collide with the daemon or concurrent runs.
- **Settled (do not re-open):**
  - Exact JSON keys: `text`, `model`, `runtime`, `placement`, `durationSec`, and `words` (present iff `--word-timestamps` is set; `[]` on silent/empty audio, never `null`).
  - Plain text applies `speech.StripNonSpeech` and ends with `\n`; JSON ends with `\n`.
  - Stdin (`-`) and non-WAV containers are rejected with actionable errors.
  - `--word-timestamps` without `--json` fails before loading any model.
- **Preconditions:** Task `s2` landed; `go test ./cmd/mavor/... ./internal/speech/...` green. Stop and report on non-cosmetic drift.
- **Tests first:** add `cmd/mavor/transcribe_cmd_test.go` and update `cmd/mavor/cli_test.go`:

```go
// cmd/mavor/transcribe_cmd_test.go (red test excerpt)
func TestTranscribeCLI_FlagValidationAndExitCodes(t *testing.T) {
	// --word-timestamps without --json fails with exit 1 before loading any model
	_, err := execCLI(t, "transcribe", "any.wav", "--word-timestamps")
	if err == nil || exitCodeForError(err) != 1 {
		t.Fatalf("want exit 1, got err=%v code=%d", err, exitCodeForError(err))
	}
	// missing audio file must exit 1, NOT 78 (EX_CONFIG)
	_, err = execCLI(t, "transcribe", filepath.Join(t.TempDir(), "missing.wav"))
	if err == nil || exitCodeForError(err) != 1 {
		t.Fatalf("missing wav: want exit 1, got err=%v code=%d", err, exitCodeForError(err))
	}
}
```

  Run `go test ./cmd/mavor -run TestTranscribeCLI_FlagValidationAndExitCodes` (red: unknown command `"transcribe"`).
- **Change:**
  - `cmd/mavor/root.go`: register `newTranscribeCmd()` in `groupCore` (`~line 59`); add `type cliExitError struct { code int; err error }` (implementing `Error()` and `Unwrap()`) and check `errors.As(err, &ce)` first in `exitCodeForError` (`~line 95`).
  - `cmd/mavor/transcribe_cmd.go` (new):
    - `newTranscribeCmd() *cobra.Command` with exact flags and injectable factory seam (advice: package-level `var newTranscribeRunner` or unexported helper accepting `factory` so unit tests run with fake `WordTranscriber` without loading real models).
    - Flow: validate args & flags via `speech.ResolveTranscribeConfig` -> validate `<audio>` exists and is valid WAV via `audio.InspectWAV` (exit `1` on failure) -> check `--hotwords` readability if set (exit `78` on failure) -> `speech.Resolve(cfg)` (exit `78` on missing model / incompatible selection) -> refuse `crispasr`/`llama.cpp` when `--word-timestamps` is set (exit `78` naming `whisper.cpp` and `sherpa-onnx`) -> short-circuit zero-length WAV (`info.DataBytes == 0`) with empty `text` and `words: []` -> create `os.MkdirTemp("", "mavor-transcribe-*")` with `defer os.RemoveAll` -> set `cfg.Paths.Socket = filepath.Join(scratchDir, "mavor.sock")` -> build transcriber via `speech.FactoryForWithOptions` with `defer closeIfCloser` -> run under `signal.NotifyContext` -> write single `stdout` payload on success.
  - `cmd/mavor/cli_test.go`: add `"transcribe"` to `TestRootHelpListsEveryCommand` (`~line 90`) and assert `transcribe --help` lists all flags.
- **Gates:** `just check`
- **Fences:** only `cmd/mavor/transcribe_cmd*.go`, `cmd/mavor/root.go`, `cmd/mavor/cli_test.go`; do not touch `internal/daemon/`, `internal/history/`, `internal/overlay/`, or `internal/output/` (tier-3).
- **Commit message:** `feat(cli): add headless mavor transcribe command with word timestamps`
- **Report:** red test output, green `just check` output, and any tree drift.

### Task s4: Reference docs and design ledger update

- **After:** s3
- **Seat:** docs
- **Waits on questions:** none
- **Criteria:**
  - **c1:** `docs/reference/repository-and-cli.md` lists `mavor transcribe <audio> [flags]` in `## CLI commands`.
  - **c2:** `docs/reference/how-mavor-works.md` documents `speech.WordTranscriber` beside `speech.Transcriber` / `speech.StreamTranscriber` and notes `mavor transcribe` bypasses the daemon.
  - **c3:** `docs/design/batch-word-timestamp-cli.md` marks all Decision Ledger rows `Built: Yes` and updates `stage: BUILT`.
  - **c4:** `docs/design/batch-word-timestamp-cli-plan.md` updates `stage: BUILT` and records any landing notes.
- **Settled (do not re-open):** CLI flags, JSON schema, and runtime matrix from [`batch-word-timestamp-cli.md`](batch-word-timestamp-cli.md).
- **Preconditions:** Task `s3` landed and `just check` green.
- **Change:**
  - `docs/reference/repository-and-cli.md` (`~line 103`): add `mavor transcribe` row.
  - `docs/reference/how-mavor-works.md` (`~line 50` and `~line 433-440`): add `WordTranscriber` to the package map and speech interfaces table.
  - `docs/design/batch-word-timestamp-cli.md`: update frontmatter `stage: BUILT` and Decision Ledger `Built` column to `Yes`.
  - `docs/design/batch-word-timestamp-cli-plan.md`: update frontmatter `stage: BUILT`.
- **Gates:** `just check` and `just done`
- **Fences:** docs only (`docs/reference/repository-and-cli.md`, `docs/reference/how-mavor-works.md`, `docs/design/batch-word-timestamp-cli*.md`) (tier-3).
- **Commit message:** `docs: document mavor transcribe CLI and WordTranscriber`
- **Report:** list of updated docs and `just done` output.

## Ships with

- **Unit tests:**
  - `internal/audio/wavheader_test.go`: 16/24/32-bit PCM, 32-bit float, mono/stereo, `LIST`/`INFO` header, zero-length `data`, non-WAV rejection.
  - `internal/speech/words_test.go`: flag precedence/rejection matrix, `CapPromptString` truncation warning, `AggregateSherpaTokensToWords` (TDT with durations/probs, streaming without durations/probs, empty tokens, leading-space vs `▁`), `ParseWhisperFullJSON` (control token skipping, `[BLANK_AUDIO]`/`(music)`/`*coughs*` dropping, subword grouping, geometric-mean probability), `ParseServerVerboseJSON` (OpenAI `words[]`, `segments[].tokens[]`, refusal when timings absent), `StitchWordChunks` (silence concatenation, overlap deduplication, monotonic timestamp clamping).
  - `internal/speech/words_adapters_test.go`: `WhisperCli` `-ojf -sow -np -of` argv & temp cleanup & non-16kHz rejection; `ServerTranscriber` `verbose_json` request & missing-timings refusal; `SherpaTranscriber` offline/online token extraction & >28 s float32 chunking; `ChunkingTranscriber` private `ScratchDir` cleanup & global word offsets.
  - `cmd/mavor/transcribe_cmd_test.go`: plain text vs `--json` vs `--json --word-timestamps`, `words: []` on silence/zero-length, exit codes `0`/`1`/`78`, `stderr`-only logging, scratch dir removal, concurrent invocations on the same WAV, and zero daemon/history/Wayland touch.
- **E2E verification (manual or `-tags=e2e` when models are cached):** run `mavor transcribe test/fixtures/real_speech.wav --model parakeet-tdt-0.6b-v2 --json --word-timestamps`, `mavor transcribe test/fixtures/real_speech.wav --model whisper-base.en --json --word-timestamps --prompt "matt-craft, tillr"`, and `mavor transcribe test/fixtures/llm_prompt_68s.wav --model whisper-base.en --json --word-timestamps` with `WAYLAND_DISPLAY` unset.
- **Existing tests updated:** `cmd/mavor/cli_test.go:TestRootHelpListsEveryCommand` gains `"transcribe"`.
- **Docs:** `docs/reference/repository-and-cli.md`, `docs/reference/how-mavor-works.md`, `docs/design/batch-word-timestamp-cli.md`.
- **Surfaces:** `mavor --help`, `mavor transcribe --help`, `mavor __schema` (auto-discovers `transcribe` via `root.Commands()`).
- **Cheap and the implementer's:** internal JSON struct names for `whisper-cli -ojf` / `verbose_json` decoding, temp-dir naming prefix, and whether `SherpaTranscriber`'s float32 silence splitter lives in `internal/audio` or `internal/speech`.
- **Stop and ask:** if `whisper-cli` in the container changes its `-ojf` token schema, or if `crispasr`/`llama.cpp` word-timestamp support is requested in v1 (explicitly refused in D1).

## Don't

- Don't modify `speech.Transcriber.Transcribe` or any `internal/daemon/` caller — D1 keeps `WordTranscriber` optional beside `Transcriber`.
- Don't synthesize uniform word timestamps when a backend or remote server omits them — D2 and §6 forbid fake timings.
- Don't add `ffmpeg` transcoding or stdin (`-`) piping — D3 and §5 exclude both from v1.
- Don't write `<audio>.json` beside `<audio>` or touch `speech.HotwordsPath` beside the daemon socket — §2 requires per-invocation `os.MkdirTemp` ownership.
- Don't append `mavor transcribe` outputs to `mavor history` — §1 and §2 forbid it.
