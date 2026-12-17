---
title: "Ongoing Work: mavor Roadmap"
author: "Matthew Schulkind"
date: 2026-12-17
status: in-review
tags: [roadmap, benchmarks, doctor, models, gpu, sherpa, whisper, release]
summary: "Prioritized roadmap for mavor: consumer/portfolio tickets, core dictation reliability and packaging, and deferred long-term boundaries."
---

# `mavor` Roadmap

**Reconciled:** 2026-12-17

This page owns priority order and release sequencing across `mavor`, consumer requests, and portfolio hygiene. Each linked document owns its own stage, next step, and open questions.

Ordering basis: consumer unblocks and release/operational hygiene first, then core dictation reliability and open architectural rulings, then deferred platform work.

## Consumer & Portfolio Priorities

1. [Batch word-timestamp CLI for `explainers` (`MAVOR-21`)](design/batch-word-timestamp-cli.md) — unblocks multi-take voiceover editing in `explainers` with `mavor transcribe <audio> --json --word-timestamps`.

2. Adopt exact-commit pre-tag release gate and `CHANGELOG.md` (`MAVOR-4`) — aligns `mavor` with portfolio release safety before the next release tag.
   Add `CHANGELOG.md`, `scripts/release-version.sh`, `scripts/changelog-section.sh`, `scripts/test-changelog-section.sh`, `.github/workflows/release-request.yml`, and `docs/reference/release-process.md`, and update `Justfile` and CI/release workflows until `oss-audit --checks rel-gate` reports 9/9.

3. Automate or ship `crisp-asr` install for `mavor setup` and `doctor --fix` (`MAVOR-1`) — removes manual host setup for `cohere-transcribe-2.0-nano` and other CrispASR models.
   Wire `crisp-asr` installation/resolution into `mavor setup` and `mavor doctor --fix` with clear diagnostics when missing.

4. Trim root `AGENTS.md` to <=4-6 KB (`MAVOR-3`) — cuts per-session and `tillr` lane token overhead across every run.
   Move detailed CLI, directory, and benchmark reference tables into on-demand `docs/` while keeping always-needed invariants and pointers in root `AGENTS.md`.

5. Good-citizen CLI hygiene (`MAVOR-2`) — caps benchmark cache growth and aligns `mavor` with portfolio CLI conventions.
   Expose `paths --json` and `gc` (with size/age/keep-N caps for `~/.cache/mavor-bench`), and verify `goldfish check --level 2 --good-citizen`.

## Core Dictation, Reliability & Packaging

6. [Paste restoration safety](design/paste-restoration-safety.md) — replaces timed clipboard restoration guesses with read-receipts.

7. [Default model selection for long-form prompts](design/llm-oriented-model-selection.md) — decides whether `whisper-base.en` remains default or `parakeet-tdt-0.6b-v2` replaces it.

8. [Graduate incremental authoritative final recognition](design/incremental-final-transcription.md) — graduate the verified `final_mode` lifecycle docs into `docs/reference/` before widening model eligibility.

9. [Packaging & distribution: Vulkan GPU and arm64 releases](design/packaging-and-distribution.md) — resolves whether `mavor` ships Vulkan `whisper.cpp` or `linux/arm64` release artifacts.

10. Feed measured RTF numbers back into the model catalog — replaces placeholder `MeasuredRTF` tiers with values from `docs/reports/model-benchmarks.md` so `mavor models list --verbose` reports measured speedups.

11. Fix `formatFileSize` labeling MiB as `"MB"` — updates size formatting in `cmd/mavor` to report `MiB`/`GiB` accurately (or use base-1000) and updates affected CLI tests.

12. Investigate larger Whisper models returning worse text than `base.en` — compare `whisper-cli` vs upstream behavior on `whisper-medium.en` and `whisper-large-v3` to fix truncation/looping on short clips.

13. Add remaining `mavor doctor` checks and catalog-vs-upstream comparison — surface stale config/unit warnings and check catalog entries against upstream model releases.

14. Add language selection for multilingual models — expose `[speech]` / CLI language configuration for multilingual Whisper, Canary, and SenseVoice models.

## Deferred / Long-Term Boundaries

15. [Dictation workflow follow-ups](planning/dictation-workflows.md) — holds deferred CLI/IPC workflow questions.

16. [Active-application output routing](design/active-application-output-routing.md) — deferred while universal dual-buffer paste covers terminal and GUI targets.

17. [GNOME synthetic typing research](design/porting-to-gnome.md) — blocked behind a RemoteDesktop portal `persist_mode=2` spike.

18. [macOS port feasibility](design/porting-to-macos.md) — blocked on Apple Developer Program ownership.

19. [AOT-compiled runtimes (ExecuTorch / IREE)](design/next-gen-runtimes-executorch-iree.md) — frozen unless CPU/GPU sherpa and whisper models fail latency targets.
