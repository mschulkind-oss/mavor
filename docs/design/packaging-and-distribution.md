---
status: in-review
stage: DESIGN
next: "Rule OQ-PKG1 (Vulkan GPU packaging) and OQ-PKG2 (arm64 releases)"
---

# How should mavor package GPU acceleration and arm64 releases?

**Status:** 2026-12-17 — extracted from `docs/roadmap.md` so both open packaging decisions have a proper owning design doc and decision ledger.

> **In short:** `mavor`'s release artifacts are currently `linux/amd64` with CPU-only `whisper-cli` (plus optional `crisp-asr`), leaving Vulkan `whisper.cpp` GPU acceleration and `linux/arm64` builds to manual source builds.

**Why it matters:** Larger Whisper models (`whisper-medium.en`, `whisper-large-v3`) are 7.8–9.3× faster on Vulkan GPU and use ~10× less host RAM, while `arm64` Linux machines cannot run the `amd64` tarball.

**Needs your ruling:** [`OQ-PKG1`](#OQ-PKG1), [`OQ-PKG2`](#OQ-PKG2)

---

## 1. Vulkan `whisper.cpp` vs. CPU-only packaging

Measured on an RX 9060 XT via Vulkan (same binary with and without `-ng`, see [`model-benchmarks.md`](../reports/model-benchmarks.md)):

| Model | CPU | Vulkan GPU | Speed-up |
| :--- | ---: | ---: | ---: |
| `whisper-base.en` | 1.49 s | 509 ms | 2.9× |
| `whisper-small.en` | 3.95 s | 757 ms | 5.2× |
| `whisper-medium.en` | 12.07 s | 1.55 s | 7.8× |
| `whisper-large-v3` | 23.10 s | 2.49 s | 9.3× |

Distro `whisper.cpp` packages are CPU-only; `just bench-gpu-build` builds a Vulkan-enabled binary from source in ~10 minutes.

## 2. `linux/arm64` release artifacts

Because `mavor` links `sherpa-onnx` via cgo, `GOOS=linux GOARCH=arm64 CGO_ENABLED=1` fails on an `amd64` GitHub runner without a cross toolchain. The `sherpa-onnx-go-linux` module already vendors `arm64` shared objects, so `.goreleaser.yaml` is `amd64`-only purely as a build-matrix choice.

---

## Open Questions

1. 💬 **OQ-PKG1: Should mavor ship or automate a Vulkan `whisper.cpp` build for GPU users?**

   A user installs `mavor` via Homebrew or a release tarball and selects `whisper-medium.en` or `whisper-large-v3` for higher accuracy. Today `mavor setup` installs CPU-only `whisper-cli`, so a 20-second dictation takes ~12 seconds on CPU unless they manually run `just bench-gpu-build` from a source checkout. Deciding whether `mavor` owns a Vulkan `whisper.cpp` distribution determines `mavor setup` and release artifact scope.

   - **A — Keep `mavor` CPU-only for `whisper.cpp` and document `crisp-asr` / `just bench-gpu-build` for GPU.** Releases stay small and dependency-free; GPU users rely on `crisp-asr` (`cohere-transcribe-2.0-nano`) or a manual Vulkan build.
   - **B — Ship or automate a Vulkan `whisper-cli` build in `mavor setup` / release tarballs.** Large Whisper models work out of the box on GPU, at the cost of maintaining a Vulkan build/packaging pipeline.

   <!-- vantage: question id=OQ-PKG1 leaning="A — keep whisper.cpp packaging CPU-only and point GPU users at crisp-asr (or manual Vulkan builds) unless Whisper GPU demand justifies the packaging burden." -->

   _Leaning:_ A — keep `whisper.cpp` packaging CPU-only and point GPU users at `crisp-asr` (or manual Vulkan builds) unless Whisper GPU demand justifies the packaging burden.

2. 💬 **OQ-PKG2: Should releases add `linux/arm64`, and via native runner or cross-compile?**

   An `arm64` Linux user wants to install `mavor` from a release tarball or Homebrew instead of cloning the repo and building with cgo. Today `.goreleaser.yaml` publishes `linux/amd64` only, because cgo cross-compilation from `amd64` fails without a cross C/C++ toolchain. Choosing between a native runner, cross-compiling, or waiting sets release workflow complexity.

   - **A — Keep `linux/amd64` only until an `arm64` user requests it.** Zero extra CI runner or cross-toolchain maintenance; `arm64` users build from source.
   - **B — Add a native `ubuntu-24.04-arm` release job.** Produces a natively compiled and tested `arm64` tarball with no cross-toolchain quirks, adding a second runner to `release.yml`.
   - **C — Install `aarch64-linux-gnu` cross-gcc in `release.yml`.** Keeps a single release runner, but ships a binary that cannot run smoke tests on the `amd64` build host.

   <!-- vantage: question id=OQ-PKG2 leaning="A until requested, then B (native ubuntu-24.04-arm runner) — avoids untested cross-compiled binaries." -->

   _Leaning:_ A until requested, then B (native `ubuntu-24.04-arm` runner) — avoids untested cross-compiled binaries.
