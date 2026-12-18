---
title: "Packaging and distribution — GPU runtimes and release artifacts"
status: accepted
stage: CURRENT
verified: 2026-12-18
verified_commit: 9d22190
covers:
  - cmd/mavor/whisper_setup.go
  - cmd/mavor/crispasr_setup.go
  - cmd/mavor/gpu.go
  - internal/speech/whisper_bin.go
  - .goreleaser.yaml
  - dist/pypi/src/mavor/cli.py
  - scripts/sherpa-libs.sh
  - scripts/fix-rpath.sh
tags: [packaging, distribution, gpu, vulkan, whisper, crisp-asr, arm64, release, reference]
summary: "As-built reference for mavor's runtime installation (pinned Vulkan whisper.cpp source builds and CrispASR archives), binary resolution, GPU backend diagnostics, and linux/amd64 release packaging across tarballs, Homebrew, and PyPI."
---

# Packaging and distribution — GPU runtimes and release artifacts

**Status:** Verified 2026-12-18 against `9d22190`.

`mavor` distributes a single `cgo`-linked `linux/amd64` binary together with
its `sherpa-onnx` shared objects as a self-contained directory unit, while
installing external GPU-capable speech runtimes (`whisper.cpp` and `crispasr`)
on demand into user-local directories during `mavor setup` and
`mavor doctor --fix`. Release publication is single-writer, and `linux/arm64`
release artifacts remain deferred until requested.

| Component | Lives in | Key symbols |
| :--- | :--- | :--- |
| Pinned Vulkan `whisper.cpp` builder and preflight | `cmd/mavor` | `ensureWhisperCpp`, `whisperInstaller`, `checkWhisperBuildPrereqs`, `whisperVulkanBuildPrereqs`, `whisperCMakeArgs`, `detectNixSPIRVPrefix` |
| User-local `whisper.cpp` binary resolution | `internal/speech` | `ResolveWhisperBinary` |
| CrispASR release archive installer | `cmd/mavor` | `ensureCrispASR`, `crispInstaller`, `crispASRTargets` |
| GPU backend and render-node diagnostics | `cmd/mavor` | `whisperGPUBackends`, `resolveWhisperBackends`, `parseLoadedBackends`, `detectGPUBackends` |
| Release archive and Homebrew formula definition | `.goreleaser.yaml`, `.github/workflows/release.yml` | `mavor` build, `default` archive, `brews` formula |
| Shared-object staging and `RUNPATH` rewriting | `scripts/` | [`scripts/sherpa-libs.sh`](../../scripts/sherpa-libs.sh), [`scripts/fix-rpath.sh`](../../scripts/fix-rpath.sh) |
| PyPI pure-Python download wrapper | `dist/pypi/src/mavor/` | `_target`, `_download`, `_cached_files`, `main` in [`cli.py`](../../dist/pypi/src/mavor/cli.py) |

**Reads with:** [`release-process.md`](release-process.md) (exact-commit
pre-tag release gate), [`repository-and-cli.md`](repository-and-cli.md)
(directory layout and build recipes), [`model-benchmarks.md`](../reports/model-benchmarks.md)
(measured Vulkan vs. CPU timings), [`choosing-a-model.md`](../choosing-a-model.md)
(model selection and host-RAM trade-offs).

---

## Principles and invariants

- **P1 — Own a pinned, preflighted Vulkan `whisper.cpp` setup.** Upstream
  `ggml-org/whisper.cpp` publishes source archives and container images rather
  than standalone Linux Vulkan binary tarballs, so `mavor setup` and
  `mavor doctor --fix` run a pinned, statically linked, preflighted Vulkan
  source build installed into user-local data and bin directories without
  `sudo`, while preserving existing `$PATH` binaries unless `--force` is
  passed.
- **P2 — Keep `linux/amd64`-only releases until requested.** `linux/arm64`
  release artifacts are deferred until an `arm64` user requests them. When
  added, releases must use native arm64 CI builds feeding a single publish job
  rather than unverified cross-compilation.
- **Directory-unit distribution.** `mavor` is always built with `cgo` enabled
  and dynamically links `sherpa-onnx` and ONNX Runtime. The binary and its two
  shared objects form one indivisible distribution unit; the binary's `RUNPATH`
  is rewritten and verified so it resolves libraries beside itself or in the
  sibling `lib/` directory with no build-host path leakage.
- **Strict trigger boundaries.** `mavor doctor` (without `--fix`) is strictly
  read-only. `mavor daemon` and `mavor start` never download or compile runtime
  binaries. Only `mavor setup` and `mavor doctor --fix` install or repair
  runtimes.
- **Respect existing user installs.** Existing `whisper-cli`, `whisper-server`,
  and `crispasr` executables already resolvable on `$PATH` or in user-local
  directories are preserved unless `--force` is passed to `mavor setup`.
  `mavor` never copies built binaries into `/usr/local/bin` via `sudo`.
- **One writer for release publication.** A single `goreleaser` job in
  [`.github/workflows/release.yml`](../../.github/workflows/release.yml) (guarded
  against reruns) owns writing the GitHub Release, checksums manifest, and
  Homebrew formula in `mschulkind-oss/homebrew-tap`.
  [`.github/workflows/publish.yml`](../../.github/workflows/publish.yml) is the
  sole writer for PyPI.
- **Truthful GPU reporting.** GPU diagnostics probe the backends a binary
  actually loaded at startup (falling back to dynamic linkage only for older
  builds that emit no backend-loading lines) and check render-node
  availability; `mavor` never reports GPU acceleration when only CPU backends
  loaded.

---

## Runtime setup and binary resolution

### Pinned Vulkan `whisper.cpp` source build

When the active configuration names a local Whisper model (main model or
preview companion) and no remote server URL is configured (`needsWhisperCpp` in
`cmd/mavor`), `mavor setup` and `mavor doctor --fix` ensure both `whisper-cli`
and `whisper-server` are available:

1. **System packages:** On Arch, Ubuntu/Debian, and Fedora, missing runtime
   tools (including Vulkan build prerequisites when `whisper-cli` is absent)
   are batched through the distro package manager (`installSystemPackages` and
   `whisperVulkanBuildPrereqs` in `cmd/mavor`).
2. **Existing-install check:** Unless `--force` is set, `whisperInstaller`
   checks `speech.ResolveWhisperBinary` for both `whisper-cli` and
   `whisper-server` and exits early if both resolve.
3. **Upfront preflight:** `checkWhisperBuildPrereqs` verifies the required CLI
   tools (`git`, `cmake`, `glslc`, and a C++ compiler) and header files (Vulkan
   and SPIR-V headers across standard include roots and `$VULKAN_SDK`) before
   cloning or compiling. Missing prerequisites abort immediately with a
   distro-specific install command.
4. **Isolated static Vulkan build:** `whisperInstaller` creates a private
   temporary work directory next to the install target (cleaned up on return),
   shallow-clones the pinned `whisper.cpp` tag, configures CMake with static
   linking and Vulkan enabled (using Ninja when available, and adding Nix
   SPIR-V header paths via `detectNixSPIRVPrefix` when `nix-build` is present),
   and builds `whisper-cli` and `whisper-server`.
5. **Verify before activate:** Both binaries are copied into a staging
   directory and verified by running `--help` (`verifyWhisperBinary`). Only
   after both pass does `replaceDir` swap the staged directory into the
   user-local install directory and `linkBinary` create symlinks in the
   user-local bin directory.

### Binary resolution order

`speech.ResolveWhisperBinary` in `internal/speech` resolves `whisper-cli` and
`whisper-server` in strict precedence order:

1. Standard `$PATH` lookup (`exec.LookPath`).
2. User-local bin directory (`~/.local/bin/<name>`).
3. `mavor`'s user-local whisper data directory (`$XDG_DATA_HOME/mavor/whisper/<name>`).

All runtime callers (`internal/speech` factory, subprocess runner, server
supervisor, `cmd/mavor` doctor, and GPU diagnostics) route through
`speech.ResolveWhisperBinary` so user-local installs work even when
`~/.local/bin` is not yet on `$PATH`.

### CrispASR runtime installer

When a configured model uses the CrispASR runtime and no remote server is set
(`needsCrispASR` in `cmd/mavor`), `ensureCrispASR` downloads a pinned upstream
release archive via `crispASRTargets`, verifies the extracted binary before
activating it into `$XDG_DATA_HOME/mavor/crispasr`, and symlinks
`~/.local/bin/crispasr`. On `linux/amd64`, it tries the Vulkan archive first
and falls back to the CPU archive if verification fails (for example, when
`libvulkan.so.1` is absent); on `linux/arm64`, it selects the arm64 archive.

### GPU backend diagnostics

`whisperGPUBackends` and `resolveWhisperBackends` in `cmd/mavor` inspect the
resolved `whisper-cli` binary by capturing its `--help` startup output and
`ldd` linkage:

- If startup output contains `load_backend:` lines, `parseLoadedBackends` is
  authoritative and filters out non-accelerator backends (`cpu`, `blas`).
- Only when startup output contains no `load_backend:` lines (older static
  builds) does `detectGPUBackends` inspect `ldd` linkage markers.

This prevents reporting a package that dynamically links `libvulkan.so` without
shipping a Vulkan ggml backend library as GPU-accelerated.

---

## Release artifacts and platform packaging

### Tarball and Homebrew formula

GoReleaser ([`.goreleaser.yaml`](../../.goreleaser.yaml)) builds a single
`linux/amd64` target with `cgo` enabled:

1. **Pre-build staging:** [`scripts/sherpa-libs.sh`](../../scripts/sherpa-libs.sh)
   locates the vendored `sherpa-onnx` and ONNX Runtime shared objects inside
   the Go module cache for `x86_64-unknown-linux-gnu`, verifies both files
   exist, and copies them into a staging directory outside GoReleaser's wiped
   output directory.
2. **Post-link `RUNPATH` rewrite:** Because `sherpa-onnx-go-linux` injects an
   absolute module-cache `-Wl,-rpath` during linking,
   [`scripts/fix-rpath.sh`](../../scripts/fix-rpath.sh) replaces the entire
   `RUNPATH` with `patchelf` and asserts the resulting string matches the
   expected `$ORIGIN` layout.
3. **Archive and formula:** The release tarball places the `mavor` binary and
   both shared objects flat at the archive root (matching `$ORIGIN`). The
   Homebrew formula installs `mavor` into `bin/` and the shared objects into
   `lib/` (matching `$ORIGIN/../lib`), declaring runtime dependencies on
   `whisper-cpp`, `wl-clipboard`, and `wtype`.

### PyPI pure-Python wrapper

[`dist/pypi/src/mavor/cli.py`](../../dist/pypi/src/mavor/cli.py) ships as a
single pure-Python wheel with no embedded binaries:

- `_target()` enforces a strict `(system, machine)` mapping accepting only
  Linux `x86_64`/`amd64`. Any other OS or architecture exits non-zero with a
  plain build-from-source message before issuing any HTTP request.
- On first run (or if any of the three cached files is missing), `_download()`
  fetches the matching release tarball, extracts only the binary and the two
  shared objects by exact name (rejecting symlinks and hardlinks), marks the
  binary executable, and `exec`s it.

---

## Failure modes

| Failure | Behavior |
| :--- | :--- |
| Missing Vulkan build prerequisite (`git`, `cmake`, `glslc`, C++ compiler, Vulkan/SPIR-V headers) | `checkWhisperBuildPrereqs` aborts before cloning and prints the missing items plus a distro-specific install command. |
| Failed `whisper.cpp` clone, build, or `--help` verification | Temporary work directory is removed; existing install directory and symlinks remain untouched. |
| Missing `libvulkan.so.1` or `/dev/dri/renderD*` | GPU probe reports the missing library or render node; `mavor` never claims GPU acceleration when only CPU backends loaded. |
| Missing shared object in `sherpa-onnx-go-linux` module cache | [`scripts/sherpa-libs.sh`](../../scripts/sherpa-libs.sh) exits non-zero before archive creation. |
| `RUNPATH` leak or missing `patchelf` | [`scripts/fix-rpath.sh`](../../scripts/fix-rpath.sh) exits non-zero and blocks the build/release. |
| Unsupported OS or architecture in PyPI wrapper | `_target()` exits non-zero with a plain explanation before any network request (never a 404). |
| Partial release failure after tag creation | Follow [`release-process.md`](release-process.md): never delete/move the tag or rerun `release.yml`; inspect read-only. |

---

## What is not here

- **CUDA or ROCm/HIP packaging:** Vulkan is the single cross-vendor Linux GPU
  backend `mavor` builds and packages.
- **GPU execution providers for `sherpa-onnx`:** The upstream Go module
  (`sherpa-onnx-go-linux/v2`) vendors CPU-only ONNX Runtime libraries; GPU
  inference is served by `whisper.cpp` (Vulkan) and `crispasr` (Vulkan).
- **`linux/arm64`, `linux/armv7`, macOS, and Windows release artifacts:**
  `linux/arm64` is deferred until requested (see [`OQ-PKG2`](#why-its-this-way));
  macOS feasibility lives in [`porting-to-macos.md`](../design/porting-to-macos.md).
- **Distro-native packages:** `.deb`, `.rpm`, and AUR packages are out of scope.

> [!WARNING]
> Do not bundle `whisper-cli` inside `mavor`'s release tarball. That bloats
> every archive with C++/ggml libraries even for `sherpa-onnx` and `crispasr`
> users and couples `mavor` releases to `whisper.cpp` ABI churn.

> [!WARNING]
> Do not cross-compile `linux/arm64` from an `amd64` runner and publish it as
> verified. `cgo` cross-compilation fails without a cross toolchain and
> produces an unexecuted binary; when `linux/arm64` is enabled, build and smoke
> test natively on an arm64 runner and feed a single downstream publish job.

> [!WARNING]
> Do not reintroduce unpinned `git clone` calls or `sudo cp` to
> `/usr/local/bin/` inside `mavor setup` or `mavor doctor --fix`.

---

## Why it's this way

| ID | Ruling | Rationale |
| :--- | :--- | :--- |
| OQ-PKG1 | **Option B — Pinned, preflighted Vulkan `whisper.cpp` source build.** | Upstream `ggml-org/whisper.cpp` does not publish standalone Linux Vulkan binary tarballs, and distro packages are CPU-only; owning a pinned, preflighted, static user-local build gives consistent GPU acceleration across Arch, Ubuntu/Debian, and Fedora without `sudo cp` or shared-library breakage. |
| OQ-PKG2 | **Option A — `linux/amd64`-only releases until requested.** | Avoids maintaining a second release runner and multi-arch publish job with zero current `arm64` demand, while keeping the PyPI wrapper and GoReleaser explicit about the policy. |

---

## Current values

Verified at `9d22190`. The prose above explains what each setting is for; this
table is the only place exact versions, flags, paths, and templates are stated.

| Value | Setting | Defined in |
| :--- | :--- | :--- |
| Pinned `whisper.cpp` tag | `v1.9.2` (`https://github.com/ggml-org/whisper.cpp.git`) | `whisperCppVersion`, `whisperCppRepoURL` in `cmd/mavor/whisper_setup.go` |
| `whisper.cpp` CMake flags | `-DCMAKE_BUILD_TYPE=Release -DBUILD_SHARED_LIBS=OFF -DGGML_VULKAN=ON -DWHISPER_BUILD_TESTS=OFF -DWHISPER_BUILD_EXAMPLES=ON` (plus `-G Ninja` when available) | `whisperCMakeArgs` in `cmd/mavor/whisper_setup.go` |
| `whisper.cpp` install & symlink paths | `$XDG_DATA_HOME/mavor/whisper/{whisper-cli,whisper-server}`, symlinked to `~/.local/bin/` | `whisperCppInstallDir`, `localBinDir` in `cmd/mavor/whisper_setup.go` |
| `whisper.cpp` binary search order | `$PATH` → `~/.local/bin/<name>` → `$XDG_DATA_HOME/mavor/whisper/<name>` | `speech.ResolveWhisperBinary` in `internal/speech/whisper_bin.go` |
| Pinned CrispASR version | `v0.8.57` | `crispASRVersion` in `cmd/mavor/crispasr_setup.go` |
| CrispASR install & symlink paths | `$XDG_DATA_HOME/mavor/crispasr`, symlinked to `~/.local/bin/crispasr` | `crispASRInstallDir`, `crispASRSymlinkPath` in `cmd/mavor/crispasr_setup.go` |
| Bundled `sherpa-onnx` libraries | `libonnxruntime.so`, `libsherpa-onnx-c-api.so` (`lib/x86_64-unknown-linux-gnu`) | [`scripts/sherpa-libs.sh`](../../scripts/sherpa-libs.sh), `LIB_NAMES` in [`dist/pypi/src/mavor/cli.py`](../../dist/pypi/src/mavor/cli.py) |
| Enforced binary `RUNPATH` | `$ORIGIN:$ORIGIN/../lib` | [`scripts/fix-rpath.sh`](../../scripts/fix-rpath.sh), [`.goreleaser.yaml`](../../.goreleaser.yaml) |
| Release archive template | `mavor_<version>_linux_amd64.tar.gz` | [`.goreleaser.yaml`](../../.goreleaser.yaml), `_download` in [`dist/pypi/src/mavor/cli.py`](../../dist/pypi/src/mavor/cli.py) |
| Homebrew tap & formula | `mschulkind-oss/homebrew-tap` (`Formula/mavor.rb`) | [`.goreleaser.yaml`](../../.goreleaser.yaml) |
