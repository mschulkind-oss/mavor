---
title: "Active-application output routing is an explicit opt-in layer over output.mode"
author: "Matthew Schulkind"
date: 2026-12-18
status: accepted
stage: BUILT
next: "Retained as the decision record; paste-based-output-dispatch.md and how-mavor-works.md carry current behavior"
tags: [design, output, sway, wayland, ipc, routing]
summary: "Settled design for opt-in, per-application output routing via direct Sway IPC ($SWAYSOCK) layered over the six shipped output.mode outcomes."
vantage:
  status-chip: true
---

# Active-application output routing is an explicit opt-in layer over `output.mode`

**Status:** 2026-12-18. Built and verified across `internal/config`, `internal/output`, `cmd/mavor`, and the headless Sway integration suite (`test/integration/routing_test.go`); retired from [`roadmap.md`](../roadmap.md).

> **In short.** Universal dual-buffer `Shift+Insert` stays the unconditional default for every window; per-application routing lands as an opt-in, ordered `[[output.rules]]` override table backed by direct Sway IPC (`$SWAYSOCK`), with zero built-in heuristics and zero IPC calls when unconfigured.

**Why it matters.** Universal dual-buffer paste handles most Wayland terminals and GUI apps without configuration, but a few targets still clash with a single global chord or delivery mode — a terminal where `Shift+Insert` was remapped, a GUI app that only accepts `Ctrl+V`, a legacy app that needs keystroke typing, or a modal editor where the user prefers manual paste (`copy-only`).

**The shape.** A pure rule matcher and Sway tree parser in [`internal/output/`](../../internal/output/) paired with a thin `WindowInspector` (`$SWAYSOCK` in v1) and a `RoutingDispatcher` wrapper that runs inside the daemon's serialized `Emit` loop.

**Cost.** Adds a `[[output.rules]]` array-of-tables to `[output]` and an in-process Sway IPC client when rules are configured; rejects automatic modal-editor title switching and Kitty remote-control sockets.

**Start at [Pure decision core and effectful shell](#pure-decision-core-and-effectful-shell)** — the architecture and ownership boundaries. Everything else falls out of it.

**Needs your ruling:** None (designer decisions recorded in [Decision Ledger](#decision-ledger); owner may overturn).

**Reads with:** [`active-application-output-routing-plan.md`](./active-application-output-routing-plan.md) (completed companion implementation plan, ready for build), [`output-modes.md`](./output-modes.md) (the six shipped `[output] mode` outcomes and principles), [`paste-based-output-dispatch.md`](../reference/paste-based-output-dispatch.md) (current dual-buffer paste and Timed Lease architecture), [`active-window-context-and-vocabulary-prompting.md`](./active-window-context-and-vocabulary-prompting.md) (separate design for Sway context extraction during recording), [`how-mavor-works.md`](../reference/how-mavor-works.md) (daemon serialization and seams).

---

## Why universal paste is enough by default — and where it stops

Under [`output-modes.md`](./output-modes.md) and [`paste-based-output-dispatch.md`](../reference/paste-based-output-dispatch.md), `mavor` ships one unconditional default: `output.mode = "paste-leave-transcript"` with `paste_chord = "shift+insert"` writing both `CLIPBOARD` and `PRIMARY` under the Timed Lease supervisor (350 ms lease, 500 ms registration verification, no `--paste-once`). That covers both standard GUI windows (`CLIPBOARD`) and Kitty/terminals (`PRIMARY`) without inspecting the focused window.

Per-application routing is only needed when a specific target violates that default:

| Target case | Why the global default fails | What an explicit rule overrides |
| :--- | :--- | :--- |
| **Remapped terminal** (`foot`, `wezterm`, custom `kitty`) | User bound `Shift+Insert` elsewhere or disabled `PRIMARY` paste; wants `Ctrl+Shift+V`. | `paste_chord = "ctrl+shift+v"` |
| **Strict GUI / XWayland app** (`code`, `chromium`, Electron apps) | App ignores `Shift+Insert` and only binds `Ctrl+V`. | `paste_chord = "ctrl+v"` |
| **Paste-hostile target** (remote desktop, canvas input, custom widget) | App does not read Wayland selections on paste chords. | `mode = "type-only"` (or `type-leave-transcript`, optional `typing_delay_ms`) |
| **Modal editor session** (`nvim`, `vim`, `hx` inside a terminal) | User wants to verify Insert mode manually rather than auto-pasting into Normal mode. | `mode = "copy-only"` (manual paste) |

**Why automatic modal-editor typing fallback is rejected.** Modern terminal emulators wrap pasted text in **Bracketed Paste Mode** (`\e[200~` … `\e[201~`), which Neovim, Vim, and Helix recognize safely without executing Normal-mode bindings. Switching a terminal to raw keystroke injection (`output.Native` / `zwp_virtual_keyboard_v1`) when a title contains `"vim"` or `"nvim"` is *more* destructive, not safer: raw characters in Normal mode execute editing commands (`d`, `x`, `:`, `q`), and substring title heuristics misfire on shells in `~/code/nvim` or browser tabs about Vim. Consistent with [`output-modes.md`](./output-modes.md#principles) (P3: no silent environment detection; P4: fail toward nothing, never toward the wrong text), `mavor` ships **no built-in heuristics** and **no automatic modal-editor switching**.

---

## Pure decision core and effectful shell

### Pure core (`internal/output`)

All window parsing, wildcard matching, and effective-config resolution are pure functions with no filesystem, socket, or subprocess I/O:

1. **`WindowInfo` (value type):** holds `AppID`, `Class`, `Title`, and `Compositor` (all plain strings).
2. **`FindFocusedWindow(treeJSON []byte) (WindowInfo, bool)`:** iterative depth-first traversal over a Sway `GET_TREE` JSON payload, walking both `nodes` and `floating_nodes` and returning the deepest node with `focused == true`. Extracts:
   - `AppID` from `app_id` (native Wayland clients; empty for XWayland),
   - `Class` from `window_properties.class` (XWayland clients; empty for native Wayland),
   - `Title` from `name`, falling back to `window_properties.title` when `name` is empty.
3. **`MatchGlob(pattern, value string) bool`:** case-insensitive wildcard matcher where `*` matches zero or more Unicode runes (including `/`, unlike `filepath.Match`, so window titles carrying file paths match predictably) and `?` matches any single rune. No regex syntax is accepted.
4. **`ResolveEffectiveOutput(base config.Output, rules []config.OutputRule, win WindowInfo) (EffectiveOutput, int)`:** evaluates `rules` in declared order (first match wins). A rule matches when every non-empty matcher field (`app_id`, `class`, `title`) matches the corresponding non-empty field on `win`. The matched rule's non-empty override fields (`mode`, `paste_chord`, `typing_delay_ms`) replace the corresponding fields on `base`; omitted fields inherit from `base`. Returns the resolved plan and the 0-based rule index (or `-1` when no rule matched).

### Effectful shell (`internal/output` and `cmd/mavor`)

```mermaid
sequenceDiagram
    participant D as "Daemon output goroutine (serialized)"
    participant R as "RoutingDispatcher"
    participant I as "SwayInspector ($SWAYSOCK)"
    participant P as "Selected Dispatcher (Paste / Native / Wayland / Clipboard)"

    D->>R: "Emit(ctx, text)"
    alt "CleanText(text) is empty"
        R-->>D: "return nil (no IPC)"
    else "rules configured"
        R->>I: "FocusedWindow(ctx, 50ms timeout)"
        alt "IPC succeeds"
            I-->>R: "WindowInfo"
            R->>R: "ResolveEffectiveOutput(base, rules, win)"
        else "IPC unavailable or fails"
            I-->>R: "error (log WARN)"
            R->>R: "Fallback to top-level [output]"
        end
        R->>P: "Emit(ctx, text)"
        P-->>D: "result"
    end
```

- **`WindowInspector` interface:** `FocusedWindow(ctx context.Context) (WindowInfo, error)`. Keeping inspection behind a one-method interface allows Hyprland (`$HYPRLAND_INSTANCE_SIGNATURE`) or other compositors to plug in later without touching rule evaluation or dispatch.
- **`SwayInspector` (v1):** dials `$SWAYSOCK` directly over a Unix domain socket using the i3/Sway binary IPC framing (`"i3-ipc"` 6-byte magic + 4-byte little-endian payload length `0` + 4-byte little-endian message type `4` `GET_TREE`), enforces `DefaultInspectTimeout` (`50 ms`) via `ctx` and `SetDeadline`, caps the reply at `4 MiB` so a corrupt socket cannot exhaust daemon memory, and passes the JSON bytes to `FindFocusedWindow`. It never forks `swaymsg`.
- **`RoutingDispatcher`:** implements `output.Dispatcher` and `Close() error`. Built in [`cmd/mavor/main.go`](../../cmd/mavor/main.go) **only when `len(cfg.Output.Rules) > 0`**; when no rules are configured, the daemon constructs the exact single dispatcher it builds today with zero routing overhead.
- **Pre-constructed concrete dispatchers:** at daemon startup, `RoutingDispatcher` validates and initializes the needed concrete dispatchers (`Paste`, `Native`/`Wayland`, `Clipboard`) up front so missing tools or Wayland keyboard-protocol failures surface at startup rather than mid-dictation. When multiple rules use paste modes with different chords, `Paste` instances share the same Timed Lease semantics (350 ms lease, 500 ms registration bound, 50 ms restore settle) and differ only in `Chord` and mode flags.

### Ownership and one-writer rules

- **Single output caller:** the daemon's serialized output goroutine ([`internal/daemon/dispatch.go`](../../internal/daemon/dispatch.go)) remains the sole caller of `Dispatcher.Emit`. Window inspection runs **synchronously inside `Emit`** immediately before dispatch — never at record-start — so the routed strategy always matches the window that actually receives the keystrokes or paste chord, even if focus moved during recording or stacked dictations.
- **Single lifecycle owner:** `RoutingDispatcher` owns `Close()` for every underlying concrete dispatcher it constructs (including any `output.Native` Wayland connection).
- **Single selection writer per emission:** because `Emit` runs sequentially in spoken order and each concrete dispatcher settles its own selections before returning ([`output-modes.md`](./output-modes.md#settlement-and-stacked-dictations)), routing introduces no concurrent selection writers.

---

## Configuration schema and validation

Per-application overrides live in an ordered TOML array of tables, `[[output.rules]]`, under `[output]` in `config.toml`. An ordered array is used rather than a key-value map because TOML tables are unordered, whereas overlapping rules (for example, `app_id = "kitty"` + `title = "*nvim*"` above a general `app_id = "kitty"` rule) require deterministic first-match-wins evaluation.

```toml
[output]
mode = "paste-leave-transcript"
paste_chord = "shift+insert"

# Optional ordered per-application overrides (first match wins).
# Omit entirely for zero compositor IPC overhead.
[[output.rules]]
app_id = "kitty"
title = "*nvim*"
mode = "copy-only"

[[output.rules]]
app_id = "kitty"
paste_chord = "ctrl+shift+v"

[[output.rules]]
app_id = "code*"
paste_chord = "ctrl+v"

[[output.rules]]
class = "Slack"
paste_chord = "ctrl+v"
```

### Field specification and validation

| Field | Type | Default | Validation |
| :--- | :--- | :--- | :--- |
| `app_id` | `string` | `""` (don't match) | Case-insensitive wildcard glob (`*`, `?`). |
| `class` | `string` | `""` (don't match) | Case-insensitive wildcard glob against XWayland `window_properties.class`. |
| `title` | `string` | `""` (don't match) | Case-insensitive wildcard glob against window `name` / `window_properties.title`. |
| `mode` | `string` | inherit `[output].mode` | Must be one of the six `config.OutputModes` values if non-empty. |
| `paste_chord` | `string` | inherit `[output].paste_chord` | Must parse via `output.ChordToWtypeArgs`; rejected if the rule's effective mode is not paste-delivered. |
| `typing_delay_ms` | `*int` | inherit `[output].typing_delay_ms` | Must be `>= 1` if set (matching `wtype`'s integer millisecond floor); rejected if the rule's effective mode is not typing-delivered. |

Additional validation rules enforced at `config.Load` / `ValidateMode` (daemon startup and `mavor doctor`):

- **At least one matcher required:** a rule with `app_id`, `class`, and `title` all empty is rejected with an error naming the rule index.
- **At least one override required:** a rule with `mode`, `paste_chord`, and `typing_delay_ms` all unset is rejected with an error naming the rule index.
- **`clipboard_backend = "x11"` invariant:** per [`internal/config/config.go`](../../internal/config/config.go#L231-L235), `x11` is valid only with `copy-only`. Any rule whose effective mode is not `copy-only` when `clipboard_backend = "x11"` is rejected.
- **Existing configs:** configs without `[[output.rules]]` continue to load and behave identically with zero behavior change. Legacy deleted keys (`driver`, `clipboard`, `restore_selection`) remain unknown and are not revived.

---

## Failure modes, degenerate inputs, and forbidden behavior

| Condition | Behavior | Observable evidence |
| :--- | :--- | :--- |
| `[[output.rules]]` is empty (default) | No `RoutingDispatcher`, no `$SWAYSOCK` dial. | Identical startup and dispatch logs to today. |
| Empty or whitespace-only transcript | Short-circuits before IPC inspection. | No IPC call, no dispatch. |
| `$SWAYSOCK` unset when rules are configured | Daemon still starts; `Emit` dispatches using top-level `[output]` settings. | `WARN` log on dispatch (`output: active-window lookup unavailable; using default`); `mavor doctor` reports warning. |
| Sway IPC dial error, timeout (`> 50 ms`), oversized reply (`> 4 MiB`), or invalid JSON | `Emit` dispatches using top-level `[output]` settings rather than dropping the transcript. | `WARN` log with `err` and `inspect_ms`. |
| Sway tree has no `focused == true` node (e.g. empty workspace, lockscreen) | Treated as no match; dispatches using top-level `[output]` settings. | `DEBUG` log (`output: no active-window rule matched; using default`). |
| Rule matches focused window | Dispatches using merged `EffectiveOutput`. | `INFO` log `output: routed by active window` with `rule_index`, `app_id`, `class`, `mode`, `paste_chord`, `inspect_ms` (window title omitted at `INFO`, logged only at `DEBUG`). |
| Invalid rule schema (bad mode/chord, empty matcher/override, `x11` conflict) | Hard error at startup and in `mavor doctor`. | Actionable error naming rule index and offending key. |

**Forbidden behavior:**

- **Never shell out to `swaymsg`.** Dial `$SWAYSOCK` directly so routing has no subprocess overhead and no `PATH` dependency.
- **Never query compositor IPC when `[[output.rules]]` is empty.** Unconfigured users pay zero latency and zero error surface.
- **Never synthesize `Escape`/`i` or silently switch terminals to raw typing.** Mode changes are strictly user-declared.
- **Never bypass `output.mode` via Kitty remote-control sockets (`kitty @ send-text`).** That requires Kitty-specific `allow_remote_control` configuration and breaks the selection-lifecycle contract of `output.mode`.

---

## Alternatives considered

| Alternative | Verdict |
| :--- | :--- |
| Built-in default routing matrix (`kitty` → `Ctrl+Shift+V`, `chromium` → `Ctrl+V`, `nvim` title → `output.Native`) | **Rejected.** Violates [`output-modes.md`](./output-modes.md#principles) P3 (no hidden environment detection), duplicates what universal dual-buffer `Shift+Insert` already solves, and makes modal-editor Normal mode *less* safe by sending raw keystrokes instead of bracketed paste. |
| TOML map `[output.app_rules]` keyed by app name (`"kitty" = { ... }`) | **Rejected.** TOML maps are unordered, so combining general (`kitty`) and specific (`kitty` + `title = "*nvim*"`) rules has no deterministic precedence. Ordered `[[output.rules]]` gives explicit first-match-wins semantics. |
| Shelling out to `swaymsg -t get_tree` | **Rejected.** Adds fork/exec overhead and a `PATH` dependency when Sway's binary Unix-socket protocol is 14 bytes of framing plus `encoding/json`. |
| Querying active window at record-start instead of dispatch-time | **Rejected.** Focus can move between pressing the hotkey and finishing transcription (or during stacked dictations); routing must match the window receiving the emission, not the window where recording began. |
| Shipping Hyprland IPC alongside Sway in v1 | **Deferred.** Sway is `mavor`'s tier-1 compositor with a headless integration suite (`just test-int`); the `WindowInspector` interface keeps Hyprland (`$HYPRLAND_INSTANCE_SIGNATURE`) as a clean follow-up adapter. |

---

## Non-goals

- **No vocabulary biasing or project/git context extraction:** that belongs to [`active-window-context-and-vocabulary-prompting.md`](./active-window-context-and-vocabulary-prompting.md) (which samples at record-start, not dispatch-time).
- **No per-application clipboard restoration receipts:** consumption-safe restoration stays in [`paste-restoration-safety.md`](./paste-restoration-safety.md).
- **No GNOME or macOS window inspection:** GNOME has no unprivileged active-window IPC without a Shell extension; GNOME remains on explicit `copy-only` manual paste.
- **No Kitty socket transport (`kitty @ send-text`).**

---

## What done looks like

1. **Pure unit coverage:** tests for `FindFocusedWindow` (Wayland `app_id`, XWayland `window_properties.class`, floating containers, nested trees, unfocused tree, malformed JSON), `MatchGlob` (case-insensitivity, `*` across `/`, `?`, empty values), `ResolveEffectiveOutput` (first-match-wins, partial inheritance, empty rules), and `config` validation (all invalid rule shapes and `x11` conflict).
2. **Inspector protocol coverage:** unit tests for `SwayInspector` against an in-process fake Unix socket speaking i3/Sway binary framing (happy path, 50 ms timeout, >4 MiB cap, truncated header, unset `$SWAYSOCK`).
3. **Headless Sway integration proof (`just test-int`):** a real Sway test focusing two distinct windows under `[[output.rules]]` verifies each window receives its routed dispatch strategy and an unmatched window falls back to top-level `[output]`.
4. **Operator diagnostics:** `mavor doctor` validates configured `[[output.rules]]`, probes `$SWAYSOCK` when rules are present (reporting the focused window's `app_id`/`class` and matched rule index), and stays quiet about routing when no rules are configured.

---

## Decision Ledger

| ID | Ruling / Decision | Date | Settled in | Built |
| :--- | :--- | :--- | :--- | :--- |
| OQ-ROUT1 | Reject built-in modal-editor title heuristics and built-in routing presets; provide explicit opt-in `[[output.rules]]` with case-insensitive wildcard `app_id`, `class`, and `title` matchers _(designer decision; owner may overturn)_. | 2026-12-17 | [Why universal paste is enough by default](#why-universal-paste-is-enough-by-default--and-where-it-stops) | Yes |
| OQ-ROUT2 | Implement Sway IPC (`$SWAYSOCK`) directly in v1 behind a `WindowInspector` interface; defer Hyprland (`$HYPRLAND_INSTANCE_SIGNATURE`) to a follow-up adapter _(designer decision; owner may overturn)_. | 2026-12-17 | [Pure decision core and effectful shell](#pure-decision-core-and-effectful-shell) | Yes |
| D1 | Use ordered TOML `[[output.rules]]` (first match wins) layering over the six shipped `[output] mode` outcomes, with zero IPC calls when empty _(designer decision; owner may overturn)_. | 2026-12-17 | [Configuration schema and validation](#configuration-schema-and-validation) | Yes |
| D2 | Inspect the focused window synchronously inside serialized `Emit` (50 ms timeout, 4 MiB cap), degrading to top-level `[output]` with a `WARN` log on IPC failure _(designer decision; owner may overturn)_. | 2026-12-17 | [Failure modes, degenerate inputs, and forbidden behavior](#failure-modes-degenerate-inputs-and-forbidden-behavior) | Yes |
| D3 | Dial `$SWAYSOCK` directly via i3/Sway binary IPC framing instead of spawning `swaymsg`; omit Kitty remote-control socket transport _(designer decision; owner may overturn)_. | 2026-12-17 | [Pure decision core and effectful shell](#pure-decision-core-and-effectful-shell) | Yes |
