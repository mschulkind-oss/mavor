---
title: "Final-tail context experiment"
status: accepted
stage: CURRENT
verified: 2026-12-19
summary: "Five CPU recognition cases compare isolated tails, whole-segment replacement, and bounded suffix context, including observed lexical and timestamp join failures."
---

# Final-tail context experiment

**Measured 2026-12-19.** Short contextual re-decoding is feasible, and this
backend can return real word timestamps. Neither text matching nor a simple
join based on timestamps is reliable enough to adopt as the safety mechanism.
Whole-segment replacement avoids the joining problem but costs more work after
release. These are experimental findings, not an implemented daemon repair.

## Evidence and scope

- [Raw requests' responses, transcripts, timings, and scores](tail-context-results.json).
- [Reproducible experiment](../../tools/experiments/tail_context.py).
- [Helper tests and failure counterexamples](../../tools/experiments/test_tail_context.py).
- [Research and implementation constraints](../research/incremental-final-transcription.md#preserving-final-words-without-volume-based-rejection).

The run used **CrispASR v0.8.57, CPU only, four threads**, with the mounted
Cohere Transcribe 2 Nano Q8_0 model. It did not use or modify the host daemon,
its configuration, or its GPU server. An isolated persistent server listened
inside the jail. The model and fixture hashes are recorded in the raw results.
The runtime archive was verified against SHA-256
`fbe7f34ce647eb0c76e020bc2295c37d17ae8f166a3a9f009c16877aaec838d4`.

There is one measurement per request, not a latency distribution or a
comprehensive quality evaluation. All methods used the word-timestamp response
format, which can add work relative to production text-only requests. Request
time measures a local HTTP request after model loading, not the complete
key-release-to-output path. There are **no GPU measurements**.

## Methods

A and B are already transcribed audio, and C is the remaining audio at release.
A stays unchanged in every comparison. The experiment uses synthetic cut
positions rather than replaying the daemon's cut detector.

- **Isolated tail:** retain B's text and append recognition of C.
- **Whole-segment replacement:** recognize B+C, then replace B's text with that
  result. Do not retain B's old text in the output.
- **Suffix plus tail:** recognize the last two, four, or eight seconds of B
  together with all of C. This bounds additional audio without dropping C.
  Two experimental joining methods compare the output with B:
  - **Lexical diagnostic:** match an exact, punctuation-insensitive suffix of B
    against a prefix of the new output, requiring two matching words. This is
    a deliberately simple research candidate, not mavor's shipped text merger.
    It is included to expose failures, not as a proposed safety mechanism.
  - **Timestamp diagnostic:** put the join halfway through the audio overlap.
    Keep old words whose estimated temporal centers are before the join and
    new words whose centers are at or after it. This is also a simple research
    candidate, not mavor's shipped word merger or a validated alignment method.

A temporal center is the average of a word's estimated start and end times.
Word error rate (WER) counts word substitutions, insertions, and deletions
relative to the supplied reference, divided by the reference word count. The
experiment lowercases text and ignores punctuation. This can hide punctuation
errors and counts existing reference differences such as “patch” versus “path.”
Scores on the long fixture include the same earlier A transcript for every
method, so errors outside the ending affect the absolute score equally.

## Actual timestamp support

The same 20-second input and timestamp request fields produced different output
shapes on the two server routes:

| Route | Observed response |
| :--- | :--- |
| `/inference` | Native JSON with segment-level bounds and token confidence, but no word timings. |
| `/v1/audio/transcriptions` | Verbose JSON with 55 timed words nested inside the segment. |

This difference is visible in the raw capability probes and consistent with
[pinned upstream server source](https://github.com/CrispStrobe/CrispASR/blob/v0.8.57/examples/cli/crispasr_server.cpp).
Mavor's current server adapter tries the native route first. A successful native
response does not become a word-timestamp response merely because the request
contains word-timestamp fields. A future implementation must explicitly obtain
and validate the timing-bearing response, rather than treating segment bounds
or token confidence as word positions.

## Recognition results

All values below are WER percentages. The final two rows use the technical
speech fixture containing the deliberate phrase “records, uh records.”

| Input case | Isolated C | Replace B with B+C | 2 s suffix, timestamps | 4 s suffix, timestamps | 8 s suffix, timestamps |
| :--- | ---: | ---: | ---: | ---: | ---: |
| Clear 2 s speech tail | 1.82 | 1.82 | 1.82 | 1.82 | 1.82 |
| 3 s ending at 0.02 gain | 3.64 | 1.82 | 1.82 | 1.82 | 1.82 |
| 2 s appended digital silence | 1.82 | 1.82 | 1.82 | 1.82 | 1.82 |
| Long fixture, trailing non-speech | 13.33 | 13.33 | 13.33 | 13.33 | 14.07 |
| Long fixture, 2.5 s tail containing speech | 14.81 | 14.81 | 14.81 | 14.81 | 13.33 |

The short quiet case modified only the final three seconds of the 20-second
fixture, multiplying samples by 0.02. Recognizing B and C independently produced
“He is. is glad.” Both full replacement and the timestamp joins produced
“He is glad.” The lexical diagnostic also scored 1.82%, but retained the
punctuation defect “He is. glad.” WER alone does not expose that defect.

The appended-silence request returned an empty transcript for C. None of the
methods added words on that one digital-silence case. This is not evidence for
room noise, other models, or immunity to hallucinations.

### Recognition disagreement broke a text join

On the long fixture with trailing non-speech, the previous recognition contained
“ripgrep with RG-N,” while recognition using eight seconds of preceding context
contained “rip grep with rg n.” The lexical diagnostic failed to find a valid
join and appended an already recognized passage beginning “Throws an error in
the container.” WER rose from 13.33% to **29.63%**.

The timestamp diagnostic avoided the large repeated passage but returned
“RG-N n,” increasing WER to **14.07%**. The two passes represented and timed the
same spoken material differently; assigning words around the midpoint did not
solve that disagreement.

On the separate 2.5-second speech-tail case, four-second and eight-second lexical
joins also repeated passages (23.70% and 28.15% WER). Timestamp joins avoided
those large repeats, and the eight-second version improved one recognition
relative to full replacement. There is no single best context length across
these cases.

### Additional work after release

These are single CPU request times in milliseconds. The suffix column uses
four seconds of preceding context; it is not a selected production setting.

| Input case | Isolated C | Replace B with B+C | 4 s suffix plus C |
| :--- | ---: | ---: | ---: |
| Clear speech tail | 146 | 841 | 630 |
| Quiet speech tail | 334 | 1,438 | 602 |
| Appended digital silence | 192 | 1,721 | 583 |
| Long fixture, trailing non-speech | 240 | 1,778 | 503 |
| Long fixture, speech tail | 391 | 2,191 | 713 |

Whole-segment replacement was slower on this CPU run. These numbers do not
predict the owner's GPU release latency or establish an optimal context window.

## Verdict and next experiment

- **Reject text-only overlap matching as the safety mechanism.** Recognition
  errors make the joining problem ambiguous even without intentional repetition.
  The measured counterexamples confirm the owner's concern.
- **Keep bounded suffix context as an experimental option, not a proven repair.**
  Real timestamps make it feasible and it often worked in this small run, but
  the naive timestamp join also introduced an extra word fragment.
- **Keep whole-segment replacement as the simpler repair candidate.** It avoids
  cross-pass text alignment, preserves the quiet ending in this test, and leaves
  previous text provisional until release. It does not guarantee perfect
  recognition, and it needs a bounded-input policy and actual GPU latency data.

Before selecting a suffix method, sweep audio cut positions and overlap lengths
on a larger set of annotated recordings. Check each join for lost and repeated
words, not only aggregate WER. Include disagreements about spelling and token
boundaries, natural repetitions, and words crossing the join. Compare any
uncertain join with full replacement, without allowing a confidence or volume
threshold to discard the remaining audio. Do not silently fall back to text
matching when timestamps are absent or inconsistent.

## Reproduction and checks

The experiment expects a separately started, isolated server with the pinned
CPU runtime and the same model. Obtain the CPU archive from the
[pinned upstream release](https://github.com/CrispStrobe/CrispASR/releases/tag/v0.8.57),
verify the digest above, and start it with four threads, GPU disabled, and no
WebSocket listener. The run used port 38941. No downloads or daemon changes
occur inside the comparison script itself.

```bash
crispasr --server --host 127.0.0.1 --port 38941 --ws-port -1 \
  --no-gpu -t 4 \
  -m /ctx/mavor-models/crisp/cohere-transcribe-2.0-nano/cohere-transcribe-2-nano-q8_0.gguf
PYTHONDONTWRITEBYTECODE=1 python3 tools/experiments/tail_context.py
PYTHONDONTWRITEBYTECODE=1 python3 -m unittest discover \
  -s tools/experiments -p 'test_tail_context.py'
```

The helper tests cover recognition disagreement, repeated words, timestamp drift
that can omit or duplicate a word, missing timings, sample-preserving slicing,
attenuation, WAV serialization, and error scoring. This is research-only code;
no production recognizer, merger, or daemon behavior changed.
