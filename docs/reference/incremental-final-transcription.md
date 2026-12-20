---
title: "Incremental final transcription"
status: accepted
stage: CURRENT
verified: 2026-12-19
verified_commit: "f0a1c94 + bounded final-tail replacement"
covers:
  - internal/models/final.go
  - internal/speech/final_session.go
  - internal/daemon/final_cycle.go
  - internal/speech/factory.go
  - internal/speech/companion.go
  - cmd/mavor/models_cmd.go
tags: [speech, daemon, streaming, segments, reference]
summary: "As-built reference for authoritative incremental final recognition during capture: mode resolution, single-reader lifecycle, SHA-256 WAV reconciliation, bounded backlog and segment cuts, preview ownership, and safe full-WAV replay."
---

# Incremental final transcription

**Status:** Verified 2026-12-19 against `f0a1c94` plus the bounded final-tail
replacement repair. MEASURED: replacement and failure-path regression tests,
with real-model context comparisons in the
[tail-context experiment](../reports/tail-context-experiment.md). The repaired
daemon's end-to-end GPU release latency remains unmeasured. Earlier paced
real-model runs are recorded in
[`incremental-final-prototype.md`](../reports/incremental-final-prototype.md)
and [`incremental-final-transcription-qa.md`](../qa/incremental-final-transcription-qa.md).

Incremental final transcription lets `mavor` run the main speech recognizer
during audio capture so release-to-output latency only waits for the remaining
audio tail, while still emitting text strictly after key release. A **final
session** *(coined here)* is the cycle-owned main recognizer work whose finished
result alone may enter history and output — not the preview recognizer, and not
a provisional overlay string. On any live read, coverage, overload, or decode
failure, the session abandons partial live work and replays the retained
original WAV once through the same main model.

| Component | Lives in | Key symbols |
| :--- | :--- | :--- |
| Mode enum, capability derivation, selection validation | `internal/models` | `FinalMode`, `FinalCapabilities`, `ParseFinalMode`, `ResolveFinalMode`, `ValidateFinalSelection` |
| Bounded live session, segmenter, reconciliation, replay | `internal/speech` | `FinalSession`, `NewFinalSession`, `FinalSessionOptions`, `FinalResult`, `FinalStats`, `StreamAborter` |
| Startup layout validation and preview plan | `internal/speech` | `Resolve`, `DetectSherpaModel`, `ResolvePreview` |
| Daemon cycle wiring, single reader, stacking gate | `internal/daemon` | `Daemon.startFinalCycle`, `stopFinalPump`, `cancelFinalCycle`, `stackingAllowed` |
| Configuration key and defaults | `internal/config` | `Advanced.FinalMode`, `Default` |
| Catalog capability and selection views | `cmd/mavor` | `listCatalog`, `listCatalogVerbose`, `listCatalogJSON`, `checkRuntime` |

**Reads with:** [`how-mavor-works.md`](how-mavor-works.md) (overall daemon
architecture and state machine), [`../choosing-a-model.md`](../choosing-a-model.md)
(catalog guide), and
[`../research/incremental-final-transcription.md`](../research/incremental-final-transcription.md)
(pre-implementation source analysis).

---

## Invariants and ownership

**I1. Authoritative main ownership.** Only `FinalSession.Finish` produces the
main transcript that enters history and output. Provisional preview callbacks
never emit. A successful live session returns its finalized text and does not
invoke full `Transcribe(WAV)`; an empty successful result is a no-op, not a
replay trigger.

**I2. One reader per live cycle.** In live-final modes, a single pump goroutine
reads 16 kHz mono signed 16-bit little-endian PCM from `audio.ChunkReader`,
feeds `FinalSession.Feed`, and separately offers copies to a distinct companion
backup when configured. Preview and final recognition never compete on the
recorder's offset.

**I3. Complete, hash-verified coverage.** Every byte fed during capture is
counted and hashed with SHA-256. At release, `Finish` verifies that the live
bytes are an exact, even-length prefix of the flushed WAV's `data` chunk before
feeding any unread tail. Any mismatch or read error invalidates live coverage
and forces complete-WAV replay.

**I4. Same-model replay, no quality fallback.** Live failure never switches
models, engines, or quality tiers. Replay runs a single `Transcribe(ctx, wav)`
on the same selected main model, except when a supervised local GPU-enabled
segment decode fails with a terminal GPU request error (`speech.IsGPURequestFailure`),
which surfaces directly so the daemon's qualified companion-backup path can run
without repeating the failing GPU call.

**I5. Complete coverage with a replaceable last segment.** During capture,
adjacent cuts partition the captured sample stream. At release, a short nonempty
remainder is recognized together with the complete previous segment, replacing
that segment's provisional text. Earlier text stays unchanged; the old and
replacement results are never both included. Longer remainders are recognized
separately, and no remainder is rejected by volume. `LiveSamples` counts unique
successfully processed samples; `ReprocessedSamples` counts previous context in
successful replacements. `Segments` counts the resulting segments and
`TailReplacements` counts successful replacements. `FinalSession` never matches
boundary words to deduplicate text, preserving intentional repetition even when
recognition changes between passes.

**I6. No stacking in live-final modes.** Live-final modes hold the single main
recognizer across the entire capture. While any earlier cycle is still pending
in `state.Machine`, `Daemon.startRecording` refuses a new recording
(`stackingAllowed` is false). Stacked dictations apply only in `after-stop`
mode.

**I7. Joined resource lifetimes.** Cancellation (`FinalSession.Cancel`) marks
the session abandoned, cancels both lifetime and worker contexts, joins the
decode worker goroutine, and calls `StreamAborter.AbortStream` before returning.
No detached native decode survives cycle cleanup or overlaps the next cycle.

---

## Modes and eligibility

Two distinct capabilities govern incremental work:

- **Native streaming** — an acoustic recognizer that intrinsically consumes
  audio incrementally through `StreamTranscriber` (`StartStream` / `FeedChunk` /
  `StopStream`) and supports `StreamAborter`. Not an offline model sliced by
  `mavor`.
- **Segment processing** — `mavor` slicing an ongoing recording at silence
  boundaries and transcribing each completed portion with an offline recognizer.
  Does not turn an offline model into a native streaming recognizer.

`advanced.final_mode` accepts four exact values (`models.ParseFinalMode`):

| Value | Behavior |
| :--- | :--- |
| `auto` *(default, including unset/empty)* | Resolves via `models.ResolveFinalMode` to `streaming` for native streaming catalog models, `segments` for offline catalog models on supported engines, and `after-stop` for unknown or custom paths. |
| `after-stop` | Full WAV transcription after capture stops (`Transcribe(ctx, wav)`). |
| `streaming` | Main native stream fed during capture and finalized via `StopStream` after release. |
| `segments` | Offline model transcribes completed silence-bounded portions during capture; ordered segment texts join with spaces after release. |

Unknown values fail configuration loading. Unsupported model-and-mode pairs fail
daemon startup with the model's supported choices (`models.ValidateFinalSelection`).

Catalog capability derivation (`models.KnownModel.FinalCapabilities`) separates
intrinsic `NativeStreaming` (`m.Streaming`) from mavor's live-final eligibility:

- `StreamingFinal` holds for catalog `sherpa` and `crisp` models marked
  `Streaming`.
- `IncrementalSegments` holds for non-streaming catalog models on `whisper`,
  `sherpa`, `crisp`, and `llama`.
- Custom or unknown model paths never guess catalog identity; they are valid
  only in `auto` (resolving to `after-stop`) and `after-stop`.

Placement (`in-process`, `local-server`, `subprocess`, `remote`) cannot broaden
eligibility. At startup, `speech.Resolve` also inspects on-disk Sherpa layouts
with `speech.DetectSherpaModel` when `final_mode` is explicitly set, rejecting
conflicts between the requested mode and the loaded model layout. At session
construction, `speech.NewFinalSession` verifies that `streaming` has a
`StreamTranscriber`, a `StreamAborter`, and (for Sherpa) an online recognizer,
and that `segments` does not wrap an online Sherpa recognizer.

---

## Lifecycle

```mermaid
sequenceDiagram
    participant D as Daemon
    participant P as Single Reader Pump
    participant S as FinalSession
    participant W as Decode Worker
    participant M as Main Transcriber

    D->>S: NewFinalSession(ctx, main, opts)
    D->>P: start ticker (PreviewTick)
    loop While recording
        P->>P: ReadChunk() from audio.ChunkReader
        P->>S: Feed(pcm) (count, SHA-256, enqueue)
        S-->>W: bounded PCM channel
        W->>M: FeedChunk (streaming) or Transcribe(segment WAV)
        W-->>D: OnPartial(text)
    end
    Note over D: Key released
    D->>P: stopFinalPump() — join pump, clear overlay text
    D->>D: recorder.Stop() → flushed original WAV
    D->>S: Finish(ctx, wav)
    S->>S: readFinalPCM + verify prefix SHA-256 + enqueue unread tail
    S->>W: close queue and join worker (flush tail segment)
    alt Streaming and live healthy
        S->>M: StopStream(ctx) (includes tail padding)
    else Segments and live healthy
        S->>S: join ordered segment texts with spaces
    else Live failed (non-GPU)
        S->>M: AbortStream (if started)
        S->>M: Transcribe(ctx, wav) (same-model replay)
    end
    S-->>D: FinalResult (Text, RequestedMode, ActualMode, ReplayReason, Stats)
```

1. **Start.** `Daemon.startRecording` opens capture, then calls
   `startFinalCycle`. After awaiting any prior stream drain, it constructs a
   `FinalSession` and starts the single reader pump. If the recorder does not
   implement `audio.ChunkReader`, the session marks live mode failed immediately
   and cancels any backup, letting capture continue for complete-WAV replay.
2. **Feed.** On each tick, the pump reads new PCM bytes from `ReadChunk`. A read
   error marks live mode failed and cancels any companion backup rather than
   silently skipping a tick. Each non-empty chunk passes to `FinalSession.Feed`,
   which rejects unaligned odd-length chunks, enforces the backlog budget,
   updates the byte count and SHA-256 digest, and enqueues an isolated copy for
   the decode worker.
3. **Stop and reconcile.** On key release, `stopFinalPump` stops and joins the
   pump and clears overlay preview text immediately before `recorder.Stop`
   flushes the WAV. `Finish` parses the retained WAV (`readFinalPCM`, requiring
   valid RIFF/WAVE 16 kHz mono s16le with even data length), verifies that the
   fed byte count does not exceed the WAV data and that the WAV prefix matches
   the live SHA-256 digest, and enqueues any unread tail bytes in bounded slices
   before closing the queue and joining the worker.
4. **Finalize or replay.**
   - In `streaming` mode, healthy completion calls `StopStream(ctx)`, which
     flushes right-context silence padding (`feedTailPadding` on Sherpa online
     streams) so final words are not clipped.
   - In `segments` mode, closing the queue decodes every remaining sample,
     regardless of minimum length or loudness. A short nonempty remainder uses
     the entire previous segment as context and replaces its old result. Without
     a previous segment, the whole short recording is recognized once. Longer
     remainders are recognized separately. An empty remainder needs no extra
     request. `Finish` joins the resulting ordered segment texts with spaces.
   - If `ReplayReason` is non-empty, `Finish` aborts any started stream, records
     `ActualMode = after-stop`, and runs one full `Transcribe(ctx, wav)` on the
     same main model.
   - If `decodeSegment` recorded a `speech.IsGPURequestFailure`, `Finish`
     returns that error directly without full-WAV replay so the daemon's
     qualified companion-backup path can evaluate it.
5. **Post-process and cleanup.** The daemon applies any enabled energy filter,
   strips non-speech annotations (`speech.StripNonSpeech`), flattens whitespace
   (`output.CleanText`), records history, emits once, and removes the retained
   WAV. Each temporary segment WAV (and `.txt` sidecar) is deleted immediately
   after its segment decode returns.

---

## Bounded backlog and segment cuts

A single sequential worker goroutine owns all live inference inside
`FinalSession`, preventing unbounded concurrent decode accumulation.

- **Backlog budget.** `Feed` tracks queued plus in-flight audio samples against
  a bounded budget. Crossing the budget sets `FinalStats.Overloaded`, abandons
  live work, and leaves capture intact for full-WAV replay. In `segments` mode,
  the budget adds one maximum segment duration on top of the base live budget so
  normal accumulation of an unsplit segment never trips the overload guard.
- **Silence-bounded segment cuts.** In `segments` mode, incoming PCM is examined
  in fixed audio frames (never wall-clock ticker counts) using
  `audio.CalculateRMS` against `audio.SpeechRMSThreshold`. Once the buffered
  segment reaches the minimum segment duration and ends with a continuous
  low-energy run of at least the silence duration, the worker writes a private
  temporary WAV in `config.SelectScratchDir` and transcribes it. Silence
  detection locates cut points only; it never drops quiet audio.
- **Room for the final remainder.** The live segment bound leaves room within
  the maximum request duration for a short remainder. The worker retains only
  the most recent completed segment's audio as context, separately from pending
  samples. Closing the queue after final-WAV reconciliation triggers any
  replacement, and worker exit releases both audio buffers.
- **Maximum unsplit bound.** If no safe silence boundary occurs before the live
  bound, the worker abandons `segments` mode for full-WAV replay rather than
  forcing a cut mid-word. The bound is checked on every sample, including
  incomplete frames. Custom bounds never lower the requested minimum duration;
  if that leaves insufficient room for a combined final request, the worker
  chooses full-WAV replay instead of issuing an oversized segment request.
- **Replacement failures.** A replacement result changes provisional text only
  after successful recognition and a cancellation check. Ordinary failure uses
  the existing full-WAV replay. A terminal GPU request failure returns directly
  to the qualified companion-backup path, without replaying the failed request
  or emitting the old segment while omitting its remainder.

---

## Preview ownership and energy filter

- **Shared main partials.** When `preview.enabled` is true and preview is not
  using a distinct companion, `FinalSessionOptions.OnPartial` pushes softened
  main partials (`streaming`) or the joined segment aggregate (`segments`) to
  the overlay. No second stream or separate phrase decoder runs on the main
  model.
- **Explicit `preview.source = "phrases"`.** In live-final modes,
  `speech.ResolvePreview` routes `phrases` to read main partials (`streaming`)
  or completed main segments (`segments`) without launching concurrent phrase
  decoding.
- **Distinct companion.** A companion resolving to the same `StreamTranscriber`
  object as the main model is rejected at cycle start. Companion configuration
  always pins `FinalMode = after-stop` (`speech.companionConfig`), never
  inheriting the main model's live mode.
- **Enabled silence filter.** When `advanced.silence_filter = true`, live-final
  cycles finish `FinalSession.Finish` before evaluating energy rejection.
  `OnPartial` records recognition evidence (`cycle.hadSpeech`) even when the HUD
  is disabled. Energy rejection clears the transcript only when the session fell
  back to `after-stop` or produced empty stripped text and neither
  `audio.DetectSpeech` nor preview evidence detected speech.

---

## Capability and execution reporting

- **`mavor models list`** separates intrinsic capabilities from configured and
  effective execution modes across plain, `--verbose`, and `--json` views
  (`cmd/mavor/models_cmd.go`). JSON preserves `streaming` as intrinsic native
  streaming, adds `native_streaming`, `streaming_final`, `incremental_segments`,
  and `final_modes` per row, reports root `configured_final_mode`, and emits
  `selected_final_mode` (resolved when `auto`) only on the active catalog row.
- **`mavor doctor`** (`checkRuntime`) reports the resolved `final_mode`
  alongside runtime and placement.
- **Runtime logs** emit `requested`, `actual`, `replay_reason`, and `FinalStats`
  on every live-final cycle so replay is never hidden behind a configured mode.

---

## What is not here

- **No preview promotion.** Provisional overlay text and companion streams never
  substitute for main finalization outside the separate qualified GPU-failure
  backup exception.
- **No overlap text deduplication.** `FinalSession` does not reuse
  `StitchOverlappingTexts`; text suffix matching cannot reliably distinguish
  overlap from recognition disagreement or intentional repeated words. Replacing
  the entire previous segment requires no text or timestamp join.
- **No custom-path live inference.** Uncatalogued model paths remain `after-stop`
  only.

> [!WARNING]
> Do not read from `audio.ChunkReader` after `Recorder.Stop`. `ParecRecorder.Stop`
> clears its file path and read offset before waiting for `parec` to flush; tail
> recovery must reconcile against the flushed WAV using `FinalSession`'s counted
> byte prefix and SHA-256 digest.

> [!WARNING]
> Do not allow `stackingAllowed` to return true for live-final modes without
> separating main-recognizer ownership per cycle: a live-final cycle holds the
> single main recognizer from `RecordStart` through `Finish`.

---

## Current values

Verified against the repair described above. The prose explains what each of
these is for; this table is the only place the numbers themselves are stated.

| Value | Setting | Defined in |
| :--- | :--- | :--- |
| Config key and default | `advanced.final_mode = "auto"` | `internal/config` (`Default`, `Advanced.FinalMode`) |
| Allowed mode values | `"auto"`, `"after-stop"`, `"streaming"`, `"segments"` | `internal/models` (`FinalMode`, `ParseFinalMode`) |
| PCM capture format | 16 kHz mono signed 16-bit little-endian | `internal/speech` (`finalSampleRate`, `readFinalPCM`) |
| Base live backlog budget | 24 s (384,000 samples / 768,000 bytes) | `internal/speech` (`finalBudgetSamples`) |
| Segments backlog budget | `maxSegSamples` + 24 s | `internal/speech` (`NewFinalSession`) |
| Default minimum segment duration | 15 s | `internal/speech` (`DefaultMinChunkDuration`) |
| Default maximum segment request duration | 28 s, including replacement context | `internal/speech` (`DefaultMaxChunkDuration`) |
| Short final remainder | At most 4 s, nonempty | `internal/speech` (`defaultFinalTail`) |
| Default live unsplit bound | 24 s, leaving 4 s for the final remainder | `internal/speech` (`NewFinalSession`, `maxLiveSegSamples`) |
| Default segment silence boundary | 450 ms | `internal/speech` (`defaultSegmentSilence`) |
| Segment RMS frame size | 480 samples (30 ms) | `internal/speech` (`finalSession.work`) |
| Segment RMS speech threshold | `0.012` normalized | `internal/audio` (`SpeechRMSThreshold`) |
| Tail reconciliation enqueue chunk | 960 bytes (30 ms) | `internal/speech` (`finalSession.Finish`) |
| Reader pump tick | 30 ms | `internal/daemon` (`PreviewTick`) |
| Minimum scratch space for segment WAV | `config.MinScratchBytes` | `internal/speech` (`finalSession.decodeSegment`) |
| Pre-filter minimum speech duration | 150 ms | `internal/daemon` (`Daemon.transcribeCycle`) |
