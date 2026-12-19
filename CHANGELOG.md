# Changelog

What changed in each release of mavor, newest first.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

## [0.7.1] - 2026-12-19

This release fixes trailing-silence hallucinations in incremental final mode and aligns PyPI publishing with the pre-tag release gate.

### Fixed

**Drop pure-silence trailing segments in incremental final mode.** `FinalSegments` no longer sends a pure-silence trailing sliver to the model after a pause-triggered segment flush, preventing hallucinated `"Thank you."` or `"Okay."` endings.

**Dispatch PyPI `publish.yml` from `release-request.yml`.** Switched `.github/workflows/publish.yml` to `workflow_dispatch` and wired `release-request.yml` to dispatch it alongside `release.yml` so `GITHUB_TOKEN`-created tags publish the PyPI wheel automatically.

## [0.7.0] - 2026-12-18

This release adds headless batch word-timestamp transcription, opt-in active-window output routing, automated CrispASR and pinned Vulkan `whisper.cpp` setup, and the exact-commit pre-tag release gate.

### Added

**Headless batch transcription with word-level timestamps.** Added `mavor transcribe` and `WordTranscriber` across `whisper-cli`, `whisper-server`, `sherpa-onnx`, and chunked recordings for batch subtitling and alignment workflows.

**Opt-in active-window output routing.** Added `[[output.rules]]` with Sway/wlroots window-tree matching so `mavor` can pick `type`, `paste`, or `copy` per focused application.

**Automated CrispASR and pinned Vulkan `whisper.cpp` setup.** `mavor setup` and `mavor doctor --fix` now auto-install pinned CrispASR (`v0.8.57`) and build pinned static Vulkan `whisper.cpp` (`v1.9.2`) into `$XDG_DATA_HOME/mavor/` with upfront prerequisite checks and `~/.local/bin` symlinks (no `sudo cp`).

**Good-citizen CLI hygiene and model catalog updates.** Added `mavor paths --json`, `mavor gc` cache caps, and `__schema` discovery; added `parakeet-tdt-0.6b-v2` as an opt-in long-form transducer; and populated measured RTF values in `mavor models list --verbose`.

**Exact-commit pre-tag release gate.** Added `CHANGELOG.md` validation, `tools/release-gate`, `.github/workflows/release-request.yml`, and `just release` to verify clean CI proof before tagging.

### Fixed

**Shield `wl-copy` from a full `/tmp` and surface output errors.** Clipboard output no longer fails silently when `/tmp` is full, and output dispatch errors reach the caller.

**Label binary file sizes accurately.** Updated size formatting in `cmd/mavor` to report `B`, `KiB`, `MiB`, and `GiB` rather than labeling MiB as `MB`.

## [0.6.0] - 2026-12-11

This release adds the CrispASR and llama.cpp inference backends, turns on `auto` final transcription by default, and parallelizes audio ducking with capture startup.

### Added

**Run CrispASR and llama.cpp models locally.** Added the CrispASR engine (including Cohere Transcribe 2, Qwen3-ASR 1.7B, Gemma 4 E2B, Nemotron 3.5, Kyutai STT 1B, and Voxtral 4B Realtime GGUF models) with live WebSocket streaming, plus a llama.cpp inference engine for Granite Speech and Voxtral. `mavor-bench` now measures per-process RAM and GPU VRAM across backends.

**Expand the sherpa-onnx model catalog.** Bumped sherpa-onnx to v2.0.3 and added Parakeet Ultra, Redux, and 110M, Moonshine v2, and Qwen3-ASR.

**Identify the running build at startup.** The daemon startup log now records the running build's version, commit, and build time.

### Changed

**Default `final_mode` to `auto` with chunk-aligned live segments.** Incremental final transcription now runs by default during capture, with incremental segments enabled for all offline catalog models.

**Parallelize audio ducking with capture start and restore.** Media ducking and restoration run concurrently with recording startup and teardown instead of blocking the capture boundary.

### Fixed

**Harden daemon startup, doctor checks, and `just deploy`.** The daemon avoids a full `/tmp`, detects premature recorder exits, preserves failed WAVs for inspection, and stops crash-looping on permanent startup errors. `mavor doctor` fails when the systemd unit is in a failed state and warns when another `mavor` binary shadows `~/.local/bin/mavor` on `PATH`, while `just deploy` checks build dependencies upfront and installs CrispASR when configured.
