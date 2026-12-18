---
title: "Repository layout, CLI, and build reference"
author: "Matthew Schulkind"
date: 2026-12-17
status: accepted
tags: [cli, directory-layout, build, benchmarks, reference]
summary: "On-demand reference for mavor's directory layout, cgo build and distribution layout, benchmark rules, CLI commands, and Justfile recipes."
---

# Repository layout, CLI, and build reference

Detailed reference extracted from [`AGENTS.md`](../../AGENTS.md) so the root
briefing stays compact. For daemon architecture and runtime invariants, see
[`how-mavor-works.md`](./how-mavor-works.md).

## Directory layout

| Path | Purpose |
| :--- | :--- |
| `cmd/mavor/` | Cobra CLI entry point (`setup`, `daemon`, `start`, `stop`, `toggle`, `status`, `logs`, `doctor`, `config`, `service`, `models`, `history`, `version`). `root.go` assembles the tree, each `*_cmd.go` exports one `newXxxCmd()`, and `run*` functions take typed arguments. Help is generated from flags so usage text cannot drift. |
| `cmd/mavor-bench/` | Benchmark harness. Reads `models.Catalog` via `mavor models list --json` so newly cataloged models are benchmarked automatically. Writes [`model-benchmarks.md`](../reports/model-benchmarks.md). |
| `internal/models/` | Model catalog plus derived runtime and placement (`catalog.go`, `runtime.go`). Lives under `internal/` so `internal/speech` can import it without duplicating runtime ownership. |
| `internal/state/` | Thread-safe FSM tracking daemon lifecycle state. |
| `internal/audio/` | Audio capture via `parec` / PipeWire, volume meter, VAD gating, and audio ducking. Two independent ducking backends: `ducking.go` (`pactl`/`wpctl`) and `osc.go` (UDP OSC parameter muting for network mixers like Behringer XR18). `duckers.go` composes both behind `audio.Ducker`. |
| `internal/speech/` | Speech-to-text. `modelpath.go` resolves catalog names to disk; `factory.go` builds transcribers; `companion.go` selects preview source; `vocabulary.go` turns `[vocabulary]` into whisper prompts or sherpa hotwords; `nonspeech.go` strips `[BLANK_AUDIO]` / `(machine whirring)` / `*coughs*` before the empty-transcript guard; `sherpa*.go`, `server.go`, `supervisor.go` implement backends. |
| `internal/overlay/` | Shared HUD: `paint.go` renders pixels without a compositor; `overlay_wl.go` presents on `wlr-layer-shell` and `overlay_x11.go` on GNOME XWayland. Optional frame receipts prove submission only; capture drivers independently measure screenshot placement. |
| `internal/wayland/` | Minimal hand-written Wayland client (wire protocol, `wlr-layer-shell`, shared-memory buffers). No cgo in this package. |
| `internal/ipc/` | JSON-over-Unix-socket IPC server and client (`$XDG_RUNTIME_DIR/mavor.sock`). |
| `internal/output/` | Synthetic keystroke typing (`wtype`) and clipboard synchronization (`wl-copy`). See [`paste-based-output-dispatch.md`](./paste-based-output-dispatch.md). |
| `internal/history/` | Append-only JSONL log of completed transcripts for recovery when typing does not land. |
| `internal/config/` | Config loader (`~/.config/mavor/config.toml`): top-level `model` plus `[preview]`, `[ducking]` (`[ducking.osc]`), `[vocabulary]`, `[overlay]`, `[advanced]`, and `[paths]` with `~` and `$VAR` expansion. `Default()` is the single source of defaults (`mavor config init` scaffolds from it, verified by test). |
| `internal/daemon/` | Main daemon event loop wiring all subsystems. |
| `scripts/` | [`scripts/sherpa-libs.sh`](../../scripts/sherpa-libs.sh) (locates sherpa-onnx shared objects) and [`scripts/fix-rpath.sh`](../../scripts/fix-rpath.sh) (rewrites RUNPATH). |
| `test/integration/` | Headless Wayland/Sway test harness, screenshot verification, and storybook report. |

## Build and distribution

There is one build of `mavor` and it links the in-process `sherpa-onnx`
recognizers through cgo. There is no pure-Go variant and no `sherpa` build tag:
both were deleted because thirteen catalog models require ONNX Runtime. A C
toolchain is required, `CGO_ENABLED=0` does not work, and cross-compiling needs a
cross toolchain (releases are `linux/amd64` only; see
[`packaging-and-distribution.md`](./packaging-and-distribution.md) and
[`.goreleaser.yaml`](../../.goreleaser.yaml)).

**The distribution unit is a directory, not a file.** `bin/mavor` is dynamically
linked against `libsherpa-onnx-c-api.so` and `libonnxruntime.so`, which are
vendored in the Go module cache rather than committed here.
[`scripts/sherpa-libs.sh`](../../scripts/sherpa-libs.sh) is the single script
that locates them (`just build`, `just install`, and the goreleaser `before` hook
all call it).

The binary is linked with `-r '$ORIGIN:$ORIGIN/../lib'` so it finds those
libraries beside itself (`bin/`, release tarball) or one directory up in `lib/`
(`~/.local/lib`, Homebrew prefix). Because `sherpa-onnx-go`'s cgo directive adds
an absolute `-Wl,-rpath` pointing at the build host's module cache and GNU ld
concatenates them, [`scripts/fix-rpath.sh`](../../scripts/fix-rpath.sh) rewrites
`RUNPATH` to the two `$ORIGIN` entries after linking (`just build` and the
goreleaser `after` hook call it).

### Test-only build tags

- `integration` — Headless Sway + PipeWire integration test harness.
- `e2e` — End-to-end transcription tests with real downloaded models.
- `gnome` — Isolated Shell/Mutter HUD and clipboard acceptance (`wl-copy` diagnostics remain unsupported; gates the X11 clipboard workflow).

## Dev container

[`yolo-jail.toml`](../../yolo-jail.toml) defines the development container with
the integration harness dependencies (`sway`, `waybar`, `grim`, PipeWire, `wtype`,
`wl-clipboard`, `whisper-cpp`) plus the C toolchain and `pkg-config` for cgo.
Edit it via the `configuring-the-jail` skill; changing `install.nix` forces an
image rebuild and requires a human restart.

## Benchmarks

[`model-benchmarks.md`](../reports/model-benchmarks.md) is generated — rerun
`just bench` rather than editing it. Every number comes from a process that ran
on the machine named in its header.

Two rules the harness enforces:

- **A backend that did not run is named, with the reason.** Absent rows are
  reported as absent rather than left as gaps.
- **A GPU column requires proof of a GPU.** The build must bring up a GPU
  backend and enumerate a device, or the column is refused.

## CLI commands

| Command | Behavior |
| :--- | :--- |
| `mavor setup [--force]` | Idempotently makes the current config runnable: scaffolds `config.toml` if missing, installs missing runtime tools, and downloads every configured model (main `model` and preview companion). Re-run after editing `model` or `preview.source`. `--force` re-scaffolds and re-downloads. |
| `mavor daemon [--verbose] [--log-file PATH]` | Runs the long-lived dictation service. |
| `mavor start` / `mavor stop` | Push-to-talk keybind controls (hold to speak). |
| `mavor toggle` | Toggles recording/transcription state. |
| `mavor status` | Prints current daemon state (`idle`, `recording`, `transcribing`). |
| `mavor logs [-f\|--follow] [-n <lines>]` | Views or streams daemon logs (journald when available, daemon log file otherwise). |
| `mavor doctor [--fix]` | Environment diagnostic (Wayland, audio, tools, models); `--fix` runs setup. Reports derived facts not visible in `config.toml` (runtime, placement, thread count/source, GPU backend load, preview source, `[vocabulary]` support, whether systemd `ExecStart` still exists, and whether `[ducking.osc]` answers). Stale pre-rewrite config files are flagged as entirely stale. |
| `mavor config init` | Scaffolds default `~/.config/mavor/config.toml`. |
| `mavor config show` | Prints active resolved configuration. |
| `mavor service install [--start]` | Installs and enables systemd user service (`mavor.service`). |
| `mavor history [-n N] [--number] [--timestamps] [--json] [--null]` | Lists past transcripts, newest first. `mavor history --pick` runs a dmenu-compatible picker (`rofi -dmenu` default, `$MAVOR_PICKER` override) and copies the selection by index (`mavor history copy [index]` copies without a picker, defaulting to newest). |
| `mavor models pull <name>` | Downloads a Whisper GGML or sherpa-onnx model into the cache. Catalog names always begin with their family (`whisper-base.en`, not `base.en`); old bare aliases were deleted. Disk filenames keep upstream names (`ggml-base.en.bin`), mapped solely by `speech.WhisperModelPath`. |
| `mavor models list [--installed] [--verbose] [--json]` | Lists the model catalog with size, languages, streaming support, download status, and active marker. `--installed` filters to cached models; `--verbose` adds speed, vocabulary biasing, GPU support, and source URL; `--json` emits machine-readable catalog data (`--json` and `--verbose` are mutually exclusive). |
| `mavor transcribe <audio> [flags]` | Transcribes a WAV file headlessly without starting or connecting to the daemon, Wayland, PipeWire, or `mavor history`. Supports `--model`, `--json`, `--word-timestamps` (requires `--json`), `--prompt`, `--hotwords`, `--server-url`, `--no-gpu`, `--threads`, and `--chunking`. See [`batch-word-timestamp-cli.md`](./batch-word-timestamp-cli.md). |

## Justfile recipes

| Recipe | Purpose |
| :--- | :--- |
| `just check` | Format, lint, type-check tagged suites (`lint-tagged`), and run unit tests. |
| `just check-ci` | Read-only quality gate (`lint-ci`, `lint-tagged`, `test`). |
| `just lint-tagged` | Type-check `integration`, `e2e`, and `gnome` test suites with `go vet -tags=...`. Plain `go build -tags=integration` ignores `_test.go` files and misses signature drift. |
| `just test` | Run fast unit tests (`go test ./...`). |
| `just test-int` | Run headless Wayland integration tests (`go test -tags=integration ./test/integration/...`). |
| `just test-e2e` | Run end-to-end transcription tests with real models. |
| `just storybook` | Generate UI Storybook HTML report with headless screenshots (`test/reports/ui-storybook.html`). |
| `just bench` | Benchmark all installed models across whisper.cpp and sherpa backends; regenerates [`model-benchmarks.md`](../reports/model-benchmarks.md). |
| `just bench-models` | Download the full model catalog (~16 GB) for benchmarking. |
| `just bench-gpu-build` | Build Vulkan `whisper.cpp` required for the GPU benchmark column (packaged `whisper-cpp` is CPU-only). |
| `just build` | Compile `bin/mavor` and copy sherpa-onnx shared objects into `bin/`. |
| `just install` | Compile and install `mavor` to `~/.local/bin/mavor` and shared objects to `~/.local/lib`. |
| `just deploy` | Install binary and set up systemd user service. |
| `just doctor` | Run environment health check (`mavor doctor`). |
| `just dev` | Run daemon in debug mode against active Wayland session. |
| `just done` | End-of-session gate (`check-ci`, then ready-to-commit message). |
| `just release <version>` | Verify, tag, and push (`release.yml` and goreleaser handle the release; do not also run `gh release create`). |

Opt-in live OSC hardware check (skips unless `MAVOR_LIVE_OSC` is set):

```bash
MAVOR_LIVE_OSC=<device-ip> go test ./internal/audio/ -run TestLiveOSCDevice -v -count=1
```

It ducks and restores the real device to verify the port, bare-address query, and `,i` firmware reply.
