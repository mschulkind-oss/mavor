---
status: in-review
stage: DESIGN
next: "Rule OQ-CLI1 — CPU-only in-jail CLI vs optional/dedicated GPU host HTTP endpoint"
---

# Batch Word-Timestamp CLI (`mavor transcribe`) for Headless Consumers

**Status:** 2026-12-17 — scoped with `@explainers` in Flapboard `MAVOR-21-batch-word-timestamp-stt-for-explainers`.

> **In short:** Add a headless `mavor transcribe <audio> --json --word-timestamps` command so external tools like `explainers` can reuse `mavor`'s ASR catalog, vocabulary biasing, and word-level timing/confidence signals without Wayland or a running daemon.

**Why it matters:** `explainers` records multi-take human voiceovers (5–15 min per recording) and needs accurate technical-term transcription (`matt-craft`, `tillr`, `flapboard`, `yolo-jail`, `doit`), verbatim disfluencies (`uh`/`um`), per-word timestamps, and per-word confidence to score and pick the cleanest take per beat.

**The shape:** Pure `speech.Word` result type (`text`, `startSec`, `endSec`, `prob`) produced by `whisper.cpp` / `sherpa-onnx` adapters, exposed by a thin `cmd/mavor/transcribe_cmd.go` CLI shell.

**Needs your ruling:** [`OQ-CLI1`](#OQ-CLI1)

---

## 1. CLI Contract

`mavor transcribe <audio> [--model <name>] [--json] [--word-timestamps] [--prompt <text>] [--hotwords <file>] [--server-url <url>]`

- Accepts WAV (16 kHz mono or resampled via `speech.ReadWAVAudio`) and runs completely headless (no Wayland, PipeWire, or daemon socket required).
- When `--json` and `--word-timestamps` are set, writes one JSON object to stdout containing `text` and `words[]` (`text`, `startSec`, `endSec`, `prob`), preserving verbatim disfluencies (`uh`/`um`) without stripping or rewriting spoken words.
- Non-speech annotations (`[BLANK_AUDIO]`, etc.) follow `speech.StripNonSpeech` conventions only on non-word transcript output or as explicit metadata; word timing offsets remain monotonic in seconds.

## 2. Runtime Performance Context

From [`model-benchmarks.md`](../reports/model-benchmarks.md) and live daemon telemetry:

- **CPU-only inside `yolo-jail`:** `whisper-base.en` runs at ~12× real time (~50 s for a 10-min recording); `parakeet-tdt-0.6b-v2` runs at ~6.6× real time (~90 s for a 10-min recording, 3.6% CER, zero 30s-window drops).
- **GPU host (`cohere-transcribe-2.0-nano` via `crisp-asr`):** ~27× real time (~22 s for a 10-min recording), though `crispasr` word-timestamp support depends on upstream server response fields; `whisper-medium.en` on Vulkan GPU runs at ~13× real time with native token timestamps.

---

## Open Questions

1. 💬 **OQ-CLI1: Should `mavor transcribe` run CPU-only inside `yolo-jail`, call a host GPU HTTP endpoint, or support both?**

   `explainers` runs `tools/ingest_matt_craft_speaker.py --multi-take` inside `yolo-jail`, where there is no direct GPU device but host localhost ports can be forwarded. A 10-minute multi-take recording finishes in ~50–90 s on CPU-only `whisper-base.en` / `parakeet-tdt-0.6b-v2`, versus ~20–45 s on a GPU host service. Deciding the primary execution path sets whether we ship a self-contained CLI first or also stand up a host HTTP transcription service.

   - **A — Ship local headless `mavor transcribe` (CPU-only in-jail) first, with an optional `--server-url` flag.** `explainers` works offline inside `yolo-jail` with zero host daemon setup, and can later point `--server-url` at a forwarded host GPU endpoint if 60–90 s CPU turnaround ever becomes a bottleneck.
   - **B — Build a dedicated GPU host HTTP endpoint as the primary interface.** Minimizes turnaround for 15-minute takes, but couples `yolo-jail` runs to a running host service and forwarded port configuration.

   <!-- vantage: question id=OQ-CLI1 leaning="A — ship self-contained headless `mavor transcribe --json --word-timestamps` first, with optional `--server-url` for host GPU offloading when needed." -->

   _Leaning:_ A — ship self-contained headless `mavor transcribe --json --word-timestamps` first, with optional `--server-url` for host GPU offloading when needed.
