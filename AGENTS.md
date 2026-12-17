# mavor Developer Guide for Agents

`mavor` is a local, low-latency voice-to-text dictation daemon and CLI.
Transcription is entirely local — no cloud API, no account, no telemetry; the
only outbound request is `mavor models pull`.

Its primary backend is Linux on a wlroots Wayland compositor (`wlr-layer-shell`
and `virtual-keyboard-v1`). GNOME selects a passive XWayland HUD with the same
painter; explicitly configured X11 clipboard output supports manual paste, not
typing (Shell/Mutter 50.4 has isolated-session evidence, not full desktop
lifecycle certification). Presentation and output remain decoupled:
`audio.Recorder`, `speech.Transcriber`, `overlay.Overlay`, and
`output.Dispatcher` are four independent interfaces, and only the last two are
desktop-specific.

## Architecture & Invariants

```
CLI (`start`/`stop`/`toggle`) ──▶ Unix socket ($XDG_RUNTIME_DIR/mavor.sock) ──▶ `mavor daemon`
  ├── state.Machine (Idle ⇄ Recording ⇄ Transcribing FSM)
  ├── audio.Recorder (parec/PipeWire) + audio.VAD + audio.Ducker (pactl/wpctl + OSC)
  ├── speech.Transcriber ──▶ speech.LoadedPreview (provisional preview / qualified final backup)
  ├── overlay.Overlay (layer-shell or GNOME XWayland HUD, shared painter)
  └── output.Dispatcher (wtype + wl-copy)
```

Critical invariants (do not break):

- **No `engine` key:** `model` in `config.toml` decides the *runtime*
  (whisper.cpp or sherpa-onnx ONNX Runtime) via `internal/models`; runtime plus
  `[advanced]` decides *placement* (`in-process`, `local-server`, `subprocess`,
  `remote`) via `models.Select` and `speech.Resolve`.
- **Provisional preview never emits:** The main model is authoritative on
  success. Only a failed supervised local GPU-enabled main request may use the
  already-running companion's finalized, fully covered text from that same
  recording, with a visible warning and retained source (missing/incomplete
  backup retains the original error; startup, cancellation, CPU, and remote
  failures are excluded — see [qualified exception](docs/design/visible-model-initialization.md#the-qualified-exception)).
  `after-stop` uses one final `Transcribe`;
  [live-final modes](docs/reference/incremental-final-transcription.md)
  (selected by default under `advanced.final_mode = "auto"` for catalog models)
  finish main work begun during capture, with complete-WAV replay on ordinary
  failure, but no failed GPU request replay before qualified companion
  selection.
- **`[BLANK_AUDIO]` is a transcript, not an error:** Whisper emits
  `[BLANK_AUDIO]`, `(machine whirring)`, and `*coughs*` as ordinary tokens.
  `speech.StripNonSpeech` must run *before* the daemon's empty-transcript guard.
- **Build is cgo, always:** `CGO_ENABLED=0` does not work; a C toolchain is
  required (`linux/amd64` releases). **The distribution unit is a directory:**
  `bin/mavor` dynamically links `libsherpa-onnx-c-api.so` and
  `libonnxruntime.so` ([`scripts/sherpa-libs.sh`](scripts/sherpa-libs.sh),
  RUNPATH rewritten to `$ORIGIN:$ORIGIN/../lib` by
  [`scripts/fix-rpath.sh`](scripts/fix-rpath.sh)). Test-only build tags:
  `integration`, `e2e`, `gnome`.
- **Benchmark truth rules:** A backend that did not run must be named with the
  reason (no silent gaps), and a GPU column requires proof of a live GPU backend
  and enumerated device. Never hand-edit
  [`docs/reports/model-benchmarks.md`](docs/reports/model-benchmarks.md) — rerun
  `just bench`.
- **Catalog & config single sources:** Model names always begin with their
  family (`whisper-base.en`, no bare aliases). `config.Default()` is the single
  source of defaults.

See [`docs/reference/how-mavor-works.md`](docs/reference/how-mavor-works.md)
for daemon internals and
[`docs/reference/repository-and-cli.md`](docs/reference/repository-and-cli.md)
for the directory layout, CLI commands, and build/benchmark details.

## Build, Test, and Committing

- **Quality gates:** `just check` (format, lint, `lint-tagged`, unit tests);
  `just check-ci` (read-only gate, run by `pre-commit` hook); `just done`
  (end-of-session gate).
- **Tagged suites:** `just lint-tagged` runs `go vet -tags=...` across
  `integration`, `e2e`, and `gnome`. Plain `go build -tags=...` ignores
  `_test.go` files and misses signature drift.
- **Tests & builds:** `just test` (unit), `just test-int` (headless Sway),
  `just test-e2e` (real model), `just build` (populates `bin/`),
  `just install`, `just deploy`, `just doctor`, `just dev`, `just storybook`,
  `just bench`. Full recipe table in
  [`docs/reference/repository-and-cli.md#justfile-recipes`](docs/reference/repository-and-cli.md#justfile-recipes).
- **Dev container:** [`yolo-jail.toml`](yolo-jail.toml) carries Sway, PipeWire,
  `wtype`, `wl-clipboard`, `whisper-cpp`, and C toolchain. Edit via
  `configuring-the-jail`; `install.nix` changes need a human restart.
- **Committing:** One coherent idea per commit; conventional subjects (`feat:`,
  `fix:`, `docs:`, `chore:`, `refactor:`, `test:`). Never pass `--no-verify`.
  New/changed behavior requires a test in the same commit (bug = failing test
  first). Work on the current branch; end with clean `git status` and passing
  `just done`.
