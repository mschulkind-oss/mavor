---
title: "How should mavor package GPU acceleration and arm64 releases?"
author: "Matthew Schulkind"
date: 2026-12-17
status: in-review
stage: DESIGN
next: "Rule OQ-PKG1 (Vulkan whisper.cpp packaging) and OQ-PKG2 (linux/arm64 releases)"
tags: [packaging, distribution, gpu, vulkan, whisper, crisp-asr, arm64, release]
summary: "Evaluates whether mavor should package or automate Vulkan-enabled whisper.cpp builds and whether releases should add linux/arm64 artifacts."
vantage:
  status-chip: true
---

# How should mavor package GPU acceleration and arm64 releases?

**Status:** 2026-12-17. Audited against `6ba1212`. Releases ship `linux/amd64` only with CPU-only `whisper-cpp` dependencies; `crispasr` Vulkan/CPU auto-install is already built.

> **In short.** Packaging Vulkan `whisper.cpp` and publishing `linux/arm64` archives are independent distribution-scope choices: `mavor` already automates Vulkan GPU setup for `crispasr` and already vendors `arm64` `sherpa-onnx` shared objects, so both decisions turn on maintenance budget rather than technical feasibility.

**Why it matters.** Today `mavor doctor --fix` attempts an unpinned, prerequisite-incomplete Vulkan `whisper.cpp` source build on Ubuntu/Debian/Fedora while Arch and Homebrew install CPU-only packages, and `arm64` Linux users cannot install any release tarball, Homebrew formula, or PyPI wrapper.

**The shape.** A pure `(GOOS, GOARCH)` target-resolution layer for runtime and release artifacts, a single-writer release publisher for GitHub Releases / `checksums.txt` / Homebrew, and explicit preflighted behavior instead of silent broken source builds.

**Cost.** Owning Vulkan `whisper.cpp` packaging adds a C++/Vulkan build and release surface; adding `linux/arm64` adds a second build target and multi-arch archive assembly to the release workflow.

**Start at [What exists today](#what-exists-today)** — the current tree already diverges from the original roadmap assumptions.

**Needs your ruling:** [OQ-PKG1](#OQ-PKG1), [OQ-PKG2](#OQ-PKG2).

**Reads with:** [`model-benchmarks.md`](../reports/model-benchmarks.md) (measured Vulkan vs. CPU numbers), [`release-process.md`](../reference/release-process.md) (exact-commit pre-tag release gate), [`choosing-a-model.md`](../choosing-a-model.md) (model trade-offs and host-RAM drop).

---

## The verdict

**Designer recommendations** *(awaiting owner ruling on [OQ-PKG1](#OQ-PKG1) and [OQ-PKG2](#OQ-PKG2); the owner may overturn either)*:

- **P1 — Keep `mavor` out of the `whisper.cpp` packaging business unless Whisper GPU demand justifies it.** Lean toward Option A on [OQ-PKG1](#OQ-PKG1): keep `mavor`'s `whisper.cpp` dependency CPU-only, remove the broken unpinned Vulkan auto-build in `cmd/mavor/doctor.go`, and direct GPU users to `crispasr` (which `mavor setup` already installs prebuilt with Vulkan) or a manual Vulkan `whisper.cpp` build.
- **P2 — Defer `linux/arm64` until requested, then build natively.** Lean toward Option A on [OQ-PKG2](#OQ-PKG2) (defer until an `arm64` user asks), and use native `ubuntu-24.04-arm` builds feeding one publish job (Option B) once requested rather than unverified cross-compilation.

## What exists today

Audited against `6ba1212`:

| Surface | Current state | Source |
| :--- | :--- | :--- |
| **Release tarball & Homebrew** | `linux/amd64` only, `CGO_ENABLED=1`. Bundles `mavor`, `libonnxruntime.so`, and `libsherpa-onnx-c-api.so`; rewrites `RUNPATH` to `$ORIGIN:$ORIGIN/../lib`. Homebrew depends on `homebrew/core` `whisper-cpp` (CPU-only Linux bottle), `wl-clipboard`, and `wtype`. | [`.goreleaser.yaml`](../../.goreleaser.yaml), [`.github/workflows/release.yml`](../../.github/workflows/release.yml), [`scripts/fix-rpath.sh`](../../scripts/fix-rpath.sh) |
| **PyPI wrapper** | Pure-Python wheel that downloads `mavor_<ver>_linux_amd64.tar.gz` on first run. Explicitly exits with a build-from-source message on `aarch64`/`arm64` instead of 404ing. | [`dist/pypi/src/mavor/cli.py`](../../dist/pypi/src/mavor/cli.py), [`.github/workflows/publish.yml`](../../.github/workflows/publish.yml) |
| **`sherpa-onnx` shared objects** | `sherpa-onnx-go-linux/v2` vendors CPU-only `libonnxruntime.so` and `libsherpa-onnx-c-api.so` (no GPU execution providers) for `x86_64-unknown-linux-gnu`, `aarch64-unknown-linux-gnu`, and `arm-unknown-linux-gnueabihf`. Staging script hardcodes `x86_64-unknown-linux-gnu`. | [`scripts/sherpa-libs.sh`](../../scripts/sherpa-libs.sh) |
| **CrispASR installer** | `mavor setup` and `mavor doctor --fix` download pinned `v0.8.57` archives into `$XDG_DATA_HOME/mavor/crispasr` and symlink `~/.local/bin/crispasr`: Vulkan first on `linux/amd64` with CPU fallback when `libvulkan.so.1` fails verification; `crispasr-linux-arm64.tar.gz` on `linux/arm64`. | [`cmd/mavor/crispasr_setup.go`](../../cmd/mavor/crispasr_setup.go) |
| **`whisper.cpp` setup & doctor** | Inconsistent across distros: Arch installs CPU-only `whisper-cpp` via `pacman`; Ubuntu/Debian/Fedora install `cmake`/`git`/compiler and call `buildWhisperCpp()`, which clones unpinned `HEAD` from `ggerganov/whisper.cpp`, runs `cmake -DGGML_VULKAN=ON` without installing `glslc`, Vulkan headers, or SPIR-V headers (failing on clean machines), copies only `whisper-cli` and `whisper-server` without `-DBUILD_SHARED_LIBS=OFF` or shared `libggml`/`libwhisper` libraries, and attempts `sudo cp` to `/usr/local/bin/`. `just bench-gpu-build` pins `v1.9.2` from `ggml-org/whisper.cpp`. | [`cmd/mavor/doctor.go`](../../cmd/mavor/doctor.go#L361-L509), [`Justfile`](../../Justfile#L304-L326) |
| **GPU diagnostics** | Probes actual loaded backends (`whisper-cli` startup output + `ldd` fallback) and `/dev/dri/renderD*` nodes; refuses to report GPU acceleration when only CPU backends loaded. | [`cmd/mavor/gpu.go`](../../cmd/mavor/gpu.go) |

## Vulkan `whisper.cpp` vs. CPU-only packaging

Measured in [`model-benchmarks.md`](../reports/model-benchmarks.md) (`8b6b929`, 2026-09-18, AMD RX 9060 XT RADV, 20.00 s clip, 6 threads, same Vulkan-built `whisper-cli` with and without `-ng`):

| Model | CPU (`-ng`) | Vulkan GPU | Speed-up | Host RAM (CPU → GPU) |
| :--- | ---: | ---: | ---: | :--- |
| `whisper-base.en` | 1.85 s | 544 ms | 3.4× | 327 MB → 119 MB |
| `whisper-small.en` | 5.38 s | 849 ms | 6.3× | 799 MB → 145 MB |
| `whisper-distil-large-v3` | 14.16 s | 2.36 s | 6.0× | 1.66 GB → 204 MB |
| `whisper-large-v3-turbo` | 13.75 s | 3.07 s | 4.5× | 1.81 GB → 204 MB |
| `whisper-medium.en` | 11.58 s | 4.83 s | 2.4× | 2.07 GB → 172 MB |
| `whisper-large-v3` | 21.65 s | 11.91 s | 1.8× | 3.86 GB → 204 MB |

Two facts bound [OQ-PKG1](#OQ-PKG1):

1. **The default model does not need a GPU.** `whisper-base.en` already runs at 10.8× real time on CPU (and 1.03 s warm via `whisper-server`). GPU acceleration matters primarily for `whisper-small.en` and larger models, where host RAM also drops 5–19× because weights move to VRAM.
2. **The current `buildWhisperCpp()` path is broken regardless of the ruling.** Whichever option [OQ-PKG1](#OQ-PKG1) selects, `cmd/mavor/doctor.go` must stop running an unpinned clone with missing Vulkan build prerequisites and silent `sudo cp`:
   - **Under Option A (CPU-only):** `mavor setup` and `doctor --fix` install or instruct CPU `whisper-cli` consistently across distros, never attempt a Vulkan source build, and keep `mavor doctor` pointing GPU users at `crispasr` or manual Vulkan `whisper.cpp` builds.
   - **Under Option B (Ship or automate Vulkan `whisper.cpp`):** `mavor` owns either a pinned, checksum-verified Vulkan `whisper.cpp` archive installed into `$XDG_DATA_HOME/mavor/whisper/` (mirroring [`crispasr_setup.go`](../../cmd/mavor/crispasr_setup.go)'s pure target resolution + verify-before-activate shell) or a pinned `ggml-org/whisper.cpp` source build gated by an upfront prerequisite check (`cmake`, `ninja`, `glslc`, Vulkan headers, SPIR-V headers) that installs only under `$XDG_DATA_HOME` / `~/.local/bin` without `sudo`.

## `linux/arm64` release artifacts

Because `sherpa-onnx-go-linux/v2` already vendors `aarch64-unknown-linux-gnu` shared objects, `linux/arm64` is a release-pipeline and target-mapping decision rather than a Go code port.

### Pure decision vs. effectful shell and one-writer rules

- **Pure target resolution:** A single pure mapping translates `(GOOS, GOARCH)` to:
  1. The `sherpa-onnx` library subdirectory (`amd64` → `x86_64-unknown-linux-gnu`, `arm64` → `aarch64-unknown-linux-gnu`).
  2. The release archive name (`mavor_<ver>_linux_<arch>.tar.gz`).
  3. The PyPI wrapper's `platform.machine()` table (`x86_64`/`amd64` → `amd64`, `aarch64`/`arm64` → `arm64` if enabled).
  Unsupported OS/arch values fail immediately with a plain error; no component guesses or falls back to another architecture.
- **Effectful build and staging:** `scripts/sherpa-libs.sh` accepts the target `GOARCH` (defaulting to `go env GOARCH`), verifies both `.so` files exist for that arch before copying, and `scripts/fix-rpath.sh` rewrites and verifies `RUNPATH == $ORIGIN:$ORIGIN/../lib` on every built binary.
- **One writer for release publication:** Under [`release-process.md`](../reference/release-process.md), **one** job in `.github/workflows/release.yml` owns writing the GitHub Release, `checksums.txt`, and `Formula/mavor.rb` in `mschulkind-oss/homebrew-tap` (with `GITHUB_RUN_ATTEMPT == 1` rerun refusal).
  - If [OQ-PKG2](#OQ-PKG2) chooses **Option B (native `ubuntu-24.04-arm` runner)**, parallel native build jobs (`ubuntu-latest` for `amd64`, `ubuntu-24.04-arm` for `arm64`) run with `contents: read` and no `HOMEBREW_TAP_TOKEN`; each compiles, rewrites `RUNPATH`, executes `mavor version` as a native smoke test, and uploads its staged directory artifact. One downstream publish job holds `contents: write` and `HOMEBREW_TAP_TOKEN`, enforces `GITHUB_RUN_ATTEMPT == 1`, and consumes both artifacts to emit a single `checksums.txt`, a single GitHub Release, and a single multi-arch `Formula/mavor.rb`.
  - `.github/workflows/publish.yml` remains the sole writer for PyPI (one pure-Python wheel).
- **Triggers and existing state:**
  - `mavor doctor` is strictly read-only, and `mavor daemon` / `mavor start` never download or compile runtime binaries. Only `mavor setup` and `mavor doctor --fix` install or repair runtimes.
  - Existing user-installed `whisper-cli` / `whisper-server` binaries on `$PATH` (including `/usr/local/bin` or `~/.local/bin`) are preserved and respected unless `--force` is passed to `mavor setup`, and `mavor` never writes to `/usr/local/bin` via `sudo cp`. Existing PyPI wrapper caches continue to verify all three files (`mavor`, `libonnxruntime.so`, `libsherpa-onnx-c-api.so`) before `exec`.

## Failure modes, invariants, and non-goals

- **Degenerate inputs & failure paths:**
  - **Missing `libvulkan.so.1` or `/dev/dri/renderD*`:** GPU probe reports the exact missing library or render node; `mavor` never claims GPU acceleration when only CPU backends loaded.
  - **Missing arch `.so` in `sherpa-onnx-go-linux`:** `scripts/sherpa-libs.sh` aborts the build before archive creation; never ships a binary without matching-arch `libonnxruntime.so` and `libsherpa-onnx-c-api.so`.
  - **`RUNPATH` leak after link:** `scripts/fix-rpath.sh` verifies the exact `RUNPATH` string and fails the build if a host module-cache path remains.
  - **Unsupported OS/arch in PyPI wrapper:** Exits non-zero with a clear message before issuing any HTTP request (never a raw 404).
  - **Partial release failure:** Preserves [`release-process.md`](../reference/release-process.md) — never deletes/moves a tag or reruns `release.yml`; inspect read-only.
- **Forbidden behavior:**
  - Never run an unpinned `git clone` or unpreflighted `sudo cp` during `mavor setup` or `doctor --fix`.
  - Never allow two parallel CI jobs to race on publishing the GitHub Release, `checksums.txt`, or `Formula/mavor.rb`.
  - Never silently ship an unexecuted cross-compiled binary and represent it as verified.
- **Non-goals:**
  - CUDA or ROCm/HIP packaging (Vulkan is the single cross-vendor Linux GPU backend).
  - GPU execution providers for `sherpa-onnx` (upstream Go module is CPU-only).
  - `linux/armv7`, macOS (see [`porting-to-macos.md`](porting-to-macos.md)), or Windows release artifacts.
  - Distro-native `.deb`, `.rpm`, or AUR packages.

## Alternatives considered

- **Bundle `whisper-cli` inside every `mavor` release tarball.** *Rejected:* bloats every archive with C++/ggml shared libraries even for `sherpa-onnx` and `crispasr` users, and couples `mavor` releases to `whisper.cpp` ABI churn.
- **Build custom GPU-enabled ONNX Runtime `.so`s for `sherpa-onnx`.** *Rejected:* far heavier maintenance burden than Vulkan `whisper.cpp`, and `crispasr` already covers GPU inference.
- **Cross-compile `linux/arm64` with `aarch64-linux-gnu-gcc` on `ubuntu-latest` (with or without QEMU user-mode smoke tests).** *Rejected:* without execution on real arm64 hardware it ships an unverified binary, and QEMU user-mode adds emulator fragility when GitHub provides native `ubuntu-24.04-arm` runners.

## Risks

| Risk | Mitigation |
| :--- | :--- |
| `buildWhisperCpp()` fails on clean Ubuntu/Fedora installs today | Remove or replace it immediately once [OQ-PKG1](#OQ-PKG1) is ruled. |
| `ubuntu-24.04-arm` runner availability or queue time in `release.yml` | Only add if [OQ-PKG2](#OQ-PKG2) chooses B; keep `ci.yml` `amd64`-only unless arm64 CI is explicitly requested. |
| Future `sherpa-onnx-go-linux` update renames `aarch64-unknown-linux-gnu` | `scripts/sherpa-libs.sh` asserts both `.so` files exist for the target `GOARCH` and fails the build loudly. |
| Archive name drift between GoReleaser and `dist/pypi/src/mavor/cli.py` | Keep `mavor_<ver>_<os>_<arch>.tar.gz` as one shared contract covered by unit tests. |

## What done looks like

- **After [OQ-PKG1](#OQ-PKG1) is ruled:** `mavor setup` and `mavor doctor --fix` behave consistently across Arch, Ubuntu/Debian, and Fedora with no unpinned clone or broken `-DGGML_VULKAN=ON` failure; `mavor doctor` truthfully reports loaded backends and actionable next steps.
- **After [OQ-PKG2](#OQ-PKG2) is ruled:**
  - If **A:** `.goreleaser.yaml`, `dist/pypi/src/mavor/cli.py`, and release docs state the `linux/amd64`-only policy as a settled decision rather than an open question.
  - If **B:** a tagged release publishes both `mavor_<ver>_linux_amd64.tar.gz` and `mavor_<ver>_linux_arm64.tar.gz` under one `checksums.txt`, one multi-arch `Formula/mavor.rb`, and a PyPI wrapper that resolves `aarch64`/`arm64` cleanly.

---

## Open Questions

1. 💬 **OQ-PKG1: Should `mavor` ship or automate a Vulkan `whisper.cpp` build for GPU users?**

   A user installs `mavor` and selects `whisper-medium.en` or `whisper-large-v3`. Today Arch and Homebrew install CPU-only `whisper-cli`, while Ubuntu/Debian/Fedora `mavor doctor --fix` runs an unpinned Vulkan source build missing Vulkan headers and `glslc`. Deciding whether `mavor` owns Vulkan `whisper.cpp` distribution sets `setup`, `doctor --fix`, and release scope.

   - **A — Keep `whisper.cpp` CPU-only and remove the broken auto-build.** Releases stay small; GPU users rely on `crispasr` (auto-installed with Vulkan) or manual Vulkan builds.
   - **B — Own Vulkan `whisper.cpp` setup (pinned asset or preflighted build).** Large Whisper models run on GPU out of the box, at the cost of a Vulkan packaging pipeline.

   <!-- vantage: question id=OQ-PKG1 leaning="A (Keep whisper.cpp CPU-only) — crispasr already ships prebuilt Vulkan GPU support, and removing the broken auto-build avoids maintaining a second C++/Vulkan packaging pipeline unless Whisper GPU demand justifies it." -->

   _Leaning:_ A (Keep `whisper.cpp` CPU-only) — `crispasr` already ships prebuilt Vulkan GPU support, and removing the broken auto-build avoids maintaining a second C++/Vulkan packaging pipeline unless Whisper GPU demand justifies it.

   **Answer:**
   > _(empty — fill in when decided)_

2. 💬 **OQ-PKG2: Should releases add `linux/arm64` artifacts now or defer until requested?**

   An `arm64` Linux user wants to install `mavor` via Homebrew, PyPI, or a release tarball. Today `.goreleaser.yaml` publishes `linux/amd64` only because cgo cross-compilation from `amd64` fails without a cross toolchain, though `sherpa-onnx-go-linux` already vendors `aarch64` shared objects. Unverified cross-compilation is already excluded, leaving the release-scope choice.

   - **A — Keep `linux/amd64` only until requested.** Zero extra CI or release-assembly maintenance; `arm64` users build from source.
   - **B — Add a native `ubuntu-24.04-arm` build job feeding one publish job.** Produces a smoke-tested `arm64` tarball, multi-arch Homebrew formula, and `arm64` PyPI resolution.

   <!-- vantage: question id=OQ-PKG2 leaning="A (Keep linux/amd64 only until requested) — avoids maintaining a second release runner and multi-arch publish job until an arm64 user asks; use native ubuntu-24.04-arm when added." -->

   _Leaning:_ A (Keep `linux/amd64` only until requested) — avoids maintaining a second release runner and multi-arch publish job until an `arm64` user asks; use native `ubuntu-24.04-arm` when added.

   **Answer:**
   > _(empty — fill in when decided)_
