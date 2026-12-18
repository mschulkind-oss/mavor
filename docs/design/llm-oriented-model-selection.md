---
title: "Dictating to LLM agents breaks short-clip model defaults"
author: "Matthew Schulkind"
date: 2026-12-18
status: accepted
stage: DECIDED
next: "Execute companion implementation plan llm-oriented-model-selection-plan.md (starting with Task s1)"
tags: [design, llm, models, sherpa, whisper, nemotron, parakeet, benchmarks]
summary: "Model evaluation criteria for long-form technical dictation to LLM coding agents, audited 68-second stress benchmarks, and the default-model decision (OQ-MOD3)."
---

# Dictating to LLM agents breaks short-clip model defaults

**Status:** 2026-12-18. Audited against `cef7d30`. Long-form stress fixture, WAV downsampling, and `config.DefaultModel = "whisper-base.en"` are built; designer decision on [OQ-MOD3](#decision-ledger) retains `whisper-base.en` as default (owner may overturn); companion implementation plan completed.

> **In short.** Short-clip prose benchmarks reward punctuation and capitalization that LLM coding agents do not need, while hiding 30-second window drops, repetition loops, and post-release waits that ruin 60-second technical prompts.

**Why it matters.** A new user who runs `mavor setup` inherits `config.toml`'s default `model`; choosing between chunked `whisper-base.en` and CPU-only `parakeet-tdt-0.6b-v2` trades download size, resident RAM, and latency against native window-free decoding.

**The shape.** One pure default constant (`config.DefaultModel`) drives `mavor config init`, while `mavor setup` is the sole effectful downloader; both contenders are measured against the 20-second clean clip and the 68-second technical stress fixture.

**Start at** [Contenders and trade-offs](#contenders-and-trade-offs), then review the [Decision Ledger](#decision-ledger).

**Needs your ruling:** None (designer decision on [OQ-MOD3](#decision-ledger) retains `whisper-base.en`; owner may overturn).

**Reads with:** [`llm-oriented-model-selection-plan.md`](./llm-oriented-model-selection-plan.md) (completed companion implementation plan, ready for build), [`choosing-a-model.md`](../choosing-a-model.md) (catalog guide and preview cadence), [`model-benchmarks-llm-prompt-68s.md`](../reports/model-benchmarks-llm-prompt-68s.md) (68-second benchmark run), [`model-benchmarks.md`](../reports/model-benchmarks.md) (20-second benchmark run), [`incremental-final-transcription.md`](../reference/incremental-final-transcription.md) (incremental live-final modes), [`active-window-context-and-vocabulary-prompting.md`](./active-window-context-and-vocabulary-prompting.md) (vocabulary biasing and Whisper loop mechanics).

---

## Formatting matters less than retention for LLM prompts

Earlier model selection in [`choosing-a-model.md`](../choosing-a-model.md) picked `whisper-base.en` because it scored the only 0.0% **WER** (Word Error Rate — word-level edit distance divided by reference word count, defined in [`model-benchmarks.md`](../reports/model-benchmarks.md#accuracy)) on the clean 20-second passage [`real_speech.wav`](../../test/fixtures/real_speech.wav) while emitting full punctuation and capitalization.

When dictating prompts to an AI coding agent in a terminal, those priorities invert:

- **Low impact:** Punctuation density, title-casing, and minor phonetic slips (`"opens horse"` for `"open source"`) are routinely normalized by the LLM from repository context.
- **Fatal:** Dropped audio mid-utterance, autoregressive repetition loops on hesitations or trailing silence, long post-release waits (15–45 s), and mangled technical identifiers (`zwp_virtual_keyboard_v1`, `PipeWire`, `parec`, `gopls`, `JSONL`).

Two additional metrics from [`model-benchmarks.md`](../reports/model-benchmarks.md#accuracy) separate models on long technical prompts: **CER** (Character Error Rate — character-level edit distance, which distinguishes a close phonetic misspelling from a dropped phrase) and **RTF** (Real-Time Factor — compute time divided by audio duration; below 1.0 is faster than speech).

---

## Autoregressive windows vs. frame-forward transducers

```mermaid
flowchart TD
    subgraph Whisper ["Autoregressive Encoder-Decoder (Whisper)"]
        W1["Window 1 (0-30s)"] -->|"Prior tokens condition next window"| W2["Window 2 (30-60s)"]
        W2 -->|"Pause or silence at boundary"| WLoop["Word Drop or Repetition Loop"]
    end

    subgraph Sherpa ["Frame-Forward Transducer / CTC (Sherpa-ONNX)"]
        T1["Acoustic Frames"] --> Forward["Forward Decoding (TDT / RNN-T / CTC)"]
        Forward --> TOut["Continuous Stream (No 30s Window Boundary)"]
    end
```

- **Autoregressive encoder-decoders (Whisper):** Decode in 30-second sliding windows, prepending prior decoded tokens to the next window's prompt history. During pauses, hesitations, or distance changes near a 30-second boundary, small Whisper models can drop words or enter cyclic repetition loops ([`active-window-context-and-vocabulary-prompting.md`](./active-window-context-and-vocabulary-prompting.md#capabilities--critical-limitations)).
- **Production chunking mitigation (shipped):** `mavor` wraps Whisper transcribers in `ChunkingTranscriber` by default (`advanced.chunking = "auto"` in [`internal/speech/chunking.go`](../../internal/speech/chunking.go)). Recordings longer than 28 seconds are split at silence boundaries (15–28 s) or 24-second windows with 4-second overlap and word-level stitching. [`chunking_e2e_test.go`](../../internal/speech/chunking_e2e_test.go) verifies that chunked `whisper-base.en` preserves the phrase raw unchunked Whisper drops at the 30-second mark.
- **Non-autoregressive transducers and CTC (Sherpa-ONNX):** **TDT** (Token-and-Duration Transducer, e.g., NVIDIA Parakeet), **RNN-T** (Recurrent Neural Network Transducer, e.g., NVIDIA Nemotron), and **CTC** (Connectionist Temporal Classification, e.g., Zipformer) decode forward frame by frame without conditioning on an autoregressive 30-second prompt window. They avoid 30-second boundary drops and infinite repetition loops natively, without chunking heuristics.

---

## Measured performance on 20 s clean and 68 s technical audio

To test long-form agent dictation, [`test/fixtures/llm_prompt_68s.wav`](../../test/fixtures/llm_prompt_68s.wav) (67.86 s, 16 kHz, 16-bit mono PCM) and its ground-truth transcript [`llm_prompt_68s.wav.txt`](../../test/fixtures/llm_prompt_68s.wav.txt) were added to the test fixtures. The clip crosses two 30-second Whisper boundaries, mixes dense technical tokens (`internal/speech`, `zwp_virtual_keyboard_v1`, `PAREC`, `PipeWire`, `swaymsg`, `XKB`, `JSONL`, `gopls`, `rg -n`), includes mid-sentence hesitations (*"Actually wait before you do that..."*, *"records, uh records"*), and varies microphone distance (*"I'm stepping away from the desk now..."*).

Both tables below come from the 2026-09-18 runs on an Intel i7-8700K (12 logical cores, 6 threads), AMD Radeon RX 9060 XT (Vulkan), 62.7 GB RAM: [`model-benchmarks.md`](../reports/model-benchmarks.md) (20 s, load 3.79 → 6.63) and [`model-benchmarks-llm-prompt-68s.md`](../reports/model-benchmarks-llm-prompt-68s.md) (68 s, load 5.84 → 12.59 — **busy host**, so 68 s wall times are a conservative floor rather than a quiet-host median). All 68 s Whisper rows ran raw unchunked `whisper-cli`; wall times include model load.

| Model | Engine / Architecture | Backend | 20 s Wall | 20 s WER | 68 s Wall (RT) | 68 s WER | 68 s CER | 68 s Peak RSS |
| :--- | :--- | :--- | ---: | ---: | ---: | ---: | ---: | ---: |
| **`whisper-base.en`** | whisper.cpp (Autoregressive) | `gpu (vulkan)` | **0.54 s** | **0.0%** | **1.00 s** (67.9×) | **11.3%** | 4.4% | 132 MB |
| **`whisper-base.en`** | whisper.cpp (Autoregressive) | `cpu (stock)` | **1.86 s** | **0.0%** | **4.09 s** (16.6×) | **11.3%** | 4.4% | 374 MB |
| **`parakeet-tdt-0.6b-v2`** | sherpa-onnx (TDT, English) | `cpu` (in-process) | 5.28 s | 1.8% | 10.25 s (6.6×) | **11.3%** | **3.6%** | 1.90 GB |
| **`parakeet-unified-en`** | sherpa-onnx (TDT, English) | `cpu` (in-process) | 6.31 s | 1.8% | 10.32 s (6.6×) | 12.0% | 3.7% | 2.12 GB |
| **`whisper-tiny.en`** | whisper.cpp (Autoregressive) | `gpu (vulkan)` | 0.46 s | 1.8% | 0.95 s (71.3×) | 17.3% | 6.2% | 132 MB |
| **`whisper-tiny.en`** | whisper.cpp (Autoregressive) | `cpu (stock)` | 1.03 s | 1.8% | 2.45 s (27.7×) | 17.3% | 6.2% | 263 MB |
| **`whisper-distil-large-v3`** | whisper.cpp (Autoregressive) | `gpu (vulkan)` | 2.36 s | 1.8% | 5.95 s (11.4×) | 13.5% | 4.9% | 204 MB |
| **`whisper-distil-large-v3`** | whisper.cpp (Autoregressive) | `cpu (stock)` | 15.66 s | 1.8% | 45.20 s (1.5×) | 13.5% | 4.9% | 1.71 GB |
| **`whisper-medium.en`** | whisper.cpp (Autoregressive) | `gpu (vulkan)` | 4.83 s | 1.8% | 11.53 s (5.9×) | 12.0% | 3.5% | 172 MB |
| **`whisper-medium.en`** | whisper.cpp (Autoregressive) | `cpu (stock)` | 13.58 s | 1.8% | 38.09 s (1.8×) | 12.0% | 3.5% | 2.11 GB |
| **`whisper-small.en`** | whisper.cpp (Autoregressive) | `gpu (vulkan)` | 0.85 s | 1.8% | 1.57 s (43.3×) | 15.8% | 6.5% | 145 MB |
| **`whisper-small.en`** | whisper.cpp (Autoregressive) | `cpu (stock)` | 6.24 s | 1.8% | 11.98 s (5.7×) | 15.8% | 6.5% | 841 MB |
| **`parakeet-tdt-0.6b`** (v3) | sherpa-onnx (TDT, 25 lang) | `cpu` (in-process) | 5.49 s | 1.8% | 9.71 s (7.0×) | 15.0% | 5.7% | 1.89 GB |
| **`nemotron-streaming-en-560ms`** | sherpa-onnx (RNN-T) | `cpu` (in-process) | 7.90 s | 1.8% | 18.75 s (3.6×) | 18.0% | 5.9% | 984 MB |
| **`moonshine-base`** | sherpa-onnx (Enc-Dec) | `cpu` (in-process) | 1.92 s | 1.8% | 6.18 s (11.0×) | 34.6% | 29.3% | 1.50 GB |
| **`whisper-medium`** (multi) | whisper.cpp (Autoregressive) | `cpu (stock)` | 18.95 s | 1.8% | 32.84 s (2.1×) | 44.4% | 41.4% | 2.09 GB |
| **`moonshine-tiny`** | sherpa-onnx (Enc-Dec) | `cpu` (in-process) | 1.38 s | 7.3% | 5.29 s (12.8×) | 139.1% | 103.6% | 1.19 GB |

> [!NOTE]
> **Hardware execution constraint:** All `sherpa-onnx` models in `mavor` run on **CPU only** because `sherpa-onnx-go-linux` vendors a CPU-only ONNX Runtime without CUDA, ROCm, or Vulkan execution providers. `whisper.cpp` runs on CPU or Vulkan GPU (`gpu` rows report host RSS only, excluding VRAM).

---

## Contenders and trade-offs

| Candidate | Strengths | Trade-offs / Traps | Verdict |
| :--- | :--- | :--- | :--- |
| **`whisper-base.en`** | 141 MiB download; 374 MB CPU RSS (132 MB GPU host); 4.09 s CPU / 1.00 s GPU on 68 s; 0.0% 20 s WER, 11.3% 68 s WER. | Raw unchunked mode dropped *"let's verify"* near the 30 s mark; production relies on `advanced.chunking = "auto"` to avoid boundary drops. | **Retained default ([`OQ-MOD3`](#decision-ledger), designer decision; owner may overturn).** |
| **`parakeet-tdt-0.6b-v2`** | Native window-free TDT decoding; zero dropped phrases on 68 s; lowest CER (3.6%) and tied best WER (11.3%). | CPU-only; 460 MiB archive (~900 MiB unpacked); 1.90 GB peak RSS; 10.25 s on 68 s (warm after-stop 6.39–7.15 s). `final_mode = "segments"` (selected under `advanced.final_mode = "auto"`) cuts release wait to 0.19 s but raises 68 s WER to 18.80% ([`incremental-final-prototype.md`](../reports/incremental-final-prototype.md)). | **Opt-in long-form transducer alternative ([`OQ-MOD3`](#decision-ledger) Option B, rejected as default).** |
| **`whisper-distil-large-v3`** | 5.95 s on 68 s with Vulkan GPU and 204 MB host RAM. | 45.20 s on CPU; unpunctuated on short clips. | Rejected as default (unusable on CPU). |
| **`whisper-medium.en`** | 12.0% WER and 3.5% CER on 68 s. | 38.09 s and 2.11 GB RSS on CPU. | Rejected as default (too slow on CPU). |

**Preview companion is already settled separately.** `zipformer-streaming` (`DefaultCompanionModel` in [`internal/speech/companion.go`](../../internal/speech/companion.go)) is the default live-preview companion: 162 updates over 67.9 s (406 ms mean gap, 53 ms slowest chunk, 191 MB peak RSS). `nemotron-streaming-en-560ms` remains opt-in via `preview.source` because its 560 ms chunks paint in visible lumps (96 updates, 688 ms mean gap, 3.90 s longest gap, 173 ms slowest chunk — see [`model-benchmarks-llm-prompt-68s.md`](../reports/model-benchmarks-llm-prompt-68s.md#preview-cadence)).

---

## Default-model contract, non-goals, and what done looks like

- **Pure vs. effectful split and one-writer rules:** `config.DefaultModel` in [`internal/config/config.go`](../../internal/config/config.go) is the single pure definition of the out-of-the-box default; `mavor config init` scaffolds from `config.Default()`. `mavor setup` is the sole effectful downloader that fetches the configured `model` and companion; daemon startup never auto-downloads or silently substitutes a missing model.
- **Existing configs and upgrade path:** Existing `config.toml` files that explicitly set `model` are never modified. Users without a `config.toml` (or with `model` unset) inherit `config.DefaultModel` on next start; if that model is not yet in the cache, daemon startup fails fast with the existing missing-model error pointing to `mavor setup`.
- **Non-goals:** This design does not change `preview.source = "auto"` (`zipformer-streaming`), `advanced.final_mode = "auto"`, or `advanced.chunking = "auto"`, and does not add GPU execution providers to `sherpa-onnx-go`.
- **What done looks like:**
  - Under the designer decision retaining `whisper-base.en` ([OQ-MOD3](#decision-ledger)): `config.DefaultModel` remains `"whisper-base.en"`, no code change is needed, [`choosing-a-model.md`](../choosing-a-model.md) notes `parakeet-tdt-0.6b-v2` as the opt-in long-form transducer alternative, and this document graduates.
  - *(If the owner overturns [`OQ-MOD3`](#decision-ledger) to Option B, `parakeet-tdt-0.6b-v2`):* `config.DefaultModel`, `mavor config init`, CLI empty-cache hints, and [`choosing-a-model.md`](../choosing-a-model.md) switch to `"parakeet-tdt-0.6b-v2"`, `mavor setup` fetches it alongside `zipformer-streaming` on a clean install, and `mavor doctor` reports `parakeet-tdt-0.6b-v2` running in-process on CPU.

---

## Decision Ledger

*The [`OQ-MOD3`](#decision-ledger) row below is a designer decision grounded in the measured 20 s and 68 s benchmarks and shipped `advanced.chunking = "auto"` mitigation; no owner ruling has been recorded yet, and the owner may overturn it.*

| ID | Ruling / Decision | Date | Settled in | Built |
| :--- | :--- | :--- | :--- | :--- |
| OQ-MOD1 | Promote [`test/fixtures/llm_prompt_68s.wav`](../../test/fixtures/llm_prompt_68s.wav) and `.txt` as the standard long-form stress fixture (`6840627`). | 2026-09-18 | [Measured performance](#measured-performance-on-20-s-clean-and-68-s-technical-audio) | Yes |
| OQ-MOD2 | Retain linear downsampling in `speech.ReadWAVAudio` while `parec` capture stays 16 kHz mono. | 2026-09-18 | [Measured performance](#measured-performance-on-20-s-clean-and-68-s-technical-audio) | Yes |
| OQ-MOD3 | Designer decision (owner may overturn): retain `whisper-base.en` as `config.DefaultModel` (Option A). Shipped `advanced.chunking = "auto"` (`ChunkingTranscriber`) already mitigates 30 s boundary drops, while `whisper-base.en` keeps download size (141 MiB vs. 460 MiB archive / ~900 MiB unpacked), peak RSS (374 MB CPU / 132 MB GPU host vs. 1.90 GB), and 68 s latency (4.09 s CPU / 1.00 s Vulkan GPU vs. 10.25 s CPU-only) far lower, with 0.0% 20 s WER (vs. 1.8%) and tied 11.3% 68 s WER. Reject switching the default to `parakeet-tdt-0.6b-v2` (Option B), keeping it as a one-line opt-in long-form transducer alternative (3.6% 68 s CER). | 2026-12-18 | [Contenders and trade-offs](#contenders-and-trade-offs), [Default-model contract](#default-model-contract-non-goals-and-what-done-looks-like) | Partial (`config.DefaultModel` already `whisper-base.en`; `choosing-a-model.md` note pending) |
