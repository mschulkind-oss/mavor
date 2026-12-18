---
title: "AOT runtimes (ExecuTorch and IREE) stay frozen until a measured model demands them"
author: "Matthew Schulkind"
date: 2026-12-18
status: accepted
stage: DECIDED
next: "Keep frozen (D1) until a measured benchmark shows a target model that existing runtimes cannot serve within latency or memory targets; then execute next-gen-runtimes-executorch-iree-plan.md (starting with Task s1)"
tags: [design, architecture, runtimes, executorch, iree, vulkan, ggml, onnx]
summary: "Settled architectural boundary for ahead-of-time compiled inference runtimes (ExecuTorch, IREE): stays frozen while shipped runtimes clear dictation latency and memory targets, and defines the catalog-driven seam and unfreeze gates if ever adopted."
vantage:
  status-chip: true
---

# AOT runtimes (ExecuTorch and IREE) stay frozen until a measured model demands them

**Status:** 2026-12-18. Nothing built; audited against `d03fc98` and [`model-benchmarks.md`](../reports/model-benchmarks.md) (`8b6b929`). Companion implementation plan completed; frozen on [`roadmap.md`](../roadmap.md) under *Deferred / Long-Term Boundaries*.

> **In short.** `mavor`'s shipped runtimes already exceed dictation latency targets by an order of magnitude on CPU and GPU, so ahead-of-time (AOT) compiled runtimes (IREE and ExecuTorch) stay frozen; if a future model ever forces adoption, it plugs into the existing catalog-driven `models.Runtime` and `speech.Transcriber` seam with no `engine` key and starts behind an isolated process boundary.

**Why it matters.** Adding an AOT compiler toolchain (`torch-mlir`/`iree-compile` or PyTorch `torch.export`) plus a new native runtime imposes heavy build, export, and release-packaging costs that cannot pay for themselves while `whisper-base.en` already runs at 10.8× real time on CPU and 36.7× on Vulkan.

**The shape.** Pure catalog-based runtime selection in [`internal/models/`](../../internal/models/) paired with an isolated `local-server` or worker `speech.Transcriber` in [`internal/speech/`](../../internal/speech/), gated behind explicit measured unfreeze criteria.

**Cost.** Defers native SPIR-V kernel fusion and direct PyTorch `.pte` loading until a concrete model hits a measured latency, memory, or export wall; rejects any `engine` config key and rejects speculative cgo linking.

**Start at [Unfreeze triggers and integration boundary](#unfreeze-triggers-and-integration-boundary)** — the gates and seam contract. Everything else falls out of it.

**Needs your ruling:** None (designer decisions recorded in [Decision Ledger](#decision-ledger); owner may overturn).

**Reads with:** [`next-gen-runtimes-executorch-iree-plan.md`](./next-gen-runtimes-executorch-iree-plan.md) (completed companion implementation plan, frozen under D1 until an unfreeze trigger holds), [`model-benchmarks.md`](../reports/model-benchmarks.md) (measured speed and memory for shipped runtimes), [`configuration-surface.md`](./configuration-surface.md) (no-`engine`-key and cgo-always invariants), [`open-weight-models-and-runtimes.md`](../research/open-weight-models-and-runtimes.md) (broader runtime landscape), [`how-mavor-works.md`](../reference/how-mavor-works.md) (daemon seams), [`roadmap.md`](../roadmap.md) (deferred priority placement).

---

> [!WARNING]
> **Frozen, and entirely unbuilt.** Neither IREE nor ExecuTorch has ever been in this tree or in the dev container, so every claim below about them is a projection from upstream documentation, not a measurement `mavor` took.
>
> An earlier report, `single_model_runtime_benchmark.md`, presented empirical ExecuTorch and IREE figures and was withdrawn as fabricated. Never introduce numbers here without a real `just bench` run behind them.

## Why AOT runtimes are frozen today

`mavor` currently ships four inference runtimes in [`internal/models/runtime.go`](../../internal/models/runtime.go): `whisper.cpp` (GGML), `sherpa-onnx` (ONNX Runtime via in-process cgo), `llama.cpp` (GGUF multimodal audio-LLMs over HTTP/WebSocket), and `crispasr` (GGML/GGUF speech models over HTTP).

Two of those runtimes have measured numbers in [`model-benchmarks.md`](../reports/model-benchmarks.md) (20.00 s `real_speech.wav`, commit `8b6b929`); the other two (`llama.cpp` and `crispasr`) have not yet been benchmarked in that report and are named honestly as unmeasured. IREE and ExecuTorch remain unmeasured projections, kept in a separate table so a benchmark and a brochure are never merged into one column.

**Shipped runtimes** — peak RSS for a single-model process from [`model-benchmarks.md`](../reports/model-benchmarks.md) (GPU rows report host RSS only, excluding VRAM):

| Runtime | Compilation target | Measured speed (`20.00 s` clip) | Peak RSS (small → largest measured) | GPU backend that actually ran | Go daemon interface |
| :--- | :--- | :--- | :--- | :--- | :--- |
| **`whisper.cpp` (GGML)** | Native C++ SIMD / Vulkan | `whisper-base.en`: 10.8× real time (stock CPU), 36.7× (Vulkan GPU) | 119 MB (`whisper-base.en` Vulkan host RSS) / 306 MB (stock CPU) → 3.84 GB (`whisper-large-v3` stock CPU) | Vulkan, from a `-DGGML_VULKAN=ON` build; packaged `whisper-cpp` is CPU-only | `local-server` HTTP, `subprocess`, or `remote` |
| **`sherpa-onnx` (ONNX Runtime)** | C++ ONNX Runtime | `zipformer-streaming-20m`: 15.4×; `parakeet-tdt-0.6b-v2`: 3.8×; `canary-1b`: 1.7× (all CPU) | 113 MB (`zipformer-streaming-20m`) / 152 MB (`zipformer-streaming`) → 2.27 GB (`canary-1b`), 3.38 GB (`cohere-transcribe`) | **None.** `sherpa-onnx-go-linux` vendors a CPU-only ONNX Runtime with no execution-provider libraries; a GPU request silently falls back to CPU | In-process cgo |
| **`llama.cpp` (GGUF)** | Native C++ SIMD / Vulkan | Not yet measured in [`model-benchmarks.md`](../reports/model-benchmarks.md) | Not yet measured | Depends on host `llama-server` build | `local-server` or `remote` HTTP/WebSocket |
| **`crispasr` (GGML/GGUF)** | Native C++ SIMD / Vulkan | Not yet measured in [`model-benchmarks.md`](../reports/model-benchmarks.md) | Not yet measured | Depends on `crisp-asr` build | `local-server` or `remote` HTTP |

**Unmeasured AOT candidates** — upstream documentation claims only, with zero runs in this repository:

| Runtime | Artifact format | Claimed advantage | Linux GPU backend | Go daemon interface | Cost to evaluate |
| :--- | :--- | :--- | :--- | :--- | :--- |
| **IREE** | Compiled `.vmfb` (VM FlatBuffer) / `.so` | Whole-graph operator fusion; no runtime graph interpreter | Native SPIR-V Vulkan | Worker subprocess or C-ABI (cgo) | MLIR/LLVM toolchain in the dev container plus `torch-mlir` export per model |
| **ExecuTorch** | Exported `.pte` (PyTorch Edge FlatBuffer) | Direct PyTorch 2.0 `torch.export` without ONNX schema drift | Vulkan delegate / XNNPACK (CPU) | Worker subprocess or C-API shared library | PyTorch 2.0 export step per model plus a second native C++ runtime |

Adding either runtime no longer breaks a pure-Go build: `mavor` is already cgo-always with a directory distribution (`bin/mavor` plus `$ORIGIN:$ORIGIN/../lib`, see [`configuration-surface.md`](./configuration-surface.md) [§4](./configuration-surface.md#4-the-build-is-cgo-always)). What remains expensive is a second native ML toolchain, per-model export maintenance, and extra shared libraries in every release archive. At 10.8× real time on CPU and 36.7× on Vulkan for `whisper-base.en` (and 3.8× on CPU for `parakeet-tdt-0.6b-v2`), raw latency gives no reason to pay that cost today.

---

## Architectural taxonomy and export pipelines

In this document, **ahead-of-time (AOT) compilation** means lowering a model's computation graph into native CPU instructions or Vulkan SPIR-V shaders before deployment, rather than traversing an operator graph at inference time.

- **Graph interpreter runtimes (`sherpa-onnx`, `whisper.cpp`):** load a portable model file (`.onnx`, `.ggml`/`.gguf`) and dispatch operators at runtime. High portability and mature ASR catalogs, with per-operator dispatch and intermediate tensor buffers.
- **AOT compilers (IREE / MLIR):** compile a model graph through MLIR and LLVM into target-specific binaries (`.vmfb` Vulkan SPIR-V shaders or `.so` native libraries), fusing adjacent operators (such as LayerNorm + Linear + GELU) to reduce memory round-trips.
- **Modular on-device delegates (ExecuTorch):** export PyTorch 2.0 graphs via `torch.export` into `.pte` FlatBuffer bytecode partitioned across hardware delegates (XNNPACK for CPU, Vulkan for Linux GPUs), avoiding PyTorch-to-ONNX conversion gaps.

### IREE AOT pipeline (PyTorch → MLIR → SPIR-V / LLVM)

```mermaid
flowchart LR
    PT["PyTorch Model (Whisper / Conformer)"] -->|torch-mlir| MLIR["Linalg / TOSA MLIR Graph"]
    MLIR -->|iree-compile| IREE["IREE Compiler (Fusion & Memory Planning)"]
    IREE -->|vulkan-spirv| VMFB["model.vmfb (SPIR-V Shader Binary)"]
    IREE -->|llvm-cpu| SO["model.so (Native x86_64 Shared Lib)"]
```

### ExecuTorch pipeline (PyTorch 2.0 → `.pte`)

```mermaid
flowchart LR
    PT2["PyTorch 2.0 Graph"] -->|torch.export| EX["ExportedProgram"]
    EX -->|to_edge| EDGE["Edge IR Dialect"]
    EDGE -->|XNNPACK / Vulkan Delegate| PTE["model.pte (FlatBuffer Bytecode)"]
```

---

## Unfreeze triggers and integration boundary

### Explicit unfreeze triggers

Phases beyond the shipped runtimes remain frozen unless at least one of the following measurable conditions holds:

1. **Latency wall:** a catalog target model that `mavor` wants to ship cannot reach `< 0.5` RTF (≥ 2× real time) on CPU or Vulkan GPU across `whisper.cpp`, `sherpa-onnx`, `llama.cpp`, and `crispasr`.
2. **Memory ceiling:** peak RSS on existing runtimes exceeds the host budget for a target catalog model, and an AOT spike demonstrates a verified RSS reduction in `mavor-bench` on the same fixture.
3. **Upstream artifact availability:** a desired open-weight ASR model ships official `.pte` or `.vmfb` artifacts with no usable GGML/GGUF or ONNX export.

Neither IREE nor ExecuTorch is pre-selected ahead of a trigger. Whichever runtime matches the triggering model's upstream export path and proves the win in a `mavor-bench` spike goes first.

### Pure decision core vs. effectful shell

If an unfreeze trigger is met, the new runtime must preserve `mavor`'s existing runtime/placement split rather than introducing a parallel configuration surface:

- **Pure decision core (`internal/models`):** `models.Catalog` and `models.RuntimeFor` remain the sole mapping from a family-prefixed model name to its `models.Runtime` (a new constant such as `RuntimeIREE` or `RuntimeExecuTorch`). `models.Select` derives `models.Placement` from runtime plus `[advanced]`. **`config.toml` never gains an `engine` key** (preserving [`configuration-surface.md`](./configuration-surface.md) [§3](./configuration-surface.md#3-two-axes-welded-into-one-enum)).
- **Effectful shell (`internal/speech`):** `speech.Resolve` validates the local artifact path (`.vmfb`/`.so` or `.pte`) and `speech.Factory` builds a `speech.Transcriber` implementation ([`internal/speech/speech.go`](../../internal/speech/speech.go#L25-L30)).
- **Process boundary and one-writer rule:** the daemon's serialized transcription loop (`internal/daemon`) stays the sole caller of `Transcriber.Transcribe`. Any initial AOT integration runs behind an isolated `local-server` or worker subprocess boundary rather than linking a second C++ ML runtime into `bin/mavor`; in-process cgo linking is considered only if a benchmark proves IPC overhead dominates total latency.

### Failure modes, GPU truth, and forbidden behavior

| Condition | Required behavior | Observable evidence |
| :--- | :--- | :--- |
| Missing `.vmfb` / `.pte` artifact or runtime binary | Fail at `speech.Resolve` (daemon startup and `mavor doctor`) with actionable `mavor models pull` / install hint. | Hard startup error; `mavor doctor` check fails with exact path. |
| GPU delegate requested (`gpu = "auto"` / `"on"`) but no Vulkan device enumerates | Never silently fall back to CPU; fail loudly or follow `mavor`'s explicit CPU-fallback opt-in contract. | Startup log and `mavor doctor` name the live backend and enumerated GPU device, or the explicit refusal reason. |
| Incompatible SPIR-V shader / driver or runtime crash | Worker process exits non-zero; daemon reports transcription failure cleanly without crashing the daemon. | Structured `ERROR` log with exit status and stderr snippet; daemon returns to `Idle`. |
| Unmeasured runtime in benchmarks | Listed in *What this run could not measure* with the exact reason. | Never omitted silently and never populated with projected numbers. |

**Forbidden behavior:**

- **Never revive an `engine` key in `config.toml`** (such as `engine = "iree"`).
- **Never claim GPU acceleration without live device enumeration** from the actual runtime process.
- **Never link an experimental AOT toolchain into the default release binary** before a `mavor-bench` spike proves the trigger.

---

## Alternatives considered

| Alternative | Verdict |
| :--- | :--- |
| Add `engine = "iree"` or `engine = "executorch"` to `config.toml` | **Rejected.** Violates the core invariant in [`configuration-surface.md`](./configuration-surface.md) [§3](./configuration-surface.md#3-two-axes-welded-into-one-enum): `model` selects the runtime via `internal/models`; `[advanced]` selects placement. |
| Link IREE or ExecuTorch directly into `bin/mavor` via cgo from day one | **Rejected for initial integration.** Couples daemon crash isolation and every release archive to an unproven C++ runtime before IPC overhead is measured. |
| Build a speculative IREE/ExecuTorch prototype now for `whisper-base.en` | **Rejected.** `whisper-base.en` already runs at 10.8× real time on CPU and 36.7× on Vulkan; optimizing it further adds toolchain complexity for zero user-visible win. |
| Pre-commit to IREE over ExecuTorch (or vice versa) today | **Rejected.** Upstream ASR export support shifts rapidly; the triggering model's native artifact availability should decide which runtime spikes first. |

---

## Non-goals

- Adding `torch-mlir`, `iree-compile`, or PyTorch `torch.export` to [`yolo-jail.toml`](../../yolo-jail.toml) or CI while frozen.
- Replacing `whisper.cpp`, `sherpa-onnx`, `llama.cpp`, or `crispasr`.
- Maintaining custom PyTorch-to-MLIR or PyTorch-to-`.pte` model export pipelines inside `mavor` without an active unfreeze trigger.
- Reintroducing unverified or projected latency/memory figures into benchmark reports.

---

## Risks

| Risk | Mitigation |
| :--- | :--- |
| Projected upstream claims get mistaken for `mavor` measurements | Keep shipped measurements and unmeasured projections in separate tables; require a `just bench` run before unfreezing. |
| Upstream PyTorch / MLIR export breaks across ASR model updates | Require official upstream `.pte` / `.vmfb` artifacts or a pinned, reproducible export recipe as part of any unfreeze spike. |
| Vulkan SPIR-V shader incompatibilities across Mesa RADV/ANV/NVIDIA drivers | Isolate AOT execution in a worker/`local-server` process and enforce live GPU device verification in `mavor doctor` and `mavor-bench`. |
| Release archive and RPATH bloat from a second native ML runtime | Keep AOT runtimes out of the default cgo link set until a spike proves IPC overhead justifies in-process linking. |

---

## What done looks like (if unfrozen)

If a future model meets an unfreeze trigger, the work is complete only when:

1. **Measured justification:** a real [`mavor-bench`](../../cmd/mavor-bench) run on target hardware demonstrates the latency or memory win on the triggering model, with live backend/device proof for any GPU row.
2. **Catalog-driven seam:** `models.Catalog`, `models.RuntimeFor`, `models.Select`, and `speech.Resolve` select the runtime from the model name alone, with zero `engine` config keys.
3. **Truthful diagnostics:** `mavor doctor` and daemon startup logs report the resolved runtime, placement, and live GPU device (or explicit refusal), with no silent CPU fallback.
4. **Quality gate:** `just check` passes with unit tests covering `models.Select`, `speech.Resolve`, and failure paths.

---

## Decision Ledger

| ID | Ruling / Decision | Date | Settled in | Built |
| :--- | :--- | :--- | :--- | :--- |
| D1 | Keep IREE and ExecuTorch frozen until a target model hits a measured latency (`< 0.5` RTF unmet across shipped runtimes), memory ceiling, or upstream-artifact trigger _(designer decision; owner may overturn)_. | 2026-12-17 | [Unfreeze triggers and integration boundary](#unfreeze-triggers-and-integration-boundary) | No |
| D2 | Route any future AOT runtime through `models.Catalog`, `models.RuntimeFor`, `models.Select`, and `speech.Resolve`; never revive an `engine` key in `config.toml` _(designer decision aligned with [`configuration-surface.md`](./configuration-surface.md#3-two-axes-welded-into-one-enum); owner may overturn)_. | 2026-12-17 | [Pure decision core vs. effectful shell](#pure-decision-core-vs-effectful-shell) | No |
| D3 | Isolate initial AOT prototypes behind a `local-server` or worker process implementing `speech.Transcriber`, deferring in-process cgo linking unless a benchmark proves IPC overhead dominates _(designer decision; owner may overturn)_. | 2026-12-17 | [Pure decision core vs. effectful shell](#pure-decision-core-vs-effectful-shell) | No |
| D4 | Defer choosing between IREE and ExecuTorch until a triggering model's upstream export availability and a `mavor-bench` spike settle which one wins _(designer decision; owner may overturn)_. | 2026-12-17 | [Explicit unfreeze triggers](#explicit-unfreeze-triggers) | No |
