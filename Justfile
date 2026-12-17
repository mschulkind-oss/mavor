# mavor — voice-to-text utility for Wayland

# Default model used by the daemon when none is configured.
default_model := "whisper-base.en"
# Model used by integration tests (small, downloads quickly, deterministic enough).
test_model := "whisper-tiny.en"
# Cache dir for whisper models (matches the `models` subcommand).
model_dir := env_var_or_default("XDG_CACHE_HOME", env_var("HOME") + "/.cache") + "/mavor/models"
# Where the GPU benchmark's whisper.cpp build lives. It is out of tree because
# it is a build artifact of another project, not of this one, and it is under
# the cache so a `git clean` cannot cost an hour of compiling.
bench_gpu_dir := env_var_or_default("XDG_CACHE_HOME", env_var("HOME") + "/.cache") + "/mavor-bench/whisper-vulkan"
bench_gpu_bin := bench_gpu_dir + "/whisper.cpp/build-vulkan/bin"

# Build stamp baked into `mavor version`. Several clones of this repo install to
# the same ~/.local/bin/mavor, so the commit is how you tell them apart.
#
# goreleaser stamps the release tag itself. A local build has no tag handed to
# it, so it derives both from the same description rather than leaving the
# compiled-in default to claim a release that never happened:
#
#   --tags      this repo's tags are lightweight, and `git describe` sees only
#               annotated ones unless told otherwise — which is why the stamp
#               used to be a bare hash
#   --always    a commit that no tag can reach still gets named
#   --abbrev=0  the nearest tag alone, for the version; the commit column
#               beside it carries the distance and the dirty marker
version := `git describe --tags --abbrev=0 2>/dev/null || echo dev`
commit := `git describe --tags --always --dirty 2>/dev/null || echo unknown`
build_time := `date -u +%Y-%m-%dT%H:%M:%SZ`
ldflags := "-X main.Version=" + version + " -X main.Commit=" + commit + " -X main.BuildTime=" + build_time

# RUNPATH baked into the binary. mavor links sherpa-onnx through cgo, and the
# two shared objects that comes with are vendored in the Go module cache — so
# without this the linker records an absolute path into *this machine's*
# ~/go/pkg/mod and the binary runs on no other machine.
#
# Two entries, because there are two layouts the binary is shipped in:
#   $ORIGIN        — flat: bin/, the release tarball, the PyPI wrapper's cache
#   $ORIGIN/../lib — split: <prefix>/bin + <prefix>/lib, which is what
#                    `just install` and the Homebrew formula produce
# The shared objects carry their own $ORIGIN RPATH, so once they sit beside
# each other libsherpa-onnx-c-api.so finds libonnxruntime.so on its own.
rpath := "$ORIGIN:$ORIGIN/../lib"

# Show available recipes.
default:
    @just --list

# Quality gate (local development) — formats, lints, and runs tests.
check: format lint lint-tagged test

# Quality gate (CI and pre-commit) — read-only validation.
check-ci: lint-ci lint-tagged test
    sh scripts/test-changelog-section.sh

# Type-check the build-tagged suites.
#
# `go test ./...` and `go vet ./...` DO NOT SEE these files: they are behind
# `integration` and `e2e` tags and are silently skipped. That is how the
# integration harness — the only thing that renders the overlay in a real
# compositor — sat un-compilable through several overlay changes without one
# gate going red, while the bugs it exists to catch reached a user.
#
# `go build -tags=integration ./test/integration/...` is NOT sufficient and was
# the mistake: it compiles the package's non-test files and ignores every
# _test.go. Only vet (or an actual test run) type-checks the tests themselves.
lint-tagged:
    go vet -tags=integration ./test/integration/...
    go vet -tags=e2e ./... 
    go vet -tags=gnome ./test/gnome/...

# Format all Go source files in-place.
format:
    go fmt ./...

# Run static analysis and linter checks.
lint:
    go vet ./...
    staticcheck ./...

# Verify formatting and static analysis without mutating files.
lint-ci:
    test -z "$(gofmt -l cmd internal test)" || (echo "gofmt would change:" && gofmt -l cmd internal test && exit 1)
    go vet ./...
    staticcheck ./...

# Unit tests only (fast, no Wayland required).
test *args:
    go test ./... {{args}}

# Unit tests under the race detector. mavor paints from several goroutines at
# once — the control handler, the decode worker, the ordered dispatcher and two
# timers — and stacked dictations made that concurrency load-bearing, so a data
# race is a live possibility rather than a theoretical one. `test` instruments
# nothing and cannot see one.
#
# Deliberately NOT part of `check-ci`. The race build is several times slower,
# and a pre-commit hook that takes minutes is a hook people learn to bypass;
# CI runs it instead (see .github/workflows/ci.yml), which is where a slow
# backstop belongs.
test-race *args:
    go test -race ./... {{args}}

# Verify host build prerequisites before compiling (fails fast with distro install hints).
_check-build-deps:
    #!/usr/bin/env bash
    set -euo pipefail
    missing=()
    if ! command -v cc >/dev/null 2>&1 && ! command -v gcc >/dev/null 2>&1 && ! command -v clang >/dev/null 2>&1; then
        missing+=("cc (C compiler for cgo)")
    fi
    if ! command -v patchelf >/dev/null 2>&1; then
        missing+=("patchelf")
    fi
    if [ "${#missing[@]}" -gt 0 ]; then
        echo "missing build dependencies: ${missing[*]}" >&2
        echo "install them for your distro and re-run:" >&2
        echo "  Arch:          sudo pacman -S --needed base-devel patchelf" >&2
        echo "  Debian/Ubuntu: sudo apt install -y build-essential patchelf" >&2
        echo "  Fedora:        sudo dnf install -y gcc patchelf" >&2
        exit 1
    fi

# Tidy modules, check build prerequisites, ensure test model is present, and run doctor check.
setup: _check-build-deps
    go mod tidy
    @just _ensure-model {{test_model}}
    @just doctor || true

# End of session check.
done: check-ci
    @echo "Quality gate passed. Ready to commit."

# Run environment and dependency verification.
doctor:
    @go run ./cmd/mavor doctor

# There is one build and it is cgo: the in-process sherpa-onnx recognizers are
# always linked in, so a C toolchain is a build requirement and
# cross-compilation needs a cross toolchain. `bin/` is the distribution unit,
# not `bin/mavor` — the binary alone will not start.
#
# Build mavor and the shared objects it needs into ./bin.
build: _check-build-deps (_ensure-model default_model)
    #!/usr/bin/env bash
    set -euo pipefail
    mkdir -p bin
    go mod download
    go build -ldflags '{{ldflags}} -r {{rpath}}' -v -o bin/mavor ./cmd/mavor
    # sherpa-onnx-go-linux's cgo directive adds an absolute -Wl,-rpath, and
    # the linker concatenates it with the two $ORIGIN entries above. Replace
    # the whole RUNPATH; the script fails if it did not stick.
    ./scripts/fix-rpath.sh bin/mavor
    ./scripts/sherpa-libs.sh bin
    echo "built bin/mavor and its sherpa-onnx shared objects"

# The split layout is the second $ORIGIN entry in {{rpath}}: the binary at
# ~/.local/bin/mavor looks in ~/.local/bin first and then ~/.local/lib, so the
# 31 MB of ONNX Runtime does not land in a directory that is on $PATH.
#
# Install mavor to ~/.local/bin and its shared objects to ~/.local/lib.
install: build
    #!/usr/bin/env bash
    set -euo pipefail
    mkdir -p "${HOME}/.local/bin" "${HOME}/.local/lib"
    install -m 0755 bin/mavor "${HOME}/.local/bin/mavor"
    ./scripts/sherpa-libs.sh "${HOME}/.local/lib"
    echo "Installed mavor to ${HOME}/.local/bin/mavor (libraries in ${HOME}/.local/lib)"
    installed_real="$(readlink -f "${HOME}/.local/bin/mavor")"
    if resolved="$(command -v mavor 2>/dev/null)"; then
        resolved_real="$(readlink -f "$resolved")"
        if [ "$resolved_real" != "$installed_real" ]; then
            echo "⚠️  Warning: 'mavor' on PATH resolves to ${resolved} (${resolved_real}), not ${HOME}/.local/bin/mavor." >&2
            echo "   Remove the other install (e.g. 'brew uninstall mavor') or put ~/.local/bin earlier in PATH." >&2
        fi
    else
        echo "⚠️  Warning: ~/.local/bin is not on PATH; add it or invoke ${HOME}/.local/bin/mavor directly." >&2
    fi

# Deploy binary, ensure configured models/runtime exist, restart service, and verify.
deploy: install
    #!/usr/bin/env bash
    set -euo pipefail
    bin="${HOME}/.local/bin/mavor"
    "$bin" setup
    if ! command -v crispasr >/dev/null 2>&1; then
        doctor_out="$("$bin" doctor 2>&1 || true)"
        if grep -qF 'crispasr is not in $PATH' <<<"$doctor_out"; then
            echo "⚙️  Configured model uses CrispASR and crispasr is not installed — building it now..."
            just install-crispasr
        fi
    fi
    "$bin" service install --start
    # Wait briefly for the restarted daemon to bind its socket before doctor probes it.
    for _ in 1 2 3 4 5 6 7 8 9 10 11 12 13 14 15; do
        if "$bin" status >/dev/null 2>&1; then
            break
        fi
        sleep 0.2
    done
    echo "Deployed mavor binary and restarted systemd user service."
    echo ""
    "$bin" doctor

# Run the daemon against the user's actual Wayland session, with verbose logging.
dev:
    go run ./cmd/mavor daemon -v

# Integration tests — spawns headless sway, drives the daemon end-to-end.
# Skipped when the Wayland/audio harness can't come up; failures are real.
test-int *args:
    go test -tags=integration ./test/integration/... {{args}}

# Real isolated GNOME diagnostics, including known-broken wl-copy focus checks.
test-gnome *args:
    go test -tags=gnome ./test/gnome/... -count=1 -timeout=2m {{args}}

# Focus-safe XWayland backend acceptance, plus process-supervisor regressions.
test-gnome-x11 *args:
    go test -tags=gnome ./test/gnome/... -run '^(TestGNOMEX11Clipboard|TestHarnessCleanup)$' -count=1 -timeout=130s {{args}}

# End-to-end smoke test with real whisper transcription.
test-e2e: (_ensure-model test_model)
    go test -tags=e2e ./...

# Run the automated UI Storybook test and generate pixel-accurate HTML report with real headless screenshots.
storybook:
    go test -tags=integration -run TestUIStorybookReport ./test/integration/... -v -count=1
    @echo ""
    @echo "UI Storybook Report: test/reports/ui-storybook.html"

# Regenerate EVERY storybook in one command.
#
# All of them render from the same catalogue (desktop.Scenes()), so a new scene
# reaches them in code at once — but each has its own recipe, and a driver
# nobody ran is a driver nobody sees. That is how the stacked-dictation scenes
# reached the Sway report and not the GNOME one: the code was shared, the
# regeneration was not. Reviewing a UI change means regenerating all of them, so
# there is one entry point for that.
#
# The GNOME pair needs the isolated Shell/Mutter from test/gnome/environment.nix,
# which is why they are the -nix recipes. Each driver also asserts it captured
# every scene in the shared catalogue (desktop.AssertSceneCoverage), so a driver
# that silently drops one fails rather than producing a thinner report.
storybooks: storybook storybook-gnome-nix storybook-gnome-clipboard-nix
    @echo ""
    @echo "Storybooks regenerated:"
    @echo "  test/reports/ui-storybook.html          (Sway, production layer-shell)"
    @echo "  test/reports/gnome-storybook.html       (GNOME Shell, XWayland HUD)"
    @echo "  test/reports/gnome-clipboard-qa.html    (GNOME clipboard acceptance)"
    @echo "Each report also carries a -motion.gif beside it."

# Benchmark every installed model: speed, peak memory, accuracy, on every
# backend this machine can run — whisper.cpp and the in-process sherpa-onnx
# engines, which are always linked in — plus the two setting sweeps: thread
# scaling and warm whisper-server versus cold CLI. Writes
# docs/reports/model-benchmarks.md and test/reports/benchmarks/latest.json.
#
# The sweeps run over -sweep-models at -thread-sweep thread counts; pass
# `-thread-sweep=` and `-no-warm-server` to skip them on a slow machine.
#
# Picks up the Vulkan whisper build automatically if `just bench-gpu-build` has
# been run; without it the report says the GPU column was skipped and why.
#
# Benchmark every installed model: speed, memory, accuracy, CPU and GPU.
bench *args: build
    #!/usr/bin/env bash
    set -euo pipefail
    gpu_flag=()
    if [ -x "{{bench_gpu_bin}}/whisper-cli" ]; then
        gpu_flag=(-whisper-gpu "{{bench_gpu_bin}}/whisper-cli")
    else
        echo "no Vulkan whisper build at {{bench_gpu_bin}} — run 'just bench-gpu-build' for the GPU column" >&2
    fi
    go run ./cmd/mavor-bench "${gpu_flag[@]}" {{args}}

# Skips what is already cached; stops if the disk drops below 6 GB free.
#
# Download every model in the catalog, so `just bench` has something to measure.
bench-models: build
    #!/usr/bin/env bash
    set -uo pipefail
    for m in $(./bin/mavor models list --json | grep -o '"name": "[^"]*"' | cut -d'"' -f4); do
        avail=$(df --output=avail -BG "{{model_dir}}" | tail -1 | tr -dc 0-9)
        if [ "$avail" -lt 6 ]; then
            echo "only ${avail}G free — stopping before $m" >&2
            exit 1
        fi
        ./bin/mavor models pull "$m" || echo "pull failed: $m" >&2
    done

# Build the Vulkan-enabled whisper.cpp that the GPU column needs.
#
# The stock package is CPU-only on most distros — nixpkgs' whisper-cpp brings
# up nothing but a CPU backend — so measuring the GPU path means building
# upstream ourselves. Pinned to the same version as the packaged build, so the
# CPU and GPU rows compare the same upstream code.
#
# Needs: cmake, ninja, glslc (shaderc), the Vulkan headers and loader, the
# SPIR-V headers, and a Vulkan driver for your GPU.
#
# Build the Vulkan whisper.cpp that the GPU benchmark column needs.
bench-gpu-build version="v1.9.2":
    #!/usr/bin/env bash
    set -euo pipefail
    src="{{bench_gpu_dir}}/whisper.cpp"
    mkdir -p "{{bench_gpu_dir}}"
    if [ ! -d "$src/.git" ]; then
        git clone --depth 1 --branch {{version}} https://github.com/ggml-org/whisper.cpp "$src"
    fi
    # ggml-vulkan find_package()s SPIRV-Headers and then includes them by
    # path, so the include directory has to be passed as well as the prefix.
    prefix_args=()
    if command -v nix-build >/dev/null 2>&1; then
        spirv=$(ls -d /nix/store/*-spirv-headers-* 2>/dev/null | grep -v '\.drv$' | head -1 || true)
        if [ -n "$spirv" ]; then
            prefix_args=(-DCMAKE_PREFIX_PATH="$spirv" -DCMAKE_CXX_FLAGS="-I$spirv/include")
        fi
    fi
    cmake -S "$src" -B "$src/build-vulkan" -G Ninja \
        -DCMAKE_BUILD_TYPE=Release -DGGML_VULKAN=ON -DWHISPER_BUILD_TESTS=OFF \
        "${prefix_args[@]}"
    cmake --build "$src/build-vulkan" -j "$(nproc)"
    echo "built {{bench_gpu_bin}}/whisper-cli"
    echo "verify it sees your GPU with: LD_LIBRARY_PATH={{bench_gpu_bin}} {{bench_gpu_bin}}/whisper-cli"

# Build and install Vulkan-enabled CrispASR to ~/.local/bin/crispasr (for Cohere Transcribe 2).
install-crispasr version="v0.8.57": (crisp-gpu-build version)

# Build the Vulkan-enabled CrispASR binary (for Cohere Transcribe 2 and other GGUF models).
crisp-gpu-build version="v0.8.57":
    #!/usr/bin/env bash
    set -euo pipefail
    missing_tools=()
    for cmd in git cmake ninja glslc; do
        if ! command -v "$cmd" >/dev/null 2>&1; then
            missing_tools+=("$cmd")
        fi
    done
    has_vulkan_headers=0
    for inc in /usr/include/vulkan/vulkan.h /usr/local/include/vulkan/vulkan.h "${VULKAN_SDK:-}/include/vulkan/vulkan.h"; do
        if [ -f "$inc" ]; then
            has_vulkan_headers=1
            break
        fi
    done
    if [ "$has_vulkan_headers" -eq 0 ] && command -v pkg-config >/dev/null 2>&1 && pkg-config --exists vulkan 2>/dev/null; then
        has_vulkan_headers=1
    fi
    if [ "$has_vulkan_headers" -eq 0 ] && compgen -G "/nix/store/*-vulkan-headers-*/include/vulkan/vulkan.h" >/dev/null 2>&1; then
        has_vulkan_headers=1
    fi
    if [ "$has_vulkan_headers" -eq 0 ]; then
        missing_tools+=("vulkan-headers (vulkan/vulkan.h)")
    fi
    if [ "${#missing_tools[@]}" -gt 0 ]; then
        echo "missing build prerequisites for CrispASR (Vulkan): ${missing_tools[*]}" >&2
        echo "install prerequisites for your distro and re-run:" >&2
        echo "  Arch:          sudo pacman -S --needed git cmake ninja shaderc vulkan-headers spirv-headers vulkan-icd-loader" >&2
        echo "  Debian/Ubuntu: sudo apt install -y git cmake ninja-build build-essential glslc libvulkan-dev" >&2
        echo "  Fedora:        sudo dnf install -y git cmake ninja-build gcc-c++ glslc vulkan-headers vulkan-loader-devel spirv-headers-devel" >&2
        exit 1
    fi
    src="{{bench_gpu_dir}}/CrispASR"
    mkdir -p "{{bench_gpu_dir}}"
    if [ ! -d "$src/.git" ]; then
        git clone --depth 1 --branch {{version}} https://github.com/CrispStrobe/CrispASR "$src"
    fi
    if [ ! -f "$src/ggml/CMakeLists.txt" ]; then
        ggml_sha=$(git -C "$src" ls-tree HEAD ggml | awk '{print $3}')
        rm -rf "$src/ggml"
        git clone https://github.com/CrispStrobe/ggml.git "$src/ggml"
        git -C "$src/ggml" checkout "$ggml_sha"
    fi
    if [ ! -f "$src/third_party/c2pa-audio/src/sha256.h" ]; then
        c2pa_sha=$(git -C "$src" ls-tree HEAD third_party/c2pa-audio | awk '{print $3}')
        rm -rf "$src/third_party/c2pa-audio"
        git clone https://github.com/CrispStrobe/c2pa-audio.git "$src/third_party/c2pa-audio"
        git -C "$src/third_party/c2pa-audio" checkout "$c2pa_sha"
    fi
    patch_file="$(pwd)/patches/crispasr-realtime-voxtral-kyutai.patch"
    if [ -f "$patch_file" ]; then
        if git -C "$src" apply --check "$patch_file" 2>/dev/null; then
            git -C "$src" apply "$patch_file"
        elif ! git -C "$src" apply --reverse --check "$patch_file" 2>/dev/null; then
            echo "error: failed to apply $patch_file cleanly to $src" >&2
            exit 1
        fi
    fi
    prefix_args=()
    if command -v nix-build >/dev/null 2>&1; then
        spirv=$(ls -d /nix/store/*-spirv-headers-* 2>/dev/null | grep -v '\.drv$' | head -1 || true)
        if [ -n "$spirv" ]; then
            prefix_args=(-DCMAKE_PREFIX_PATH="$spirv" -DCMAKE_CXX_FLAGS="-I$spirv/include")
        fi
    fi
    cmake -S "$src" -B "$src/build-vulkan" -G Ninja \
        -DCMAKE_BUILD_TYPE=Release -DGGML_VULKAN=ON -DBUILD_SHARED_LIBS=OFF -DGGML_CCACHE=OFF \
        "${prefix_args[@]}"
    cmake --build "$src/build-vulkan" -j "$(nproc)" --target crispasr
    mkdir -p "${HOME}/.local/bin"
    install -m 0755 "$src/build-vulkan/bin/crispasr" "${HOME}/.local/bin/crispasr"
    echo "built and installed ${HOME}/.local/bin/crispasr"

# Request a release of CHANGELOG.md's newest dated section, for this exact commit.
# Takes no version argument: renames [Unreleased] -> [X.Y.Z] - YYYY-MM-DD in CHANGELOG.md,
# commits, pushes to main, and runs `just release`. See docs/reference/release-process.md.
release *args:
    #!/usr/bin/env bash
    set -euo pipefail
    if [ -n {{ quote(args) }} ]; then
        if v="$(sh scripts/release-version.sh 2>/dev/null)"; then
            echo "✗ 'just release' takes no version; it releases $v from CHANGELOG.md — run 'just release' with no argument." >&2
        else
            echo "✗ 'just release' takes no version; it reads it from CHANGELOG.md's newest dated section — run 'just release' with no argument." >&2
        fi
        exit 2
    fi
    if ! v="$(sh scripts/release-version.sh)"; then
        echo "  No release request was sent." >&2
        exit 1
    fi
    echo "Releasing v$v, CHANGELOG.md's newest dated section."
    if [ -n "$(git status --porcelain)" ]; then
        echo "✗ the working tree is dirty — commit or stash first. No release request was sent." >&2
        git status --short >&2
        exit 1
    fi
    sha="$(git rev-parse HEAD)"
    if ! git fetch --quiet --prune origin main; then
        echo "✗ could not refresh origin/main — restore connectivity and retry. No release request was sent." >&2
        exit 1
    fi
    if ! git merge-base --is-ancestor "$sha" FETCH_HEAD; then
        echo "✗ HEAD ($sha) is not contained in origin/main — push/merge this exact commit first." >&2
        echo "  No release request was sent and no newer main commit will be substituted." >&2
        exit 1
    fi
    if ! refs="$(git ls-remote origin "refs/tags/v$v" "refs/tags/v$v^{}")"; then
        echo "✗ could not ask origin whether v$v is already tagged — restore connectivity and retry. No release request was sent." >&2
        exit 1
    fi
    if [ -n "$refs" ]; then
        tagged="$(printf '%s\n' "$refs" | awk -v peeled="refs/tags/v$v^{}" '$2 == peeled { print $1 }')"
        [ -n "$tagged" ] || tagged="$(printf '%s\n' "$refs" | awk 'NR == 1 { print $1 }')"
        if [ "$tagged" = "$sha" ]; then
            echo "v$v is already tagged at HEAD; requesting it again, which only a tag-only release can resume (docs/reference/release-process.md)."
        elif [ "$(sh scripts/release-version.sh --unreleased)" = content ]; then
            echo "✗ v$v, CHANGELOG.md's newest dated section, is already tagged at $tagged, and [Unreleased] holds the changes since — rename '## [Unreleased]' to '## [X.Y.Z] - $(date -u +%Y-%m-%d)' for the next version, commit, and run 'just release' again. No release request was sent." >&2
            exit 1
        else
            echo "✗ v$v, CHANGELOG.md's newest dated section, is already tagged at $tagged, and nothing is under [Unreleased] — there is nothing new to release. No release request was sent." >&2
            exit 1
        fi
    fi
    if ! sh scripts/changelog-section.sh "$v" >/dev/null; then
        echo "✗ CHANGELOG.md has no usable section for $v — write and commit it, then retry. No release request was sent." >&2
        exit 1
    fi
    repo="$(sh scripts/github-repo-of.sh)"
    if ! gh workflow run release-request.yml ${repo:+--repo "$repo"} --ref main -f "version=$v" -f "sha=$sha"; then
        echo "✗ could not submit the release request — check gh authentication and Actions permissions, then retry. No tag was created by this command." >&2
        exit 1
    fi
    echo "Release request submitted for v$v at $sha."
    echo "Inspect Actions: gh run list ${repo:+--repo "$repo" }--workflow release-request.yml --limit 5"

# Download a whisper model into the cache (no-op if already present). `name` is
# a catalog name such as whisper-base.en. The file keeps the name upstream
# serves it under, which is the catalog name without its family prefix — the
# same mapping internal/speech's WhisperModelPath makes for the binary.
_ensure-model name:
    @file="ggml-$(echo '{{name}}' | sed 's/^whisper-//').bin"; \
    if [ ! -f "{{model_dir}}/$file" ]; then \
        echo "downloading $file into {{model_dir}}"; \
        mkdir -p "{{model_dir}}"; \
        curl -fSL --output "{{model_dir}}/$file" \
            "https://huggingface.co/ggerganov/whisper.cpp/resolve/main/$file"; \
    fi

# Real isolated Shell screenshots of the production XWayland HUD.
storybook-gnome:
    go test -tags=gnome ./test/gnome/... -run '^(TestGNOMEStorybook|TestStorybookRegressions|TestStorybookMissingPrerequisite)$' -v -count=1 -timeout=240s

storybook-nix:
    env -u LD_LIBRARY_PATH NIX_BUILD_SHELL="$(readlink -f "$(command -v bash)")" nix-shell test/gnome/environment.nix --run 'TMPDIR=${MAVOR_STORYBOOK_TMPDIR:-/tmp} just storybook'

storybook-gnome-nix:
    env -u LD_LIBRARY_PATH NIX_BUILD_SHELL="$(readlink -f "$(command -v bash)")" nix-shell test/gnome/environment.nix --run 'TMPDIR=${MAVOR_STORYBOOK_TMPDIR:-/tmp} just storybook-gnome'

# Production HUD acceptance, separate from clipboard output acceptance.
test-gnome-overlay:
    go test -tags=gnome ./test/gnome -run '^(TestGNOMEOverlay|TestGNOMEOverlayGeometry|TestGNOMEOverlayMissingPrerequisite|TestHarnessCleanup|TestPreviewProofRejectsMissingText|TestBackendOracleRejectsSwapsAndDuplicates|TestGNOMEHUDClipboardCoexistence)$' -count=1 -v -timeout=10m

test-gnome-overlay-nix:
    env -u LD_LIBRARY_PATH NIX_BUILD_SHELL="$(readlink -f "$(command -v bash)")" nix-shell test/gnome/environment.nix --run 'TMPDIR=${MAVOR_STORYBOOK_TMPDIR:-/tmp} just test-gnome-overlay'

storybook-gnome-clipboard:
    go test -tags=gnome ./test/gnome -run '^(TestGNOMEClipboardQAReport|TestStorybookRegressions)$' -count=1 -v -timeout=180s

storybook-gnome-clipboard-nix:
    env -u LD_LIBRARY_PATH NIX_BUILD_SHELL="$(readlink -f "$(command -v bash)")" nix-shell test/gnome/environment.nix --run 'TMPDIR=${MAVOR_STORYBOOK_TMPDIR:-/tmp} just storybook-gnome-clipboard'
