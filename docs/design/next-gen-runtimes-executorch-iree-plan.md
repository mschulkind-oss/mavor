---
status: accepted
stage: DECIDED
planning-actions: none
depends-on:
  - next-gen-runtimes-executorch-iree.md
next: "Frozen (D1): do not start Task s1 until an owner-confirmed model triggers a measured latency, memory, or upstream-artifact unfreeze gate"
---

# Plan: Next-generation AOT runtimes (ExecuTorch / IREE)

**Status:** 2026-12-18. Completed against the tree, written against `d03fc98`. **Frozen under D1** — do not execute any task until an explicit unfreeze trigger holds.
**Design:** [`next-gen-runtimes-executorch-iree.md`](next-gen-runtimes-executorch-iree.md).

**Precedence:**
1. The design doc wins on behavior. If this plan implies different behavior, the plan is wrong.
2. The tree wins on fact — cosmetic drift only (moved line, renamed helper with the same role). Follow the tree and note it in the report and commit.
3. This plan is advice and is the first thing to be wrong. Never twist code to match the plan.

**Stop and report (do not commit)** when any non-cosmetic assumption breaks: the D1 unfreeze trigger is not confirmed, a predicted red test does not fail as expected, a named file is dirty with unrelated work, a named symbol is gone, the fix requires files outside the task's fence, or an unrelated gate fails outside the task's scope.

## Map

Files touched **only after** Task `s1` confirms an unfreeze trigger and selects either IREE (`RuntimeIREE`) or ExecuTorch (`RuntimeExecuTorch`):

| Path | Change |
| :--- | :--- |
| `docs/design/next-gen-runtimes-executorch-iree.md` | Record the triggering model, `mavor-bench` spike proof, and D4 runtime selection in Task `s1`; stamp `stage: BUILT` and `Built: Yes` in Task `s4` |
| `internal/models/runtime.go` | Add the selected `Runtime` constant (`RuntimeIREE` or `RuntimeExecuTorch`), map its `KnownModel.Engine` in `RuntimeFor` (`~line 48`), allow `PlacementRemote` in `Select` (`~line 102`), and default to `PlacementLocalServer` (`~line 128`) |
| `internal/models/catalog.go` | Add the triggering catalog entry with family-prefixed `Name`, `Engine`, `TargetDir`, `Filename`, `URL`, `Format`, and `MeasuredRTF` |
| `internal/models/runtime_test.go` | Add runtime routing, `PlacementLocalServer`/`PlacementRemote` selection, `PlacementSubprocess` refusal, and `TestEveryCatalogModelHasARuntime` coverage |
| `internal/speech/modelpath.go` | Add `<Runtime>ModelDir` and `<Runtime>ModelPath` helpers for `.vmfb`/`.so` or `.pte` artifacts under `cfg.Paths.Models` |
| `internal/speech/aot.go` | **new** — `Resolve<Runtime>Binary`, `<Runtime>ServerCommand`, and any worker-specific HTTP/subprocess adapter implementing `speech.Transcriber` |
| `internal/speech/aot_test.go` | **new** — unit tests for binary resolution, argv construction (`--no-gpu`, `-t`), worker crash / non-zero exit handling, and GPU-refusal error propagation |
| `internal/speech/factory.go` | Resolve local artifact path in `Resolve` (`~line 59`) with actionable `mavor models pull` hint; instantiate supervised `local-server` or `remote` `Transcriber` in `FactoryForWithOptions` (`~line 301`) |
| `internal/speech/factory_test.go` | Add `Resolve` missing-artifact error test and `FactoryFor` placement/supervisor wiring tests |
| `cmd/mavor/doctor.go` | Add runtime branches in `isModelInstalled` (`~line 255`), `installedModelPath` (`~line 269`), and `checkRuntime` (`~line 706`) |
| `cmd/mavor/gpu.go` | Add runtime probe in `checkGPU` (`~line 224`) and `gpuReport` (`~line 236`) reporting live enumerated Vulkan/GPU device or explicit refusal |
| `cmd/mavor/transcribe_cmd.go` | Reject `--word-timestamps` explicitly (`~line 145`) unless the AOT worker supports `WordTranscriber` |
| `cmd/mavor/vocabulary_check.go` | Report the runtime's actual vocabulary mechanism (`~line 71`) instead of falling through to sherpa hotwords |
| `cmd/mavor/doctor_test.go`, `cmd/mavor/gpu_test.go` | Add unit tests for `mavor doctor` runtime check, binary-missing hint, and GPU device truth reporting |
| `cmd/mavor-bench/engines.go`, `cmd/mavor-bench/report.go` | Add AOT backend definition and explicit *What this run could not measure* absence reporting when the worker or GPU is unavailable |
| `docs/reference/how-mavor-works.md`, `docs/reference/repository-and-cli.md`, `docs/roadmap.md` | Document the shipped runtime seam and update roadmap item 16 |

## Reuse

- `internal/speech/crisp.go` (`ResolveCrispBinary`, `CrispServerCommand` at `:17-85`) and `internal/speech/modelpath.go` (`CrispModelDir`, `CrispModelPath` at `:139-174`) are the exact blueprint for an isolated HTTP `local-server` runtime. Mirror their binary-lookup, argv, and model-path layout.
- `speech.Supervisor` (`internal/speech/supervisor.go:24-85`) and `speech.NewServerTranscriber` (`internal/speech/server.go`) already manage warm child-process lifecycle, loopback port selection, `/health` readiness polling, `NoGPU`, and opt-in `AllowCPUFallback`. Reuse them for any HTTP-capable AOT worker rather than writing a second process supervisor.
- `cmd/mavor/gpu.go` (`ggmlGPUReport` at `:255`, `gpuDevices` at `:194`) already enforces truthful GPU reporting and `gpu = "off"` handling. Reuse its reporting shape so the AOT runtime never claims acceleration without live device enumeration.
- `cmd/mavor-bench/report.go` (`:194-200`) and `cmd/mavor-bench/catalog.go` (`:67`) already render *What this run could not measure* for absent backends and models; plug the AOT backend into that exact absence list.
- `internal/daemon/` needs no changes: the daemon talks exclusively to `speech.Transcriber` (`internal/speech/speech.go:25-30`).

## Traps

- **`models.RuntimeFor` silently falls through to `RuntimeSherpa`.** `internal/models/runtime.go:46-58` returns `RuntimeSherpa` for any unrecognized `KnownModel.Engine`. **Constraint:** add the new `Engine` case in `RuntimeFor` alongside the catalog entry, or the model will silently route to `sherpa-onnx`.
- **`models.Select` silently defaults unknown runtimes to `PlacementInProcess`.** Both the `server != ""` allow-list (`internal/models/runtime.go:102`) and the default placement switch (`:128-141`) must include the new runtime constant, or `Select` either rejects `advanced.server` or picks `PlacementInProcess` (violating D3).
- **Dead nested `RuntimeCrisp` block inside `RuntimeLlama` in `internal/speech/factory.go:246-270`.** Do not copy that nesting. Add the new runtime branch at top level beside `if res.Runtime == models.RuntimeCrisp` (`:301-337`) before the `Placement` switch (`:339`).
- **`checkRuntime` in `cmd/mavor/doctor.go:706-717` defaults unhandled `PlacementLocalServer` runtimes to `whisper-server`.** **Constraint:** add an explicit branch for the new runtime's worker binary in `checkRuntime`, or `mavor doctor` will falsely report `whisper-server is not in $PATH`.
- **`checkGPU` and `gpuReport` in `cmd/mavor/gpu.go:224-253` default unhandled runtimes to `whisper-cli`.** **Constraint:** handle the new runtime explicitly in both functions so `mavor doctor` probes the actual AOT worker for live GPU device enumeration.
- **`cmd/mavor/vocabulary_check.go:71-101` falls through to sherpa hotwords for unhandled runtimes.** **Constraint:** add an explicit branch before the sherpa `switch` so `mavor doctor` does not claim hotword boosting for an AOT runtime that ignores it.
- **`TestEveryCatalogModelHasARuntime` (`internal/models/runtime_test.go:41-49`) enumerates valid `Runtime` constants.** Update its `switch` when adding the new `Runtime` constant.

## Tasks

### Task s1: Verify unfreeze trigger and run `mavor-bench` AOT spike

- **After:** none
- **Seat:** design
- **Waits on questions:** none
- **Criteria:**
  - **c1:** Owner-confirmed triggering model is recorded with a reproducible `mavor-bench` baseline proving at least one D1 trigger holds (RTF `>= 0.5` across `whisper.cpp`, `sherpa-onnx`, `llama.cpp`, and `crispasr`; peak RSS above host budget; or official upstream `.pte`/`.vmfb` with no usable GGML/GGUF/ONNX export).
  - **c2:** An out-of-tree isolated worker spike of the matching AOT runtime (IREE `.vmfb`/`.so` or ExecuTorch `.pte`) is benchmarked on the same fixture with live GPU device enumeration for any GPU row, settling D4 without modifying `yolo-jail.toml`, CI, or `bin/mavor` linkage.
  - **c3:** `docs/design/next-gen-runtimes-executorch-iree.md` records the measured `mavor-bench` comparison, names the single winning runtime constant (`RuntimeIREE` or `RuntimeExecuTorch`), its artifact extension, and its worker CLI/HTTP contract, and updates D1/D4 notes.
- **Settled (do not re-open):**
  - Keep IREE and ExecuTorch frozen until at least one D1 trigger is measured on a target catalog model.
  - Neither IREE nor ExecuTorch is pre-selected ahead of a trigger (D4); upstream artifact availability and the `mavor-bench` spike settle which one goes first.
  - Never record projected or unmeasured numbers in benchmark tables; every GPU row requires proof of a live GPU backend and enumerated device.
  - Do not add `torch-mlir`, `iree-compile`, or PyTorch `torch.export` to `yolo-jail.toml` or CI while frozen.
- **Preconditions:** **Frozen gate.** Owner has explicitly unfrozen this design and named the candidate model; clean worktree on `d03fc98`. Stop and report immediately if no D1 unfreeze trigger is confirmed.
- **Change:**
  - Run `mavor-bench` on the triggering model across applicable shipped runtimes and against the out-of-tree AOT worker binary on the same WAV fixture.
  - Update `docs/design/next-gen-runtimes-executorch-iree.md` with the measured trigger evidence, the D4 runtime ruling, and the exact worker binary name, artifact path convention, and `/health` + transcription endpoint contract for Task `s2`.
- **Gates:** `just check`
- **Fences:** `docs/design/next-gen-runtimes-executorch-iree.md` and benchmark evidence only; do not modify `yolo-jail.toml`, `scripts/`, `internal/`, or `cmd/` (tier-3).
- **Commit message:** `docs(design): record AOT unfreeze trigger and mavor-bench spike ruling`
- **Report:** exact `mavor-bench` command and JSON/table output, live GPU device enumeration output (if GPU row), chosen D4 runtime, and `just check` output.

### Task s2: Add catalog-driven AOT `models.Runtime`, artifact resolution, and isolated `speech.Transcriber`

- **After:** s1
- **Seat:** build
- **Waits on questions:** none
- **Criteria:**
  - **c1:** `models.Runtime` gains the single D4-selected constant (`RuntimeIREE` or `RuntimeExecuTorch`), `models.Catalog` carries the triggering family-prefixed model entry, `models.RuntimeFor` maps its `Engine` to that constant, and `models.Select` derives `PlacementLocalServer` by default, allows `PlacementRemote` when `advanced.server` is set, and rejects `PlacementSubprocess`. Zero `engine` key is added to `config.Config`.
  - **c2:** `speech.Resolve` validates the local `.vmfb`/`.so` or `.pte` artifact via `internal/speech/modelpath.go` and fails hard with an actionable `mavor models pull <model>` error when missing (skipped for `PlacementRemote`).
  - **c3:** `speech.FactoryForWithOptions` constructs an isolated `local-server` (via `speech.Supervisor` + `NewServerTranscriber` or worker adapter) or `remote` `speech.Transcriber` with `NoGPU` and opt-in `AllowCPUFallback` wired — zero in-process cgo linkage into `bin/mavor`.
  - **c4:** Worker crash, non-zero exit, or incompatible shader/driver returns a structured error from `Transcribe` without crashing the daemon.
- **Settled (do not re-open):**
  - `model` in `config.toml` selects the runtime via `internal/models`; `config.toml` never gains an `engine` key (D2).
  - Initial AOT integration runs behind an isolated `local-server` or worker process implementing `speech.Transcriber`; no in-process cgo linking into `bin/mavor` (D3).
  - Missing artifact fails at `speech.Resolve` with an actionable `mavor models pull` hint; GPU refusal never silently falls back to CPU unless `cfg.Advanced.CPUFallback` is explicitly enabled.
- **Preconditions:** Task `s1` landed naming the D4 runtime constant (`<RuntimeConst>`), engine string (`<engine>`), and catalog model name (`<model-name>`); `go test ./internal/models/... ./internal/speech/...` green. Stop and report on non-cosmetic drift.
- **Tests first:** add `TestAOTRuntimeSelection` in `internal/models/runtime_test.go` and `TestResolveMissingAOTArtifact` in `internal/speech/factory_test.go` (substituting the concrete `<RuntimeConst>` and `<model-name>` settled in Task `s1`):

```go
// internal/models/runtime_test.go (red test template — substitute s1's RuntimeConst and model name)
func TestAOTRuntimeSelection(t *testing.T) {
	const model = "<model-name>"
	if got := RuntimeFor(model); got != RuntimeAOT {
		t.Fatalf("RuntimeFor(%q) = %q, want %q", model, got, RuntimeAOT)
	}
	sel, err := Select(model, "auto", "")
	if err != nil || sel.Placement != PlacementLocalServer {
		t.Fatalf("Select(auto) = %+v, err=%v; want local-server", sel, err)
	}
	if _, err := Select(model, "subprocess", ""); err == nil {
		t.Fatalf("Select(subprocess) unexpectedly succeeded for AOT runtime")
	}
	sel, err = Select(model, "", "http://127.0.0.1:9000")
	if err != nil || sel.Placement != PlacementRemote {
		t.Fatalf("Select(remote) = %+v, err=%v; want remote", sel, err)
	}
}
```

```go
// internal/speech/factory_test.go (red test template — substitute s1's model name)
func TestResolveMissingAOTArtifact(t *testing.T) {
	cfg := config.Default()
	cfg.Model = "<model-name>"
	cfg.Paths.Models = t.TempDir()
	_, err := Resolve(cfg)
	if err == nil || !strings.Contains(err.Error(), "mavor models pull "+cfg.Model) {
		t.Fatalf("Resolve missing AOT artifact err = %v, want mavor models pull hint", err)
	}
}
```

  Run `go test ./internal/models -run TestAOTRuntimeSelection` and `go test ./internal/speech -run TestResolveMissingAOTArtifact` (red: undefined runtime constant / wrong `RuntimeSherpa` fallback).
- **Change:**
  - `internal/models/runtime.go`: add `<RuntimeConst>` (`~line 18`), `Engine` case in `RuntimeFor` (`~line 55`), allow-list entry in `Select` (`~line 102`), and `PlacementLocalServer` default case (`~line 137`).
  - `internal/models/catalog.go`: append the triggering `KnownModel` entry.
  - `internal/models/runtime_test.go`: add `<RuntimeConst>` to `TestEveryCatalogModelHasARuntime` (`~line 44`) and add `TestAOTRuntimeSelection`.
  - `internal/speech/modelpath.go`: add `<Runtime>ModelDir` and `<Runtime>ModelPath` mirroring `CrispModelDir`/`CrispModelPath` (`~line 139-174`).
  - `internal/speech/aot.go` (new): add binary resolver and `<Runtime>ServerCommand` mirroring `internal/speech/crisp.go:17-85`, forwarding `ModelPath`, `Threads`, `NoGPU`, and host/port.
  - `internal/speech/aot_test.go` (new): cover binary lookup, `--no-gpu` flag, non-zero worker exit error wrapping, and context cancellation.
  - `internal/speech/factory.go`: add artifact validation case in `Resolve` (`~line 100`) and top-level `if res.Runtime == <RuntimeConst>` branch in `FactoryForWithOptions` (`~line 337`) wiring `Supervisor` with `AllowCPUFallback: cfg.Advanced.CPUFallback`.
- **Gates:** `go test -race ./internal/models/... ./internal/speech/...`
- **Fences:** only `internal/models/` and `internal/speech/`; do not touch `internal/config/`, `internal/daemon/`, or `cmd/` (tier-3).
- **Commit message:** `feat(speech): add catalog-driven AOT runtime selection and isolated worker`
- **Report:** red test output, green `-race` gate output, and any tree drift.

### Task s3: Wire `mavor doctor`, GPU truth checks, CLI switches, and `mavor-bench` reporting

- **After:** s2
- **Seat:** build
- **Waits on questions:** none
- **Criteria:**
  - **c1:** `mavor doctor` checks model installation (`isModelInstalled`, `installedModelPath`), worker binary presence (`checkRuntime`), and live GPU device enumeration (`checkGPU`, `gpuReport`) for the new runtime — reporting live GPU backend + device or explicit refusal with zero silent CPU fallback.
  - **c2:** `mavor transcribe --word-timestamps` (`cmd/mavor/transcribe_cmd.go:145`) and `vocabularyMechanism` (`cmd/mavor/vocabulary_check.go:71`) handle the new runtime explicitly instead of falling through to sherpa defaults.
  - **c3:** `cmd/mavor-bench` lists the AOT backend in *What this run could not measure* with the exact reason whenever the worker binary or GPU device is absent, and only populates a GPU column with live device proof.
- **Settled (do not re-open):**
  - Never claim GPU acceleration without live device enumeration from the actual runtime process.
  - Unmeasured runtimes in `mavor-bench` are listed in *What this run could not measure* with the exact reason — never omitted silently and never populated with projected numbers.
- **Preconditions:** Task `s2` landed; `go test ./internal/models/... ./internal/speech/... ./cmd/mavor/... ./cmd/mavor-bench/...` green. Stop and report on non-cosmetic drift.
- **Tests first:** add `TestAOTGPUReportRefusesUnenumeratedDevice` in `cmd/mavor/gpu_test.go`:

```go
// cmd/mavor/gpu_test.go (red test template — substitute s1's model name)
func TestAOTGPUReportRefusesUnenumeratedDevice(t *testing.T) {
	cfg := config.Default()
	cfg.Model = "<model-name>"
	ok, msg := gpuReport(cfg, nil, []string{"/dev/dri/renderD128"})
	if !strings.Contains(msg, "no GPU backend") || strings.Contains(msg, "whisper-cli") {
		t.Fatalf("gpuReport(no backend) = (ok=%v, %q), want explicit AOT refusal without whisper-cli fallback", ok, msg)
	}
}
```

  Run `go test ./cmd/mavor -run TestAOTGPUReportRefusesUnenumeratedDevice` (red: `gpuReport` falls through to `whisper-cli`).
- **Change:**
  - `cmd/mavor/doctor.go`: add `<RuntimeConst>` cases in `isModelInstalled` (`~line 255`), `installedModelPath` (`~line 269`), and `checkRuntime` (`~line 711`).
  - `cmd/mavor/gpu.go`: add `<RuntimeConst>` probe helper and branches in `checkGPU` (`~line 224`) and `gpuReport` (`~line 236`).
  - `cmd/mavor/transcribe_cmd.go`: add `<RuntimeConst>` to the `--word-timestamps` guard (`~line 145`) unless the worker implements `WordTranscriber`.
  - `cmd/mavor/vocabulary_check.go`: add explicit `<RuntimeConst>` branch in `vocabularyMechanism` (`~line 83`).
  - `cmd/mavor-bench/engines.go` and `cmd/mavor-bench/report.go`: register the AOT backend and ensure absence is emitted in *What this run could not measure*.
  - `cmd/mavor/doctor_test.go`, `cmd/mavor/gpu_test.go`, `cmd/mavor-bench/report_test.go`: add unit tests for runtime check, GPU truth refusal, and absent-backend reporting.
- **Gates:** `just check`
- **Fences:** `cmd/mavor/` and `cmd/mavor-bench/` only; do not touch `internal/config/` or `docs/` (tier-3).
- **Commit message:** `feat(cli): wire AOT runtime diagnostics, GPU truth checks, and bench absence reporting`
- **Report:** red test output, green `just check` output, and any tree drift.

### Task s4: Update reference docs, design ledger, and roadmap

- **After:** s3
- **Seat:** docs
- **Waits on questions:** none
- **Criteria:**
  - **c1:** `docs/reference/how-mavor-works.md` and `docs/reference/repository-and-cli.md` document the shipped AOT runtime seam and worker placement accurately.
  - **c2:** `docs/design/next-gen-runtimes-executorch-iree.md` updates `stage: BUILT` and marks Decision Ledger D1–D4 `Built` rows as `Yes`; `docs/design/next-gen-runtimes-executorch-iree-plan.md` updates `stage: BUILT`.
  - **c3:** `docs/roadmap.md` item 16 reflects the shipped/graduated state without duplicating plan state.
- **Settled (do not re-open):** Keep shipped benchmark measurements and any unmeasured runtimes strictly separated; never hand-edit `docs/reports/model-benchmarks.md` (rerun `just bench`).
- **Preconditions:** Task `s3` landed and `just check` green.
- **Change:**
  - `docs/reference/how-mavor-works.md`: add the new runtime to the inference runtimes and `models.Select` tables.
  - `docs/reference/repository-and-cli.md`: add the new runtime files and worker binary prerequisite.
  - `docs/design/next-gen-runtimes-executorch-iree.md`: stamp `stage: BUILT` and mark Decision Ledger `Built` column `Yes`.
  - `docs/design/next-gen-runtimes-executorch-iree-plan.md`: stamp `stage: BUILT`.
  - `docs/roadmap.md`: update or retire item 16 (`~line 58`).
- **Gates:** `just check` and `just done`
- **Fences:** docs only (`docs/reference/how-mavor-works.md`, `docs/reference/repository-and-cli.md`, `docs/design/next-gen-runtimes-executorch-iree*.md`, `docs/roadmap.md`) (tier-3).
- **Commit message:** `docs(runtimes): document shipped AOT runtime seam and update design ledger`
- **Report:** list of updated docs and `just done` output.

## Ships with

- **Unit tests:**
  - `internal/models/runtime_test.go`: `RuntimeFor`, `Select` (`auto` → `local-server`, `server` → `remote`, `subprocess` → error), and `TestEveryCatalogModelHasARuntime`.
  - `internal/speech/factory_test.go` & `internal/speech/aot_test.go`: missing-artifact `Resolve` error with `mavor models pull` hint, binary lookup, `--no-gpu` flag, worker crash/non-zero exit handling, and `AllowCPUFallback` wiring.
  - `cmd/mavor/doctor_test.go` & `cmd/mavor/gpu_test.go`: `checkRuntime` worker-missing error, `gpuReport` live-device vs explicit refusal, and `vocabularyMechanism` handling.
  - `cmd/mavor-bench/report_test.go`: absent AOT backend listed in *What this run could not measure*.
- **Benchmark proof (integration/hardware gate):** `mavor-bench` run in Task `s1` proving the D1 latency or memory trigger on the triggering model with live Vulkan/GPU device enumeration before any production code lands.
- **Docs updated for behavioral claims:** `docs/reference/how-mavor-works.md` (currently lists four runtimes), `docs/reference/repository-and-cli.md`, `docs/design/next-gen-runtimes-executorch-iree.md`, `docs/roadmap.md`.
- **Surfaces:** `mavor models list`/`pull` catalog entry, `mavor doctor` runtime + GPU checks, daemon startup runtime/placement log, `mavor-bench` absence section.
- **Cheap and the implementer's:** internal helper names in `internal/speech/aot.go`, HTTP JSON response struct layout matching the Task `s1` worker, and exact error phrasing as long as it includes the artifact path and `mavor models pull <model>`.
- **Stop and ask:** if an unfreeze request asks for in-process cgo linking into `bin/mavor` before a benchmark proves IPC overhead dominates (violates D3), or asks to add an `engine` key to `config.toml` (violates D2), or asks to ship both IREE and ExecuTorch simultaneously (violates D4).

## Don't

- Don't execute Tasks `s1`–`s4` while D1 remains frozen without an owner-confirmed unfreeze trigger.
- Don't add an `engine` key (such as `engine = "iree"` or `engine = "executorch"`) to `config.toml` — D2 and [`configuration-surface.md`](configuration-surface.md#3-two-axes-welded-into-one-enum) forbid it.
- Don't link IREE or ExecuTorch into `bin/mavor` via cgo for initial integration — D3 requires an isolated `local-server`/worker process until a benchmark proves IPC overhead dominates.
- Don't add `torch-mlir`, `iree-compile`, or PyTorch `torch.export` to `yolo-jail.toml` or CI before Task `s1` proves the trigger.
- Don't hand-edit `docs/reports/model-benchmarks.md` or insert projected numbers — rerun `just bench` and list unmeasured backends in *What this run could not measure*.
- Don't silently fall back to CPU when GPU execution fails — honor `cfg.Advanced.CPUFallback` and report live GPU device enumeration truthfully.
