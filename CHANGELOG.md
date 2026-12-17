# Changelog

What changed in each release of mavor, newest first.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

### Fixed

**Shield `wl-copy` from a full `/tmp` and surface output errors.** Clipboard output no longer fails silently when `/tmp` is full, and output dispatch errors reach the caller.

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
