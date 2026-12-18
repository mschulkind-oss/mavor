---
status: accepted
stage: DECIDED
planning-actions: none
depends-on:
  - llm-oriented-model-selection.md
next: "Implement Task s1 (document parakeet-tdt-0.6b-v2 as the opt-in long-form transducer alternative in docs/choosing-a-model.md)"
---

# Plan: LLM-oriented model selection and long-form transducer guidance

**Status:** 2026-12-18. Completed against the tree, written against `bb0475b`.
**Design:** [`llm-oriented-model-selection.md`](llm-oriented-model-selection.md).

**Precedence:**
1. The design doc wins on behavior. If this plan implies different behavior, the plan is wrong.
2. The tree wins on fact — cosmetic drift only (moved line, renamed helper with the same role). Follow the tree and note it in the report and commit.
3. This plan is advice and is the first thing to be wrong. Never twist code or docs to match the plan.

**Stop and report (do not commit)** when any non-cosmetic assumption breaks: the owner overturned [`OQ-MOD3`](llm-oriented-model-selection.md#decision-ledger) to Option B (`parakeet-tdt-0.6b-v2`), a named file is dirty with unrelated work, `config.DefaultModel` is no longer `"whisper-base.en"`, the change requires files outside the task's fence, or an unrelated gate fails outside the task's scope.

## Map

| Path | Change |
| :--- | :--- |
| [`docs/choosing-a-model.md`](../choosing-a-model.md) | Add `parakeet-tdt-0.6b-v2` as the opt-in long-form English / LLM-prompt transducer alternative in `## Historical short-clip recommendations` (`~line 143-151`) and expand `### parakeet-tdt-0.6b-v2, beside the v3 that was already there` (`~line 512-529`) with 68 s technical-prompt trade-offs and `advanced.chunking = "auto"` context |
| [`docs/design/llm-oriented-model-selection.md`](llm-oriented-model-selection.md) | Task s1: mark [`OQ-MOD3`](llm-oriented-model-selection.md#decision-ledger) `Built` as `Yes` and stamp `stage: BUILT`; Task s2: delete at graduation |
| [`docs/design/llm-oriented-model-selection-plan.md`](llm-oriented-model-selection-plan.md) | Task s1: stamp `stage: BUILT`; Task s2: delete at graduation |
| [`docs/roadmap.md`](../roadmap.md) | Task s1: update item 7 (`~line 38`) to reflect the settled default awaiting graduation; Task s2: remove item 7 at graduation |
| [`docs/design/porting-to-macos.md`](porting-to-macos.md) | Task s2: repoint the compacted [`OQ-MOD3`](llm-oriented-model-selection.md#decision-ledger) link (`~line 1313`, already dead since compaction in `bb0475b`) to [`choosing-a-model.md`](../choosing-a-model.md) |
| [`docs/research/incremental-final-transcription.md`](../research/incremental-final-transcription.md) | Task s2: remove the link to the deleted design file (`~line 98`) at graduation |

## Reuse

- `config.DefaultModel` ([`internal/config/config.go`](../../internal/config/config.go#L32)), `config.Default()` ([`internal/config/config.go`](../../internal/config/config.go#L427)), and `(*Config).Resolve()` ([`internal/config/config.go`](../../internal/config/config.go#L490)) already set `"whisper-base.en"` — zero Go code changes are needed under [`OQ-MOD3`](llm-oriented-model-selection.md#decision-ledger) Option A.
- `ChunkingTranscriber` (`advanced.chunking = "auto"` in [`internal/speech/chunking.go`](../../internal/speech/chunking.go)) and [`internal/speech/chunking_e2e_test.go`](../../internal/speech/chunking_e2e_test.go) are already shipped and verify 30-second boundary retention for `whisper-base.en`.
- [`test/fixtures/llm_prompt_68s.wav`](../../test/fixtures/llm_prompt_68s.wav), [`test/fixtures/llm_prompt_68s.wav.txt`](../../test/fixtures/llm_prompt_68s.wav.txt), [`docs/reports/model-benchmarks-llm-prompt-68s.md`](../reports/model-benchmarks-llm-prompt-68s.md), and [`docs/reports/incremental-final-prototype.md`](../reports/incremental-final-prototype.md) are already landed and already linked from [`docs/choosing-a-model.md`](../choosing-a-model.md#L128-L139). Cite those exact figures rather than re-running benchmarks.

## Traps

- **Pre-existing dead roadmap anchors in [`docs/choosing-a-model.md`](../choosing-a-model.md).** `uvx vantage-check docs/choosing-a-model.md` currently reports three pre-existing `link/dead-section-anchor` errors (`:439`, `:581`, `:615`). **Constraint:** do not treat those three as regressions from Task s1 and do not expand Task s1's fence to rewrite unrelated roadmap anchors; confirm your edits introduce zero new `vantage-check` findings.
- **Generated benchmark reports are read-only.** [`docs/reports/model-benchmarks.md`](../reports/model-benchmarks.md) and [`docs/reports/model-benchmarks-llm-prompt-68s.md`](../reports/model-benchmarks-llm-prompt-68s.md) carry `status: generated` from `just bench`. **Constraint:** never hand-edit either report.
- **68 s wall times are BUSY-host cold-load floors, not release-to-final latencies.** [`docs/reports/model-benchmarks-llm-prompt-68s.md`](../reports/model-benchmarks-llm-prompt-68s.md#L36) ran under load average 5.84 → 12.59 and includes model load; warm after-stop figures (6.39–7.15 s for `parakeet-tdt-0.6b-v2`, 0.19 s for opt-in `segments` at 18.80% WER) come from [`docs/reports/incremental-final-prototype.md`](../reports/incremental-final-prototype.md). **Constraint:** keep both caveats explicit when quoting 68 s numbers so [`docs/choosing-a-model.md`](../choosing-a-model.md) stays consistent with lines 128–139.
- **Inbound links break when the design graduates.** [`docs/design/porting-to-macos.md`](porting-to-macos.md#L1313) links the compacted [`OQ-MOD3`](llm-oriented-model-selection.md#decision-ledger) anchor (already broken since compaction in `bb0475b`) and [`docs/research/incremental-final-transcription.md`](../research/incremental-final-transcription.md#L98) links [`llm-oriented-model-selection.md`](llm-oriented-model-selection.md). **Constraint:** Task s2 must update both in the same commit that deletes the design and plan.
- **Owner may overturn [`OQ-MOD3`](llm-oriented-model-selection.md#decision-ledger).** [`OQ-MOD3`](llm-oriented-model-selection.md#decision-ledger) is a designer decision (Option A: retain `whisper-base.en`). **Constraint:** if the owner overturns it to Option B (`parakeet-tdt-0.6b-v2`), stop and do not execute Task s1/s2 — that branch requires a new code-change plan covering `config.DefaultModel`, `mavor config init`, CLI empty-cache hints, `mavor setup`, `mavor doctor`, and tests.

## Tasks

### Task s1: Document `parakeet-tdt-0.6b-v2` as the opt-in long-form transducer alternative

- **After:** none
- **Seat:** docs
- **Waits on questions:** none
- **Criteria:**
  - **c1:** [`docs/choosing-a-model.md`](../choosing-a-model.md) adds a row in `## Historical short-clip recommendations` (`~line 143-151`) recommending `parakeet-tdt-0.6b-v2` for long-form technical / LLM-prompt dictation without 30-second Whisper windows, and expands `### parakeet-tdt-0.6b-v2, beside the v3 that was already there` (`~line 512-529`) with the 68 s benchmark comparison against `whisper-base.en`.
  - **c2:** The new prose states both sides honestly: `parakeet-tdt-0.6b-v2` gives native window-free TDT decoding, zero dropped phrases on the 68 s fixture, 11.3% WER, and lowest CER (3.6%), at the cost of CPU-only execution, 460 MiB archive (~900 MiB unpacked), 1.90 GB peak RSS, and 10.25 s busy-host cold wall (6.39–7.15 s warm after-stop); `whisper-base.en` stays the default because `advanced.chunking = "auto"` mitigates 30-second boundary drops while keeping download size (141 MiB), peak RSS (374 MB CPU / 132 MB GPU host), and 68 s latency (4.09 s CPU / 1.00 s Vulkan GPU) far lower.
  - **c3:** [`docs/design/llm-oriented-model-selection.md`](llm-oriented-model-selection.md) marks [`OQ-MOD3`](llm-oriented-model-selection.md#decision-ledger) `Built` as `Yes` and sets `stage: BUILT`; [`docs/design/llm-oriented-model-selection-plan.md`](llm-oriented-model-selection-plan.md) sets `stage: BUILT`; [`docs/roadmap.md`](../roadmap.md) item 7 (`~line 38`) reflects the settled default awaiting graduation.
- **Settled (do not re-open):**
  - `config.DefaultModel` remains `"whisper-base.en"` ([`OQ-MOD3`](llm-oriented-model-selection.md#decision-ledger) Option A, designer decision; owner may overturn).
  - `preview.source = "auto"` (`zipformer-streaming`), `advanced.final_mode = "after-stop"`, and `advanced.chunking = "auto"` do not change.
  - Switching to `parakeet-tdt-0.6b-v2` is a one-line opt-in (`model = "parakeet-tdt-0.6b-v2"` followed by `mavor setup`).
  - No GPU execution provider is added to `sherpa-onnx-go`.
- **Preconditions:** clean worktree on `bb0475b` (or descendant where `config.DefaultModel == "whisper-base.en"` and [`OQ-MOD3`](llm-oriented-model-selection.md#decision-ledger) remains Option A). Stop and report if [`OQ-MOD3`](llm-oriented-model-selection.md#decision-ledger) was overturned or any named file has unrelated edits.
- **Verification first:** confirm the gap in [`docs/choosing-a-model.md`](../choosing-a-model.md):

```bash
rg -n 'parakeet-tdt-0.6b-v2' docs/choosing-a-model.md
```

  Expected before edit: no match inside `## Historical short-clip recommendations` (`~line 143-151`), and `### parakeet-tdt-0.6b-v2, beside the v3 that was already there` (`~line 512-529`) only discusses the 20-second clip.
- **Change:**
  - [`docs/choosing-a-model.md`](../choosing-a-model.md):
    - In `## Historical short-clip recommendations` (`~line 143-151`), add a row for long-form technical / LLM-agent prompts pointing to `parakeet-tdt-0.6b-v2` (noting CPU-only, 1.90 GB peak RSS, native window-free TDT decoding, and link to `### parakeet-tdt-0.6b-v2, beside the v3 that was already there`).
    - In `### parakeet-tdt-0.6b-v2, beside the v3 that was already there` (`~line 512-529`), add a concise paragraph covering the 68 s technical fixture ([`model-benchmarks-llm-prompt-68s.md`](../reports/model-benchmarks-llm-prompt-68s.md), BUSY-host cold-load caveat) and warm after-stop timing ([`incremental-final-prototype.md`](../reports/incremental-final-prototype.md)), contrasting its native window-free TDT decoding and 3.6% CER against `whisper-base.en`'s smaller footprint, GPU support, and `advanced.chunking = "auto"` mitigation, plus the one-line opt-in (`model = "parakeet-tdt-0.6b-v2"` + `mavor setup`).
  - [`docs/design/llm-oriented-model-selection.md`](llm-oriented-model-selection.md): update frontmatter `stage: BUILT`, `next: "Graduate after review (delete design and plan, remove roadmap item 7, repoint inbound links)"`, and Decision Ledger [`OQ-MOD3`](llm-oriented-model-selection.md#decision-ledger) `Built` column to `Yes`.
  - [`docs/design/llm-oriented-model-selection-plan.md`](llm-oriented-model-selection-plan.md): update frontmatter `stage: BUILT` and `next: "Execute Task s2 (graduate design and plan, repoint inbound links)"`.
  - [`docs/roadmap.md`](../roadmap.md) (`~line 38`): update item 7 description so it states `whisper-base.en` is retained as default with `parakeet-tdt-0.6b-v2` documented as the opt-in long-form alternative, awaiting graduation.
- **Gates:**
  - `uvx vantage-check docs/design/llm-oriented-model-selection.md docs/design/llm-oriented-model-selection-plan.md docs/roadmap.md` (0 errors)
  - `uvx vantage-check docs/choosing-a-model.md` (only the 3 pre-existing dead roadmap anchor errors at `:439`, `:581`, `:615` — zero new findings)
  - `uvx vantage-check index`
  - `just check-ci`
- **Fences:** docs only (`docs/choosing-a-model.md`, `docs/design/llm-oriented-model-selection.md`, `docs/design/llm-oriented-model-selection-plan.md`, `docs/roadmap.md`); do not touch Go source files, `docs/reports/model-benchmarks*.md`, or `test/fixtures/` (tier-3).
- **Commit message:** `docs(models): document parakeet-tdt-0.6b-v2 as opt-in long-form transducer`
- **Report:** `rg` output before/after, `uvx vantage-check` output, `just check-ci` output, and any tree drift.

### Task s2: Graduate design and plan, and repoint inbound links

- **After:** s1
- **Seat:** docs
- **Waits on questions:** none
- **Criteria:**
  - **c1:** [`docs/design/llm-oriented-model-selection.md`](llm-oriented-model-selection.md) and [`docs/design/llm-oriented-model-selection-plan.md`](llm-oriented-model-selection-plan.md) are deleted.
  - **c2:** [`docs/roadmap.md`](../roadmap.md) removes item 7 (`Default model selection for long-form prompts`).
  - **c3:** [`docs/design/porting-to-macos.md`](porting-to-macos.md#L1313) and [`docs/research/incremental-final-transcription.md`](../research/incremental-final-transcription.md#L98) no longer link to the deleted design file, and `rg -n 'llm-oriented-model-selection' docs/` returns zero matches.
- **Settled (do not re-open):** [`docs/choosing-a-model.md`](../choosing-a-model.md) is the permanent home for model-selection guidance; no new file under `docs/reference/` is created for this decision.
- **Preconditions:** Task `s1` landed, `just check-ci` green, and the owner has not overturned [`OQ-MOD3`](llm-oriented-model-selection.md#decision-ledger). Stop and report if [`OQ-MOD3`](llm-oriented-model-selection.md#decision-ledger) was overturned.
- **Verification first:** locate every remaining inbound reference before deleting:

```bash
rg -n 'llm-oriented-model-selection' docs/
```

- **Change:**
  - Delete `docs/design/llm-oriented-model-selection.md` and `docs/design/llm-oriented-model-selection-plan.md`.
  - [`docs/roadmap.md`](../roadmap.md) (`~line 38`): remove item 7.
  - [`docs/design/porting-to-macos.md`](porting-to-macos.md#L1313): repoint the compacted [`OQ-MOD3`](llm-oriented-model-selection.md#decision-ledger) link to [`../choosing-a-model.md`](../choosing-a-model.md) (recording that `whisper-base.en` remains the Linux default).
  - [`docs/research/incremental-final-transcription.md`](../research/incremental-final-transcription.md#L98): replace the link to [`llm-oriented-model-selection.md`](llm-oriented-model-selection.md) with plain prose ("the earlier LLM selection draft") so historical research stays readable without a dead link.
- **Gates:**
  - `rg -n 'llm-oriented-model-selection' docs/` (zero matches)
  - `uvx vantage-check docs/roadmap.md docs/design/porting-to-macos.md docs/research/incremental-final-transcription.md`
  - `uvx vantage-check index`
  - `just done`
- **Fences:** docs only (`docs/design/llm-oriented-model-selection*.md`, `docs/roadmap.md`, `docs/design/porting-to-macos.md`, `docs/research/incremental-final-transcription.md`) (tier-3).
- **Commit message:** `docs(models): graduate llm-oriented-model-selection design`
- **Report:** zero-match `rg` output, `uvx vantage-check` output, and `just done` output.

## Ships with

- **Code and tests:** none under Option A (`config.DefaultModel = "whisper-base.en"`, `ChunkingTranscriber`, `internal/speech/chunking_e2e_test.go`, and `test/fixtures/llm_prompt_68s.wav` are already shipped and stay untouched).
- **Docs updated:** [`docs/choosing-a-model.md`](../choosing-a-model.md), [`docs/roadmap.md`](../roadmap.md), [`docs/design/porting-to-macos.md`](porting-to-macos.md) (inbound link), [`docs/research/incremental-final-transcription.md`](../research/incremental-final-transcription.md) (inbound link).
- **Surfaces:** none (no config keys, defaults, CLI flags, or help text change).
- **Cheap and the implementer's:** exact wording and table-cell phrasing in [`docs/choosing-a-model.md`](../choosing-a-model.md), as long as the settled figures, `advanced.chunking = "auto"` context, CPU-only / RAM / download trade-offs, and BUSY-host caveats remain accurate.
- **Stop and ask:** if the owner overturns [`OQ-MOD3`](llm-oriented-model-selection.md#decision-ledger) to Option B (`parakeet-tdt-0.6b-v2`), which switches `config.DefaultModel`, `mavor config init`, CLI empty-cache hints, `mavor setup`, and tests — stop and request a new code-change plan rather than improvising inside this docs-only plan.

## Don't

- Don't modify `config.DefaultModel`, `preview.source`, `advanced.final_mode`, or `advanced.chunking` — [`OQ-MOD3`](llm-oriented-model-selection.md#decision-ledger) retains `whisper-base.en` and Non-goals keep all other defaults fixed.
- Don't hand-edit [`docs/reports/model-benchmarks.md`](../reports/model-benchmarks.md) or [`docs/reports/model-benchmarks-llm-prompt-68s.md`](../reports/model-benchmarks-llm-prompt-68s.md) — both are generated by `just bench`.
- Don't delete [`docs/design/llm-oriented-model-selection.md`](llm-oriented-model-selection.md) inside Task s1 — keep the `BUILT` → graduate split so the Decision Ledger and Option B fallback contract remain intact until Task s2 graduates them.
- Don't present the 68 s BUSY-host cold-load wall times as quiet-host medians or release-to-final latencies.
