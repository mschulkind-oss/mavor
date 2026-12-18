---
status: current
verified: 2026-10-15
verified_commit: 441a839
covers:
  - internal/output/
  - cmd/mavor/doctor.go
tags: [output, wayland, paste, clipboard, primary-selection, doctor]
---

# Paste-based output dispatch and Wayland selection architecture

**Status:** CURRENT as of 2026-10-15, verified against `441a839` plus the
changes in this landing commit (the registration handshake,
`SelectionRegistrationTimeout` in `internal/output/paste.go`).

`mavor` delivers completed transcriptions into the focused window either by
synthesizing keystroke sequences or by injecting a paste chord backed by Wayland
selection buffers. Paste dispatch is the default delivery because synthetic
keystroke injection incurs heavy terminal redraw latencies on long utterances
($1,000+$ characters).

What happens to the transcript, and to what was on the selections before it,
is one choice — `[output] mode`, decided in
[`output-modes.md`](../design/output-modes.md):

| Mode | Delivery | Selections afterward |
| :--- | :--- | :--- |
| `paste-leave-transcript` *(default)* | Paste chord | Transcript remains on CLIPBOARD |
| `paste-restore-previous` | Paste chord | Previous selections restored |
| `paste-clear` | Paste chord | Both selections cleared |
| `type-only` | Keystrokes | Untouched |
| `type-leave-transcript` | Keystrokes | Transcript remains on CLIPBOARD |
| `copy-only` | None — manual paste | Transcript remains on CLIPBOARD |

| Component | Lives in | Key symbols |
| :--- | :--- | :--- |
| Output dispatch interface & typing driver | `internal/output` | `Dispatcher`, `Wayland` |
| Paste driver & Timed Lease supervisor | `internal/output` | `Paste`, `NewPaste`, `ChordToWtypeArgs` |
| Output configuration schema | `internal/config` | `OutputConfig`, `Default()` |
| Environment & doctor diagnostics | `cmd/mavor` | `checkOutput`, `checkKittyShiftInsert`, `checkPasteOnce` |

**Reads with:** [`how-mavor-works.md`](how-mavor-works.md) (internal daemon architecture),
[`../research/wayland-dictation-stack.md`](../research/wayland-dictation-stack.md) (Wayland input protocols).

---

## Principles & Invariants

**P1. Terminal bracketed paste eliminates per-keystroke rendering stalls.**
Sending thousands of sequential `wl_keyboard.key` press-and-release events into an
interactive terminal line editor (such as Antigravity running in Kitty) forces the
line editor to re-evaluate syntax highlighting, cursor wrapping, and prompt
layouts on every keystroke. Throttled by the GPU compositor render cadence (60–120 Hz),
a 1,000-character utterance incurs 10–16 seconds of visual delay. Emitting text via
a paste chord causes the terminal emulator to encapsulate the text in **Bracketed
Paste Mode** (`\e[200~` ... `\e[201~`) and write it as a single chunk to the PTY,
triggering exactly one redraw in $<15\text{ ms}$.

**P2. The Timed Lease supervisor eliminates clipboard-manager race conditions.**
Because Wayland selection transfers are demand-driven and asynchronous, both external clipboard managers (e.g. `cliphist`) and the target window may read selections concurrently. Using `--paste-once` caused single-read race conditions where clipboard managers consumed the selection and terminated the process before the target window could read it. Instead, the Timed Lease supervisor holds persistent foreground selection holders for a deterministic lease window (default 350ms) without `--paste-once`, serving unlimited reads across both buffers, before terminating both child processes and restoring pre-existing user selections.

**P3. User selections are restored after the lease, which bounds a reader but is
not a receipt.** Pre-existing user selections in `CLIPBOARD` and `PRIMARY` are
captured before paste dispatch and written back once the lease window expires and
the holders are reaped. The lease is a **time** bound, not evidence that the paste
was consumed. Wayland selection transfer is demand-driven and asynchronous, so a
reader scheduled later than the lease reads whatever owns the selection by then —
the restored previous content. Measured on a real headless Sway: a reader at
$+50\text{ ms}$ receives the transcript; the same read at $+300\text{ ms}$ past a
$200\text{ ms}$ lease returns the previous `CLIPBOARD` and `PRIMARY`. Making
restoration consumption-safe is an open question — see
[`../design/paste-restoration-safety.md`](../design/paste-restoration-safety.md).

**P4. The chord is only injected once a reader would actually receive the
transcript.** The holders are separate processes; wl-copy has to be exec'd, link,
connect and call `set_selection` before it owns anything, and that latency is not
a property of this program. `Emit` reads both selections back and waits (bounded
by `SelectionRegistrationTimeout`) rather than sleeping for a guessed interval,
because injecting the chord first hands the reader whoever owned the selection a
moment earlier. A registration that never completes is reported and the chord is
still injected: a slow holder must not cost the user the paste.

---

## How It Works

### The Output Drivers

`internal/output` provides paste, typing, and clipboard implementations of `Dispatcher`:

1. **`output.Paste` (Default):** Writes transcript data to Wayland selection
   buffers, synthesizes a paste chord (default `Shift+Insert`), and manages
   selection lifecycle.
2. **`output.Wayland` (the type modes):** Translates characters directly into
   virtual keycodes via `zwp_virtual_keyboard_v1` using `wtype` (or native typing).
3. **`output.Clipboard` (`copy-only`):** Copies CLIPBOARD only, for
   manual paste. No chord, PRIMARY writes, selection reads, or restoration.
   Default `clipboard_backend = "wayland"` uses backgrounding `wl-copy`, bounded
   to three seconds for launch;
   successfully forked ownership survives that deadline. It does not use the
   paste driver's 350 ms ownership window or `--paste-once`. Paste-only knobs
   are ignored.

```mermaid
sequenceDiagram
    participant M as mavor daemon (output.Paste)
    participant C as Sway Compositor
    participant S as Selection Holders (CLIPBOARD / PRIMARY)
    participant W as Target Focused Window

    M->>M: Capture existing CLIPBOARD & PRIMARY (wl-paste)
    M->>S: Spawn wl-copy --foreground (dual buffers)
    M->>S: Read both selections back until they serve the transcript
    M->>C: Synthesize paste chord (Shift+Insert via wtype)
    C->>W: Forward keydown/keyup events
    W->>S: Read selection data via pipe (demand-driven)
    M->>M: Await lease duration (350ms)
    M->>S: Terminate selection holders (SIGKILL)
    M->>M: Restore previous CLIPBOARD & PRIMARY (wl-copy)
```

### Universal Paste Architecture: Dual-Buffer Copy + `Shift+Insert`

Wayland compositors implement two separate selection buffers:
- **`CLIPBOARD`:** Populated by explicit user copy actions (`Ctrl+C`, `wl-copy`).
- **`PRIMARY`:** Populated by cursor text selection (`wl-copy --primary`).

In standard GUI applications (browsers, editors), `Shift+Insert` pastes from
`CLIPBOARD`. In Kitty terminal, `Shift+Insert` defaults to `paste_from_selection`,
which reads `PRIMARY`.

To achieve zero-configuration universal pasting across both GUI and terminal
windows, `output.Paste` writes the transcript to **both** buffers concurrently
under the Timed Lease supervisor. Kitty reads `PRIMARY` and succeeds; GUI
applications read `CLIPBOARD` and succeed.

### The Supervisor Lease Loop

`output.Paste.Emit` coordinates emission:

1. In `paste-restore-previous`, reads current `CLIPBOARD` and `PRIMARY` contents
   using `wl-paste`.
2. Starts two child processes with `--foreground`: one for `CLIPBOARD`
   and one for `PRIMARY` (without `--paste-once` to allow multiple concurrent readers).
3. Waits until a reader asking for either selection would receive the transcript
   (bounded by `SelectionRegistrationTimeout`, default 500 ms), then synthesizes
   the configured `paste_chord` via `wtype`. The wait is a read-back of both
   selections, not a sleep; see [P4](#principles--invariants).
4. Awaits the lease window (`LeaseDuration`, default 350ms):
   - Clipboard managers and target applications can read either buffer as needed.
   - If context is cancelled, terminates immediately.
5. Kills and reaps both selection holder processes.
6. In `paste-restore-previous`, settles for `RestoreDelay` (50ms) and restores
   original contents to both buffers.

### Bounded restoration and failure reporting

After reaping the known foreground holders, each selection write gets its own
three-second startup deadline, independent of dispatch cancellation and of the
other selection's elapsed time. Cleanup attempts both selections even when the
first fails; the two launch budgets total six seconds, plus the configured
settle delay. This is not a hard wall-clock bound on scheduling or holder reaping.
Successful background ownership survives launch-context cancellation, as in the
copy-only driver. Nonempty restored text and persisted
final text explicitly declare `text/plain;charset=utf-8`, avoiding MIME type
inference (guessing the data format). Prior text bytes are not normalized.

A successful zero-byte snapshot clears that selection. An unreadable snapshot
instead skips restoration and logs the selection and snapshot error: it must not
clear a selection whose prior contents are unknown. Cleanup launch errors are
logged with the selection and elapsed time and joined into the returned dispatch
error, preserving cancellation or any earlier failure. There is no retry loop.
Before any cleanup write, the driver checks whether each selection still
serves the transcript. One that no longer does has been taken over by a
newer external copy, and its pending write — restore, or the
leave-transcript copy — is canceled and logged: the user's newest act wins.
The check runs before the holders are killed (afterward a read fails for
lack of an owner) and narrows the window rather than eliminating it; a copy
landing between the check and the write can still be overwritten.

### Registration is verified, not slept through

After both holders start, `Emit` polls `wl-paste -n` and `wl-paste -p -n` until
each selection actually serves the transcript, up to `SelectionRegistrationTimeout`.
Reading a selection does not take it from its holder, so the read-back observes
what a paste would receive without consuming it, and a selection that serves the
same bytes because some unrelated owner still holds them is equally fine — a
reader would get the transcript either way. A selection that never gets there
logs `output: selection holders did not serve the transcript before the chord`
with which selection lagged and how long the wait was, and the chord is injected
anyway. That warning is the diagnostic: the pre-fix driver could not tell a slow
holder apart from a reader that read late, because both produce the same visible
result.

### The lease bounds the reader; it does not observe it

The fixed lease is why the driver cannot tell whether a paste was consumed before
the restore. `--paste-once` would give that receipt, since a holder exits after
its first read, and it is safe on `PRIMARY` (no clipboard manager watches it). It
is not safe on `CLIPBOARD`, where a manager such as cliphist reads every new
ownership immediately and would consume the single read before the target paste.
Re-arming the holder does not compose with a watch-based manager either: each
re-arm is a new ownership event, which triggers another manager read. Options for
a consumption-safe restore are recorded in
[`../design/paste-restoration-safety.md`](../design/paste-restoration-safety.md).

#### Focused restoration repair evidence

On 2026-10-02, the permanent deadline regression failed against `d760273`:
CLIPBOARD consumed all but 150 ms of the actual shared 500 ms deadline;
PRIMARY's 250 ms transfer then failed. Both fit independent budgets. A real
headless Sway diagnostic run using the pinned GNOME test environment reproduced
valid snapshots followed by a CLIPBOARD launch killed at its deadline and a
PRIMARY launch rejected immediately with the same expired deadline. This proves
budget exhaustion in that run; it does not reconstruct every earlier intermittent
failure from timing alone.

With independent budgets, explicit text format, and reported errors, 15 repeated
real Sway paste tests passed with unchanged selection-content assertions and
unchanged waits. Permanent tests also cover slow and failed restoration,
restoring the remaining selection, intentional empties, failed snapshots, exact
prior whitespace, cancellation cleanup, and retaining cancellation alongside a
cleanup error. No preview or model behavior changes are part of this repair.

### Diagnostic Verification in `mavor doctor`

`mavor doctor` verifies the output dispatch environment:

For Wayland clipboard mode, doctor checks only `wl-copy` for output and explains
manual paste and the missing GNOME HUD. Explicit X11 clipboard mode checks xclip,
DISPLAY and an authorization file; no injected keys or wl-copy are required. It performs no clipboard write and cannot
verify clipboard readiness. Paste-specific checks below are skipped.

1. **Mode Reporting:** Reports the active output mode and
   configured paste chord.
2. **Utility Availability:** Verifies `wl-copy` and `wl-paste` exist on `PATH`.
3. **`--paste-once` Support:** Probes `wl-copy` to verify `--paste-once` is supported
   and does not block.
4. **Kitty Configuration Check:** Inspects `~/.config/kitty/kitty.conf`. If Kitty is
   present, verifies whether `shift+insert` is mapped to `paste_from_selection` or
   `paste_from_clipboard`, explaining how dual-buffer copy maintains compatibility.
5. **Conditional Active-Window Routing Check:** Stays silent when
   `[[output.rules]]` is empty. When rules are configured, `mavor doctor`
   validates every rule, expands required tool checks (`wtype`, `wl-copy`,
   `wl-paste`, or `xclip`) across top-level `[output]` and all rules, and
   probes `$SWAYSOCK` to report the focused window's `app_id`/`class` and
   matched rule index (or a passing warning if `$SWAYSOCK` is unset or
   unreachable).

---

## Where the Code Lives

| Subsystem | Package / File | Key Types and Entry Points |
| :--- | :--- | :--- |
| Paste Dispatcher | `internal/output/paste.go` | `Paste`, `NewPaste`, `ChordToWtypeArgs` |
| Timed Lease Supervisor | `internal/output/paste.go` | `Paste.Emit` |
| Selection Capture & Restore | `internal/output/paste.go` | `Paste.Emit` |
| Native Keystroke Typing | `internal/output/native.go` | `Wayland`, `Wayland.Emit` |
| Active-Window Routing Core | `internal/output/routing_core.go` | `WindowInfo`, `EffectiveOutput`, `FindFocusedWindow`, `MatchGlob`, `ResolveEffectiveOutput` |
| Sway Window Inspector | `internal/output/inspector_sway.go` | `WindowInspector`, `SwayInspector`, `NewSwayInspector` |
| Routing Dispatcher | `internal/output/routing.go` | `RoutingDispatcher`, `NewRoutingDispatcher`, `RoutingDispatcher.Emit`, `RoutingDispatcher.Close` |
| Configuration Schema | `internal/config/config.go`, `internal/config/chord.go` | `Output`, `OutputRule`, `DefaultPasteChord`, `ParsePasteChord` |
| Diagnostics & Verification | `cmd/mavor/doctor.go` | `checkOutput`, `checkOutputRouting`, `routingVerdict`, `checkKittyShiftInsert`, `checkPasteOnce` |

---

## What Is Not Here

The boundary of this subsystem:

- **Opt-in active-window routing (`[[output.rules]]`), no built-in heuristics:**
  Universal dual-buffer `Shift+Insert` remains the unconditional default when
  `[[output.rules]]` is empty, with zero compositor IPC. When `[[output.rules]]`
  is configured, `RoutingDispatcher` queries `$SWAYSOCK` synchronously inside
  `Emit` via `SwayInspector` and evaluates ordered rules (first match wins)
  using case-insensitive wildcard globs (`*`, `?`) on `app_id`, `class`, and
  `title` to override `mode`, `paste_chord`, or `typing_delay_ms`. There are no
  built-in application presets or automatic modal-editor title heuristics; see
  [`../design/active-application-output-routing.md`](../design/active-application-output-routing.md).
- **No rich-text clipboard formats:** Selection data is strictly plain text
  (`text/plain;charset=utf-8`). HTML or formatting payloads are not handled.
- **Paste/typing remain Wayland-only:** Explicit X11 clipboard output uses
  XWayland selection bridging, not X11 injection or paste-chord dispatch.

---

## Why It's This Way

Rulings preserved from design deliberation:

- **OQ-PST1: paste dispatch is the default delivery.** Synthetic keystroke injection causes
  unacceptable 10–16 second redraw inching in terminal TUIs. Paste dispatch is the
  out-of-the-box default; the type modes remain available for environments
  where pasting is undesirable.
- **OQ-PST2: restoring the previous selections is the default. SUPERSEDED**
  by [`output-modes.md`](../design/output-modes.md) (D1–D2, 2026-10-16): the
  default is now `paste-leave-transcript`, restore is the explicit
  `paste-restore-previous` mode, and the claim that timed restoration
  preserves user context "without race conditions" is withdrawn — see
  [`paste-restoration-safety.md`](../design/paste-restoration-safety.md).
- **OQ-PST3: Dual-buffer population is unconditional for paste dispatch.** Emitting to
  both `CLIPBOARD` and `PRIMARY` simultaneously avoids requiring users to manually
  edit `kitty.conf` to remap `Shift+Insert`.

---

## Current Values

Verified at `8b6b929`. Prose above explains what each value is for; this table is
the single place where numbers and defaults are recorded.

| Value | Setting | Defined in |
| :--- | :--- | :--- |
| Default output mode | `"paste-leave-transcript"` | `internal/config/config.go` (`DefaultOutputMode`) |
| Default paste chord | `"shift+insert"` | `internal/config/config.go` (`DefaultPasteChord`) |
| Default lease duration | `350ms` | `internal/output/paste.go` (`LeaseDuration`) |
| Selection registration bound | `500ms` | `internal/output/paste.go` (`SelectionRegistrationTimeout`) |
| Restore settle delay | `50ms` | `internal/output/paste.go` (`RestoreDelay`) |


## Explicit X11 copy-only ownership

`[output] mode = "copy-only", clipboard_backend = "x11"` selects foreground
xclip with CLIPBOARD/UTF8_STRING and unlimited requests. The three-second launch
deadline does not expire successful ownership. Replacement/Close kill and wait
for tracked owners; connection loss and Linux parent-death signaling also end
ownership. Startup acknowledgment is not successful native transfer. Neither
PRIMARY nor any keys are touched. Paste/typing retain their previous behavior;
X11 with any delivery mode is a validation error.

XWayland is the X server inside a Wayland compositor; its selection bridge
supplies native Wayland offers. This explicit backend passed isolated GNOME
50.4 focus and editable-Paste acceptance; wl-copy fallback still fails continuous
focus diagnostics. Shutdown persistence depends on the clipboard manager.
See [ownership design](../design/gnome-clipboard-design-plan.md#x11-ownership-lifecycle)
and [QA](../qa/gnome-clipboard-qa.md#production-x11-verification).
