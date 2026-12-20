---
status: accepted
stage: CURRENT
next: "Measure the repaired daemon's GPU release latency and behavior with room noise"
---

# Incremental final recognition

The [final-tail findings](#preserving-final-words-without-volume-based-rejection)
compare established approaches for the ending-loss regression found on
2026-12-19. The older source inspection below records the pre-implementation
baseline, not today's execution sequence.

Source inspection, 2026-10-01, against `779917b`. The base sequence below is
historical, not the opt-in implementation; subsequent recognition measurements
are in the [prototype report](../reports/incremental-final-prototype.md). No recognition or latency
measurements were performed in this contract phase. See the
[reference](../reference/incremental-final-transcription.md) for as-built behavior.

## The inspected base sequence

- [The daemon](../../internal/daemon/daemon.go#L276-L310) starts capture before
  preview. Preview-disabled recordings do not start streaming at all.
- [Preview feeding](../../internal/daemon/daemon.go#L423-L500) consumes newly
  captured PCM through `ReadChunk`, then synchronously decodes on a 30 ms tick.
  A slow decode makes the next read larger, not faster.
- [Release](../../internal/daemon/daemon.go#L636-L687) cancels preview, clears its
  generation, asynchronously calls `StopStream(context.Background())`, and
  discards the text. There is no explicit join of the feeding goroutine before
  that finalization. Main-model batch decoding can contend with its own preview
  drain; a new preview start waits for the previous drain.
- [Final transcription](../../internal/daemon/daemon.go#L734-L809) stops capture,
  retains the resulting WAV until pipeline completion, optionally checks energy,
  calls `Transcribe(WAV)` regardless of native streaming, cleans annotations and
  whitespace, writes history, then emits once.
- [The consuming reader](../../internal/audio/audio.go#L166-L263) advances one
  offset. `Stop` clears the recorder's path and offset before waiting for parec
  to flush. Reading again after stop cannot recover the last unread bytes.
  Reconcile the final WAV using the session's own sample count instead.

## Recognition and wrapper facts

- [Sherpa](../../internal/speech/sherpa.go) satisfies `StreamTranscriber` even
  for offline models; method availability is not eligibility. Offline feed
  returns an error, while offline start and stop can appear successful.
- [The online C wrapper](../../internal/speech/sherpa_cgo.go) owns one active
  stream; feeding drains all ready decode steps. Stop adds 0.66 seconds of
  synthetic silence, marks input finished, drains, gets the result and destroys
  the stream. Preserve this padding for the last word. Native decode calls
  themselves cannot be interrupted; context is checked between calls.
- [Factory selection](../../internal/speech/factory.go) wraps Whisper in
  after-stop chunking but returns Sherpa directly. [Chunking](../../internal/speech/chunking.go)
  preserves streaming, startup and close interfaces; its token overlap heuristic
  is not proof that natural repetitions are safe to deduplicate.
- [Drain tests](../../internal/daemon/preview_latency_test.go) require a discarded
  companion decode not to delay the IPC reply or normal main transcription.
  [Energy tests](../../internal/daemon/silence_preview_test.go) protect quiet
  speech and the default-off energy rejection. Retain these default-mode tests.

## Fast-moving — verify before building

Both requested candidates are present and readable under the read-only mount:

```text
/ctx/mavor-models/sherpa/nemotron-streaming-en-560ms
  encoder.int8.onnx 652916849 bytes; decoder 7257753; joiner 1735862
  tokens.txt; upstream streaming artifact marker directory
/ctx/mavor-models/sherpa/parakeet-tdt-0.6b-v2
  encoder.int8.onnx 652184296 bytes; decoder 7257753; joiner 1739080
  tokens.txt; upstream offline v2 artifact marker directory
```

Directory listing establishes availability, not successful loading or quality.
Use catalog names with `paths.models = "/ctx/mavor-models"`; custom paths must not
be reverse-guessed into catalog identities. The [library locator](../../scripts/sherpa-libs.sh)
resolved both required libraries from the installed `v1.13.7` module:

```bash
libdir="$(dirname "$(scripts/sherpa-libs.sh | head -1)")"
export LD_LIBRARY_PATH="$libdir${LD_LIBRARY_PATH:+:$LD_LIBRARY_PATH}"
export CGO_ENABLED=1
```

The vendored recognizers use CPU. No model download is needed. If loading fails,
record the exact path/error and repair within scope; never substitute a model
and call the requested candidate measured.

## Measurement gaps and verdicts

| Option | Disposition | Reason |
| :--- | :--- | :--- |
| Main native stream finalized after release | Adopt as opt-in | Existing online recognizer supports an authoritative end result; daemon currently throws it away. |
| Offline v2 completed segments | Adopt conservatively as opt-in | Sequential, silence-bounded segments avoid overlap text guessing; complete replay covers unsafe cuts or overload. |
| Promote preview text | Reject | Companion and phrase output are not authoritative main recognition. |
| Unbounded queue or forced overlapping cuts | Reject | Hides overload or risks lost/repeated boundary words. |
| Change GPU readiness/retry | Exclude | User reports ten-second readiness timeout and sticky CPU recovery, not proven memory exhaustion. |

[The existing harness](../../cmd/mavor-bench/sherpa.go) feeds streaming audio as
fast as decoding permits, not at wall-clock arrival. Its first-token and total
figures cannot prove release-to-final latency. The historical
[68-second report](../reports/model-benchmarks-llm-prompt-68s.md) is generated,
marked BUSY and includes loading; preserve it unchanged. The
earlier LLM selection draft asserted loop
immunity and a settled preview default without adequate evidence; do not inherit
those claims. The real fixture reference deliberately contains “records records”:
text matching must not erase that repetition.

Existing broad [model research](open-weight-models-and-runtimes.md) and
[energy-filter research](silence-filter-opt-in.md) inform scope, but current source
and paced observations outrank historical architectural speed claims.

## Preserving final words without volume-based rejection

Checked 2026-12-19. Local source inspection against `da76d0c`; external claims
below are identified as documentation or source evidence, not local model
measurements. The owner selected whole-segment replacement after the experiment.
The [shipped reference](../reference/incremental-final-transcription.md) owns the
implemented repair; this section preserves its evidence and trade-offs.

### The regression and the constraint

The trailing-audio suppression change (`5e44697`) uses root mean square energy
(normalized audio volume) to decide whether to skip the remaining audio after
an earlier segment has been transcribed. Quiet speech can fail this test.
The worker counts skipped samples as processed, so matching capture and
processing counts do not establish that every sample reached the model.

Host daemon logs on December 19, 2026 (EST), show 2.48 seconds of audio omitted
from model requests in the recording ending at 8:40:49 PM, 2.62 seconds at
8:43:21 PM, and 1.43 seconds at 8:46:15 PM. The logs establish omitted audio,
not which words it contained. Those logs were inspected live and are not a
retained audio fixture or a benchmark artifact.

The [shipped reference](../reference/incremental-final-transcription.md)
predates this regression and specifies that quiet audio must not be dropped.
The current default cut policy also uses volume to locate boundaries. Removing
only the final discard restores audio coverage, but it does not prevent a
quiet word from being split between independent recognition requests.

### What other systems do

- **Cohere Transcribe 2 Nano: merge short inputs.** The
  [official model card](https://huggingface.co/CohereLabs/cohere-transcribe-2.0-nano#strengths-and-limitations)
  explicitly recommends merging voice-activity segments shorter than four
  seconds and specifying the language when known. Its documented reason is
  degraded automatic language detection on short inputs, not proof that
  merging eliminates silence hallucinations. This directly supports avoiding
  isolated short tails for the selected model. **Evidence: read in upstream
  documentation.**
- **Whisper-Streaming: revise recent output before committing it.** The
  [paper](https://arxiv.org/html/2307.14743) describes LocalAgreement-2, which
  confirms the common text prefix of two successive recognition passes and
  leaves the rest revisable. It repeatedly recognizes retained audio with
  additional context. Its
  [implementation](https://github.com/ufal/whisper_streaming/blob/main/whisper_online.py)
  flushes the remaining unconfirmed text at end of input rather than requiring
  another agreement cycle. **Evidence: paper and source inspection.** This is
  evidence for provisional suffixes, not a drop-in policy for mavor or a
  guarantee against recognition errors.
- **Hugging Face: recognize overlapping audio with context.** The
  [ASR chunking explanation](https://huggingface.co/blog/asr-chunking) describes
  how independently decoded edges lose context. For models trained with
  connectionist temporal classification (CTC), which produces predictions
  aligned to audio frames, it retains the center predictions from overlapping
  windows and joins those predictions before decoding text. This is not
  generic string deduplication and cannot be assumed to work through mavor's
  text-only transcription interface. **Evidence: upstream documentation.**
- **Silero: classify speech with a learned model.** Its
  [source documentation](https://github.com/snakers4/silero-vad/blob/master/src/silero_vad/utils_vad.py)
  uses speech probabilities, separate entry and exit thresholds, and padding
  around detected speech. This is voice activity detection (VAD), not a fixed
  volume comparison. It still has tunable decisions and can reject speech;
  replacing the volume test with it does not establish lossless coverage.
  **Evidence: source inspection.**

### Recommended direction: replace one previous result

**Selected for the focused repair:** retain the audio and provisional result
of the most recent completed segment. If capture ends with a short nonempty
remainder, recognize that previous segment and the remainder together, then
replace that segment's old text with the combined result. Preserve all earlier
segment results unchanged. Never append both the old and replacement text.

For example, given completed segments A and B followed by a short remainder C,
return A plus one recognition of B+C, rather than A+B plus recognition of C.
If C is empty, keep B without another request. If there is no previous segment,
recognize the whole short recording. A duration cutoff chooses how much context
to reprocess; it must never choose whether captured audio is discarded.

This is the user's proposed approach. It fits mavor because recognition during
capture is already provisional: text is not typed or entered in history until
release. No application text needs to be erased. Replacing a complete segment
also avoids deciding whether repeated words such as “records records” are
intentional speech or an artifact of overlapping recognition requests. More
fundamentally, two recognition passes can disagree about the same audio. A
text-only merger cannot reliably distinguish a recognition error from overlap
or new speech, even when no words repeat. Text matching is therefore only a
diagnostic comparison, not a safety mechanism for this repair.

A bounded alternative recognizes only the suffix of the previous segment plus
the complete remainder. This needs a way to assign output to audio positions:
word timestamps, when genuinely available, are a candidate. Independently
estimated timestamps can also shift a boundary word to opposite sides of a
join, causing omission or duplication. Neither method can inherit a lossless
claim just because it uses overlap. The reproducible comparison is in the
[tail-context experiment report](../reports/tail-context-experiment.md).

The repair must preserve these constraints; the shipped reference describes the
implemented bounds, replacement accounting, and failure handling:

- **Bounded input and memory.** Retain one previous segment, not the whole live
  history in memory. A nominal 15-second segment plus a short tail usually fits
  inside the existing 28-second conservative bound, but a previous segment can
  already approach that bound. Do not assume all combinations fit. Reserve
  room when choosing cuts, or use the established complete-recording fallback
  when a replacement exceeds the supported input bound. Verify the actual
  CrispASR backend limit rather than importing the model card's Transformers
  chunking behavior into a different runtime.
- **Finalization and failure ownership.** Reconcile the flushed recording before
  making the replacement request. Replace only on success. A failed replacement
  must not silently return the old segment while omitting the remainder; retain
  the existing full-recording replay and qualified GPU-failure behavior.
- **No quiet-audio rejection.** Longer remainders still need recognition, and
  any remaining boundary detector may propose cuts without authorizing audio
  loss. Merging only short final remainders does not solve every internal cut.
- **Honest accounting.** Report unique audio coverage separately from audio
  reprocessed for replacement. Skipped or repeated samples must not masquerade
  as exactly-once model coverage.
- **Measured trade-off.** Reprocessing a previous segment increases work after
  release. Measure actual release latency and recognition on the deployed
  quantized backend; upstream hardware timings do not establish this cost.

### Dispositions and verification gaps

| Approach | Disposition | Reason |
| :--- | :--- | :--- |
| Adjust the fixed volume threshold | Rejected | Moves the speech-loss boundary without removing it. |
| Always decode the isolated remainder | Baseline for comparison | Preserves input coverage but gives short endings little context. |
| Replace previous segment with previous-plus-short-remainder recognition | Selected and implemented | Preserves context without matching overlapping text or adding a new model. |
| Overlapping windows with timestamp or frame ownership | Shortlisted for measurement | Bounds re-decoding, but needs real backend timings and evidence that independently aligned words survive the join. |
| Overlapping windows joined only by matching text | Rejected as a safety mechanism | Recognition errors can make the same audio produce incompatible text, with no reliable indication of which words overlap. |
| LocalAgreement-style repeated recognition | Defer | Useful for continuously stable text, but more decoding and state than this ending repair requires. |
| Learned VAD as the only authority to discard audio | Rejected for this repair | Better speech detection does not guarantee that omitted audio contains no words. |

The [local CPU comparison](../reports/tail-context-experiment.md) measured five
cases on the quantized Cohere Nano backend. It confirmed word-timestamp support
on the OpenAI-compatible route, preserved a quiet ending with added context,
and exposed both lexical and naive timestamp joining failures. One digital
silence case produced no hallucination; room noise and the deployed GPU path
remain unmeasured. The model card's low non-speech error rate is an upstream
result, not proof of immunity for this runtime. Regression coverage should
include quiet endings below the old volume threshold,
a word crossing a cut, intentional repetitions, a one-sample remainder, no
remainder, short whole recordings, long remainders, the combined-input bound,
cancellation, and failed replacement. Compare isolated-tail and combined-tail
recognition on speech, room noise, and genuine silence before choosing the
short-tail duration policy.
