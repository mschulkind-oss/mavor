---
title: "GNOME presentation is solved; synthetic injection and push-to-talk are the real port"
author: "Matthew Schulkind"
date: 2026-12-17
status: in-review
stage: DESIGN
next: "Rule OQ-GN1 (and OQ-GN3, OQ-GN5, OQ-GN6 if injection is approved); run the 1-day RemoteDesktop persist_mode=2 spike (OQ-GN2) first if OQ-GN1 is B"
tags: [gnome, mutter, portability, wayland, virtual-keyboard, portals, libei, input, hotkeys]
summary: "With the passive XWayland HUD and explicit X11 manual-paste output already shipped, this design evaluates what it would take to add synthetic text injection and push-to-talk hotkeys on GNOME (and KDE)."
vantage:
  status-chip: true
---

# GNOME presentation is solved; synthetic injection and push-to-talk are the real port

**Status:** 2026-12-17. Audited against `0667f27`. Passive XWayland HUD presentation and explicit X11 copy-only output are built; synthetic text injection and push-to-talk hotkeys remain unbuilt proposals. External GNOME/KDE claims retain their 2026-09-06 check dates.

> **In short.** GNOME already has mavor's live HUD and focus-safe manual paste; the remaining port is **synthetic text injection** (which KDE also needs) and **push-to-talk key release**, and every prompt-free injection path on GNOME carries a structural cost.

**Why it matters.** Today a GNOME user must opt into `[output] mode = "copy-only"` with `clipboard_backend = "x11"` and paste manually, and GNOME custom shortcuts fire on press only so hold-to-talk does not exist there.

**The shape.** A pure capability-to-driver selector backed by a startup Wayland registry probe, one non-wlroots injection dispatcher (`RemoteDesktop` portal or opt-in `uinput`), and an optional `GlobalShortcuts` D-Bus client — keeping HUD presentation and output dispatch completely independent.

**Cost.** Adding injection means either tolerating portal consent prompts after screen lock, asking users to grant unscoped `uinput` access, or maintaining a JavaScript GNOME Shell extension on GNOME's six-month release train.

**Start at [§3.1](#31-injection--the-port-that-actually-matters)** — everything else follows from whether text can be injected without a recurring prompt.

**Needs your ruling:** [OQ-GN1](#OQ-GN1), [OQ-GN3](#OQ-GN3), [OQ-GN5](#OQ-GN5), [OQ-GN6](#OQ-GN6).

**Reads with:** [`gnome-hud.md`](gnome-hud.md) (the shipped passive XWayland HUD), [`gnome-clipboard-design-plan.md`](gnome-clipboard-design-plan.md) (the shipped explicit X11 copy-only workflow), [`output-modes.md`](output-modes.md) (the six shipped output modes), [`wayland-dictation-stack.md`](../research/wayland-dictation-stack.md) (standing research on injection and hotkeys — this doc corrects one of its claims), [`how-mavor-works.md`](../reference/how-mavor-works.md) (the seams as built).

---

## 1. The verdict

**Presentation and manual paste on GNOME are already solved. Synthetic injection and push-to-talk are separate, unbuilt ports — and neither is free.**

On measured GNOME Shell/Mutter 50.4, mavor already displays the live HUD automatically through a passive XWayland window sharing the Go painter ([`gnome-hud.md`](gnome-hud.md), [`gnome-hud-qa.md`](../qa/gnome-hud-qa.md)) and supports focus-safe manual paste when the user explicitly sets `[output] mode = "copy-only"` and `clipboard_backend = "x11"` ([`gnome-clipboard-design-plan.md`](gnome-clipboard-design-plan.md), [`docs/user-guide.md`](../user-guide.md#gnome-wayland-manual-paste)). Default output remains `paste-leave-transcript`; no desktop auto-selection enables copy-only or injection.

Three facts shape what remains:

1. **The injection problem is not a GNOME-only problem.** KWin implements `wlr-layer-shell`, so the HUD already works on KDE Plasma, but KWin does **not** implement `virtual-keyboard-unstable-v1` — KDE bug [497774](https://bugs.kde.org/show_bug.cgi?id=497774) is the open tracker (with 502882 closed as a duplicate), and the symptom is `wtype` printing *"compositor does not support the virtual keyboard protocol"* (checked 2026-09-06). Synthetic typing is broken on *everything that is not wlroots*, so one non-wlroots injection dispatcher buys KDE and GNOME together.
2. **Both shipped GNOME dictation extensions declined to inject.** Blurt ([extensions.gnome.org #6742](https://extensions.gnome.org/extension/6742/blurt/), whisper.cpp-based, GNOME Shell ≤49) copies to clipboard and PRIMARY and tells the user to paste; its author states he wanted to avoid simulating input events. Speech2Text ([#8238](https://extensions.gnome.org/extension/8238/gnome-speech2text/), GNOME Shell 46–50) also only copies to the clipboard. Two of two extensions living *inside the Shell process* declined to inject.
3. **Every prompt-free injection route on GNOME has a structural cost.** The `RemoteDesktop` portal prompts (and invalidates restore tokens on lock). `ydotool`/`uinput` requires a root-equivalent, unscoped, unrevocable systemwide input grant. A GNOME Shell extension adds a JavaScript component against an API GNOME has never promised to keep stable. IBus changes dictation into switching input methods.

> [!IMPORTANT]
> Read the extensions' choice as a signal about *willingness*, not impossibility. `ClutterVirtualInputDevice` exposes [`notify_keyval(time_us, keyval, key_state)`](https://mutter.gnome.org/clutter/class.VirtualInputDevice.html), reached from an extension via [`Clutter.Seat.create_virtual_device`](https://mutter.gnome.org/clutter/method.Seat.create_virtual_device.html) with a keyboard device type (both verified 2026-09-06). An extension *can* inject real keystrokes without a per-session prompt. This also corrects [`wayland-dictation-stack.md`](../research/wayland-dictation-stack.md#18-what-the-field-actually-uses-in-2026), which lists Blurt as injecting via the Shell — it does not.

One capability genuinely **improves** on GNOME: **push-to-talk.** `org.freedesktop.portal.GlobalShortcuts` delivers real `Activated` (press) and `Deactivated` (release) signals, avoiding the `bindsym --release` race sway users have lived with since 2021 ([§3.2](#32-the-hotkey--where-gnome-is-better-than-sway)).

---

## 2. Testing the claim in `AGENTS.md`

[`AGENTS.md`](../../AGENTS.md) states that presentation and output remain decoupled: `audio.Recorder`, `speech.Transcriber`, `overlay.Overlay`, and `output.Dispatcher` are four independent interfaces, and only the last two are desktop-specific.

**Verdict: true for presentation and output; incomplete for hotkeys and capability diagnostics.**

### 2.1 Where the claim holds

| Interface | Declared at | Compositor protocol in signature? |
| :--- | :--- | :--- |
| `audio.Recorder` | [`internal/audio/audio.go#L26`](../../internal/audio/audio.go#L26) | No |
| `speech.Transcriber` | [`internal/speech/speech.go#L22`](../../internal/speech/speech.go#L22) | No |
| `overlay.Overlay` | [`internal/overlay/overlay.go#L49`](../../internal/overlay/overlay.go#L49) | No — `Show`/`SetLevel`/`SetText`/`Close` |
| `output.Dispatcher` | [`internal/output/output.go#L20`](../../internal/output/output.go#L20) | No — `Emit(ctx, text) error` |

The overlay seam proved itself: [`internal/overlay/paint.go`](../../internal/overlay/paint.go) renders a `Scene` to RGBA pixels with no compositor code, and [`internal/overlay/overlay_x11.go`](../../internal/overlay/overlay_x11.go) reuses it directly on GNOME XWayland alongside [`internal/overlay/overlay_wl.go`](../../internal/overlay/overlay_wl.go) for layer-shell. `internal/wayland` uses `unix.MemfdCreate` ([`internal/wayland/shm.go#L22`](../../internal/wayland/shm.go#L22)), which is Linux-only and irrelevant on GNOME.

### 2.2 Where the claim still has gaps

- **Gap 1 — Hotkeys are outside the program.** Push-to-talk is compositor config: `bindsym $mod+grave exec mavor start` and `bindsym --release $mod+grave exec mavor stop` ([`README.md#L223`](../../README.md#L223)). GNOME custom shortcuts have no release event, so hold-to-talk requires a new subsystem rather than a new implementation of an existing interface ([§3.2](#32-the-hotkey--where-gnome-is-better-than-sway)).
- **Gap 2 — `mavor doctor` checks `$PATH` for typing and Wayland clipboard, not compositor capability.** `checkHUD` ([`cmd/mavor/doctor.go#L1068`](../../cmd/mavor/doctor.go#L1068)) already probes XWayland HUD prerequisites on GNOME, and `selectOutput` ([`cmd/mavor/main.go#L404`](../../cmd/mavor/main.go#L404)) keeps explicit `copy-only` ahead of keyboard constructors. However, `checkWayland` ([`cmd/mavor/doctor.go#L511`](../../cmd/mavor/doctor.go#L511)), `checkWtype` ([`cmd/mavor/doctor.go#L539`](../../cmd/mavor/doctor.go#L539)), `checkClipboard` ([`cmd/mavor/doctor.go#L553`](../../cmd/mavor/doctor.go#L553)), and `checkOutput` ([`cmd/mavor/doctor.go#L581`](../../cmd/mavor/doctor.go#L581)) still check `$WAYLAND_DISPLAY` and `exec.LookPath` without asking the Wayland registry whether `zwp_virtual_keyboard_manager_v1` or `zwlr_data_control_manager_v1` is advertised. On GNOME or KDE with default `paste-leave-transcript` or `type-only`, `mavor doctor` reports typing and Wayland clipboard green even though injection (and unfocusable `wl-copy` on GNOME) will fail on every utterance.
- **Gap 3 — Several non-clipboard helper calls in `Emit` lack per-operation deadlines.** `Clipboard` ([`internal/output/clipboard.go#L12`](../../internal/output/clipboard.go#L12)) and `X11Clipboard` bound helper startup at 3 seconds, `Paste` bounds deferred cleanup at 3 seconds and holder registration at 500 ms, and `emitOutcome` ([`internal/daemon/daemon.go#L938-L948`](../../internal/daemon/daemon.go#L938-L948)) surfaces `Emit` errors on the HUD (`"Output failed — saved in mavor history"`). However, `Paste.Emit`'s pre-dispatch `wl-paste` snapshots ([`internal/output/paste.go#L265-L266`](../../internal/output/paste.go#L265-L266)) and chord call, `Native.Emit`'s trailing `wl-copy` ([`internal/output/native.go#L96`](../../internal/output/native.go#L96)), and `Wayland.Emit`'s `wtype`/`wl-copy` calls ([`internal/output/output.go#L97`](../../internal/output/output.go#L97)) still run on the daemon-lifetime context with no deadline.

### 2.3 Linux assumptions that do not break on GNOME

| Assumption | Where | On GNOME |
| :--- | :--- | :--- |
| Ducking via `pactl`/`wpctl` | [`internal/audio/ducking.go`](../../internal/audio/ducking.go) | Works — GNOME runs PipeWire with PulseAudio-compatible tooling |
| Capture via `parec` | [`internal/audio/audio.go#L57`](../../internal/audio/audio.go#L57) | Works — same reason |
| Systemd user unit | [`cmd/mavor/service_cmd.go#L17`](../../cmd/mavor/service_cmd.go#L17) | Works — `PartOf=graphical-session.target` matches GNOME sessions |
| `journalctl` for `mavor logs` | [`cmd/mavor/logs_cmd.go#L47`](../../cmd/mavor/logs_cmd.go#L47) | Works |
| `/sys/.../topology/core_id` | [`internal/config/config.go#L789`](../../internal/config/config.go#L789) | Works; already falls back to `runtime.NumCPU()` |

### 2.4 The compositor matrix

External protocol support checked 2026-09-06; mavor behavior verified at `0667f27`.

| Compositor | `wlr-layer-shell` | `virtual-keyboard-v1` | mavor today |
| :--- | :--- | :--- | :--- |
| sway, Hyprland, river, Wayfire, niri, labwc | Yes | Yes | Full HUD + paste/typing + push-to-talk |
| COSMIC | Yes | Yes | Should work; untested |
| **KDE Plasma (KWin)** | **Yes** ([KDE/layer-shell-qt](https://github.com/KDE/layer-shell-qt)) | **No** ([KDE bug 497774](https://bugs.kde.org/show_bug.cgi?id=497774)) | HUD works; paste/typing fails; explicit `copy-only` works |
| **GNOME (Mutter)** | **No** | **No** | Passive XWayland HUD + explicit `copy-only` (`clipboard_backend = "x11"`); no synthetic injection; toggle-only via custom shortcuts |

Mutter's layer-shell issues ([mutter#973](https://gitlab.gnome.org/GNOME/mutter/-/issues/973), [gnome-shell#1141](https://gitlab.gnome.org/GNOME/gnome-shell/-/issues/1141)) were closed without adoption, and `ext-layer-shell-v1` ([wayland-protocols MR !28](https://gitlab.freedesktop.org/wayland/wayland-protocols/-/merge_requests/28)) remained Draft. Because the passive XWayland HUD already ships in mavor, layer-shell absence no longer blocks GNOME presentation.

---

## 3. The two remaining GNOME-shaped problems

### 3.1 Injection — the port that actually matters

Five mechanisms exist. The decisive property is **whether the user sees a recurring permission dialog**: a dictation tool that requires a click before typing is a different product from hold-to-talk.

| Mechanism | Prompt | Privilege cost | Reaches arbitrary apps | Verdict |
| :--- | :--- | :--- | :--- | :--- |
| `RemoteDesktop` portal + `libei` | **Yes, at least once per session (fragile across lock)** | None | Yes | Standards path; gated on 1-day GNOME 50 spike ([OQ-GN2](#11-decision-ledger)) |
| `ydotool` / `uinput` | Never | Root-equivalent, systemwide, unrevocable | Yes | Opt-in escape hatch only; policy call in [OQ-GN3](#OQ-GN3) |
| GNOME Shell extension + `ClutterVirtualInputDevice` | Once, at install | Full Shell-process trust | Yes | Prompt-free, but adds a JS extension on GNOME's 6-month ABI; [OQ-GN5](#OQ-GN5) |
| AT-SPI2 `EditableText.InsertText` | Never | None | Only widgets implementing `EditableText` | Unproven coverage; cheap experiment, not a plan |
| IBus input-method engine | Never after setup | None | Only apps with active text-input | Changes the product (switching IMEs, conflicts with CJK IMEs); rejected |

- **The `RemoteDesktop` portal route.** `org.freedesktop.portal.RemoteDesktop` v2 offers `NotifyKeyboardKeysym` (D-Bus) and `ConnectToEIS` (hands back a [libei](https://gitlab.freedesktop.org/libinput/libei) file descriptor; [portal docs](https://flatpak.github.io/xdg-desktop-portal/docs/doc-org.freedesktop.portal.RemoteDesktop.html)). Mutter shipped emulated input in 45, with GNOME 46 as the practical baseline. `SelectDevices` accepts `persist_mode=2` (until revoked) and returns a single-use `restore_token` that must be re-saved on every restore ([spec](https://github.com/flatpak/xdg-desktop-portal/blob/main/data/org.freedesktop.portal.RemoteDesktop.xml), [issue 850](https://github.com/flatpak/xdg-desktop-portal/issues/850)). In practice, screen lock invalidates the token, and GNOME maintainers have stated on [discourse](https://discourse.gnome.org/t/persistent-remote-desktop-access-api/19415) that the portal is designed around local per-connection approval rather than unattended persistence ([xdg-desktop-portal-gnome#114](https://gitlab.gnome.org/GNOME/xdg-desktop-portal-gnome/-/issues/114)). No clean test of keyboard-only `persist_mode=2` across daemon restart and screen lock on GNOME 50 was found — running that 1-day empirical spike is mandatory before building or rejecting a portal dispatcher ([OQ-GN2](#11-decision-ledger)). mavor is already unconditionally cgo ([`AGENTS.md`](../../AGENTS.md)), so cgo is not a blocker, though `github.com/bnema/libei-go-bindings` was v0.1.0 (2025-06-15); starting with D-Bus `NotifyKeyboardKeysym` avoids a pre-1.0 dependency until latency demands EIS.
- **`ydotool` / `uinput`.** Works beneath every compositor via kernel `uinput` and `ydotoold` ([upstream README](https://github.com/ReimuNotMoe/ydotool)). Access requires a udev rule plus `input`-group membership or a loosened daemon socket — any process able to reach it can synthesize arbitrary input systemwide without scoping or revocation. It emits raw evdev scancodes and mis-types on non-US layouts without manual mapping. If supported at all ([OQ-GN3](#OQ-GN3)), it must be an explicit opt-in driver never configured by `mavor setup`.
- **GNOME Shell extension.** Runs inside the Shell process on Clutter and can inject via `Clutter.Seat.create_virtual_device` without per-session prompts. Because the HUD is already solved in pure Go via XWayland, an extension would exist solely for injection (and optionally release-event hotkeys). The cost is a JavaScript component on GNOME's March/September release cadence ([handbook](https://handbook.gnome.org/release-planning.html)) with no API stability guarantee (GNOME 45 broke every pre-45 extension when moving to ES modules; [shell-dev](https://blogs.gnome.org/shell-dev/2023/09/02/extensions-in-gnome-45/)) and Shell review rules forbidding binary spawning.
- **AT-SPI2 & IBus.** AT-SPI2 `EditableText.InsertText` needs no prompt, but toolkit coverage (terminals, Electron) is unproven (`nerd-dictation` uses `xdotool`/`ydotool`; GTK 4.18's AccessKit migration does not replace AT-SPI on Linux; [GTK blog](https://blogs.gnome.org/gtk/2025/05/12/an-accessibility-update/)). IBus (`Vocalinux`, [IBus-Speech-To-Text](https://github.com/PhilippeRo/IBus-Speech-To-Text)) works atomically via `commit_text`, but forces users to switch input methods and conflicts with CJK IMEs — rejected.
- **Dead end:** `org.gnome.Shell.Eval` is gated behind Mutter's `unsafe-mode` since GNOME 42 and is unavailable in normal sessions.

### 3.2 The hotkey — where GNOME is better than sway

GNOME custom shortcuts (`org.gnome.settings-daemon.plugins.media-keys.custom-keybinding`) fire on **press only** ([gnome-shell#2838](https://gitlab.gnome.org/GNOME/gnome-shell/-/issues/2838) remains unshipped), leaving GNOME users with `mavor toggle` unless mavor adds a hotkey client.

`org.freedesktop.portal.GlobalShortcuts` emits **`Activated` on key down and `Deactivated` on key up** ([spec](https://flatpak.github.io/xdg-desktop-portal/docs/doc-org.freedesktop.portal.GlobalShortcuts.html)), avoiding sway's `bindsym --release` race where pressing another key swallows the release event ([`wayland-dictation-stack.md`](../research/wayland-dictation-stack.md#31-sway-does-give-you-key-release--the-premise-needs-correcting)).

| | `bindsym --release` (today) | `GlobalShortcuts` portal |
| :--- | :--- | :--- |
| Available on | wlroots compositors | GNOME 48+ (March 2025), KDE Plasma 6+, Hyprland — **not** `xdg-desktop-portal-wlr` ([issue 240](https://github.com/emersion/xdg-desktop-portal-wlr/issues/240)) |
| Press and release | Yes, with known race | Yes, `Activated` / `Deactivated` |
| Who picks the key | User, in compositor config | User, in Settings → Apps → mavor → Global Shortcuts |
| Across daemon restart | Compositor holds binding | Daemon re-binds session; user's key assignment persists by app id + shortcut id |
| Permission | None | One-time dialog on first bind |

Consequences:

- **mavor cannot claim a default key on GNOME:** the daemon declares shortcut IDs/descriptions and the user binds them in Settings.
- **New daemon surface:** the daemon becomes a D-Bus portal client alongside its Unix-socket IPC (`mavor start`/`stop`/`toggle` remain unchanged).
- **Non-sandboxed registration required:** recent `xdg-desktop-portal` (including GNOME 50) requires non-sandboxed apps to call `org.freedesktop.host.portal.Registry.Register` with their app ID first ([electron#51875](https://github.com/electron/electron/issues/51875)).

If a Shell extension were built anyway ([OQ-GN5](#OQ-GN5)), Mutter's `META_KEY_BINDING_TRIGGER_RELEASE` ([reference](https://mutter.gnome.org/meta/flags.KeyBindingFlags.html)) provides release events without the portal.

---

## 4. The proposed shape, if GNOME injection is built

### 4.1 Pure decision vs. effectful shell and one-writer rules

Presentation and output remain independent seams. A single "GNOME backend" cannot represent KDE (which uses layer-shell for the HUD and a non-wlroots dispatcher for typing).

**Capability probe** *(coined here)* — a lightweight, read-only startup Wayland registry roundtrip (`Dial` + `wl_display.get_registry` + `Roundtrip` + close, binding no globals) recording which compositor globals are advertised (`zwlr_layer_shell_v1`, `zwp_virtual_keyboard_manager_v1`, and `zwlr_data_control_manager_v1`), as opposed to `$XDG_CURRENT_DESKTOP` sniffing or `$PATH` binary checks. It must be separate from [`wayland.Connect`](../../internal/wayland/protocol.go#L71), which immediately requires `zwlr_layer_shell_v1` ([`internal/wayland/protocol.go#L133`](../../internal/wayland/protocol.go#L133)) and therefore fails on GNOME before reporting keyboard or data-control globals.

- **Pure decision layer (`ResolveInjectionBackend`):** takes `(caps WaylandCaps, outCfg config.Output, advCfg config.Advanced)` and returns an explicit `InjectionPlan` or a validation error. No I/O, no D-Bus, no Wayland calls.
  - When `outCfg.CopyOnly()` is true, returns the explicit clipboard backend (`wayland` or `x11`) directly without requiring any keyboard protocol.
  - When `outCfg` is a paste or typing mode (`paste-leave-transcript`, `paste-restore-previous`, `paste-clear`, `type-only`, `type-leave-transcript`), resolves `advanced.injection_driver` (`"auto"` default, `"native"`, `"wtype"`, `"portal"`, `"uinput"`).
  - **Clipboard and chord pairing for paste modes on GNOME:** `type-only` needs only the injection driver, whereas `paste-*` and `type-leave-transcript` also write `CLIPBOARD`. Because Mutter does not advertise `zwlr_data_control_manager_v1` (causing `wl-copy` to fail or hang without focus), requesting `paste-*` or `type-leave-transcript` with default `clipboard_backend = "wayland"` fails startup naming the missing protocol and pointing to `type-only` or explicit `clipboard_backend = "x11"`. Relaxing `Output.ValidateMode` ([`internal/config/config.go#L225-L242`](../../internal/config/config.go#L225-L242)) allows explicit `clipboard_backend = "x11"` to pair `X11Clipboard` (`CLIPBOARD`-only, [`internal/output/x11_clipboard.go#L15-L17`](../../internal/output/x11_clipboard.go#L15-L17)) with the injection driver for `paste-leave-transcript` and `type-leave-transcript`; because `DefaultPasteChord` is `"shift+insert"` ([`internal/config/config.go#L53`](../../internal/config/config.go#L53), which pastes `PRIMARY` in terminals) and `X11Clipboard` never populates `PRIMARY`, `paste-leave-transcript` with `clipboard_backend = "x11"` rejects `"shift+insert"` at validation/startup and requires an explicit `CLIPBOARD`-reading chord (`"ctrl+v"` or `"ctrl+shift+v"`). `paste-restore-previous` and `paste-clear` remain rejected on `clipboard_backend = "x11"` unless X11 selection snapshot/restore and `PRIMARY` support are explicitly built.
  - Under `"auto"`, selects in-process `zwp_virtual_keyboard_v1` (or `wtype`) if `zwp_virtual_keyboard_manager_v1` is advertised; otherwise selects `"portal"` if available. Never auto-selects `"uinput"` and **never silently falls back to `copy-only`** (settled in [OQ-GN4](#11-decision-ledger)).
  - Under a named driver (`"native"`, `"wtype"`, `"portal"`, `"uinput"`), requests that driver strictly; if unavailable, daemon startup fails with an actionable error naming the driver and pointing GNOME users to explicit `[output] mode = "copy-only", clipboard_backend = "x11"` if they prefer manual paste.
- **Effectful shell (`cmd/mavor/main.go` `selectOutput`, `internal/output`):** runs the startup probe once before serving the IPC socket, constructs the single dispatcher, and registers its `Close()` hook.
- **One-writer rules:**
  - **Output dispatcher:** exactly one `output.Dispatcher` instance exists per daemon lifetime, constructed once in `selectOutput`. Nothing re-selects at runtime (preventing racing portal sessions on one seat).
  - **Restore token store (if portal ships):** one file under `$XDG_STATE_HOME/mavor/portal-token` written atomically only by the portal dispatcher after each successful restore.
  - **Hotkey triggers (if `GlobalShortcuts` ships):** one D-Bus listener goroutine maps `Activated` to `start` and `Deactivated` to `stop` through the same serialized daemon control channel as Unix-socket IPC. Redundant triggers (`start` while recording, `stop` while idle) are no-ops, so portal and CLI triggers cannot race on the state machine.

```mermaid
flowchart TD
    start["daemon start"] --> mode{"output.mode == copy-only?"}
    mode -->|yes| clip["explicit Clipboard / X11Clipboard (no keyboard probe)"]
    mode -->|no| probe["probe Wayland registry once"]
    probe --> drv{"advanced.injection_driver"}
    drv -->|"auto (default)"| vk{"zwp_virtual_keyboard_manager_v1 advertised?"}
    vk -->|yes| native["Native / wtype injection"]
    vk -->|no| portal["RemoteDesktop portal driver"]
    drv -->|"named driver"| named["start named driver or refuse startup"]
    portal --> pfail{"portal available & permitted?"}
    pfail -->|yes| ok["injection active"]
    pfail -->|no| err["fail loudly; never silently switch to copy-only"]
```

### 4.2 Configuration surface

New keys in `[advanced]` beside existing placement overrides (keeping `[output] mode` as the single owner of the six delivery modes from [`output-modes.md`](output-modes.md)):

```toml
[advanced]
# Keystroke injection backend used by paste-* and type-* output modes.
# Ignored when [output] mode = "copy-only".
#   "auto"   — probe Wayland registry; use virtual-keyboard-v1 or portal (default)
#   "native" — require in-process virtual-keyboard-v1
#   "wtype"  — require virtual-keyboard-v1 via wtype
#   "portal" — require RemoteDesktop portal
#   "uinput" — require ydotoold / uinput (opt-in only; never configured by setup)
injection_driver = "auto"

# Opt-in org.freedesktop.portal.GlobalShortcuts D-Bus client for push-to-talk
# (only if OQ-GN6 is ruled A). Default false so wlroots users keep compositor bindings.
global_shortcuts = false
```

Omitting `injection_driver` (or setting `""`) defaults to `"auto"`, and omitting `global_shortcuts` defaults to `false`, preserving existing `config.toml` files without migration. Any unrecognized `injection_driver` value fails config validation at startup and in `mavor doctor`, naming the valid drivers.

### 4.3 If a Shell extension is built instead

If [OQ-GN5](#OQ-GN5) is ruled yes, GNOME's review rules invert ownership: the extension owns a D-Bus interface and the Clutter virtual seat inside the Shell process; the Go daemon becomes a D-Bus client and the extension never spawns binaries. Compatibility tracks GNOME's release train rather than mavor's.

---

## 5. Failure paths, degenerate cases, and what done looks like

### 5.1 Remaining truth-telling gaps on the current tree

`emitOutcome` ([`internal/daemon/daemon.go#L938-L948`](../../internal/daemon/daemon.go#L938-L948)) already displays `"Output failed — saved in mavor history"` on the HUD when `Emit` fails, and `checkHUD` ([`cmd/mavor/doctor.go#L1068`](../../cmd/mavor/doctor.go#L1068)) probes GNOME HUD readiness. Two gaps remain even before any GNOME injection work:

1. **`mavor doctor` does not probe `zwp_virtual_keyboard_manager_v1` or `zwlr_data_control_manager_v1`.** `checkWtype`, `checkClipboard`, and `checkOutput` test `$PATH` only, so they report green on GNOME/KDE in default `paste-leave-transcript` mode when injection (and Wayland `wl-copy` on GNOME) cannot work.
2. **Several non-clipboard `Emit` helper calls have no deadline.** `Paste`'s `wl-paste` snapshots and chord call, `Native`'s trailing `wl-copy`, and `Wayland`'s `wtype`/`wl-copy` calls inherit the daemon-lifetime context, so a hung helper (such as `wl-copy` without `wlr-data-control`) can wedge the FSM in `Transcribing`. A flat 3-second whole-`Emit` timeout would truncate legitimate long `wtype` dictations (measured at 4.14 ms/char, or 5.6 s for 1,300 characters in [`internal/output/native.go#L17-L19`](../../internal/output/native.go#L17-L19)). **Design rule:** enforce a 3-second (`ClipboardLaunchTimeout`) deadline on every bounded helper/chord call (`wl-paste` snapshot, `wl-copy`/`xclip` startup, paste-chord injection, and portal session/chord D-Bus calls), and a length-proportional deadline on character-by-character typing (`3 s + max(10 ms, typing_delay_ms + 10 ms) * rune_count`, capped at 60 s — constants, not user knobs until real hardware proves them wrong).

### 5.2 Degenerate cases

- **No portal available (`org.freedesktop.portal.RemoteDesktop` or `ConnectToEIS` absent):** fail startup with a clear error naming the missing portal and suggesting explicit `[output] mode = "copy-only", clipboard_backend = "x11"` on GNOME. Never silently downgrade to clipboard-only.
- **Paste mode without `zwlr_data_control_manager_v1` (and `clipboard_backend != "x11"`):** fail startup naming the missing Wayland data-control protocol and pointing the user to `type-only` or explicit `clipboard_backend = "x11"`, rather than invoking `wl-copy` to hang until the 3-second helper deadline.
- **`paste-leave-transcript` with `clipboard_backend = "x11"` and `paste_chord = "shift+insert"` (the default):** fail config validation and startup naming that `X11Clipboard` populates `CLIPBOARD` only (never `PRIMARY`) and requiring an explicit `CLIPBOARD` chord (`"ctrl+v"` or `"ctrl+shift+v"`), rather than silently pasting stale `PRIMARY` text in terminals.
- **`global_shortcuts = true` without `org.freedesktop.portal.GlobalShortcuts` (or `Registry.Register` failure):** fail daemon startup loudly naming the missing portal and suggesting `global_shortcuts = false` (never silently ignore an explicit opt-in).
- **`GlobalShortcuts` consent dialog denied:** do **not** retry in a loop. Record the denial in `mavor status` and keep Unix-socket IPC (`mavor toggle`/`start`/`stop`) functional until daemon restart or `mavor doctor --fix`.
- **Portal permission denied:** do **not** retry automatically. Record the denial, surface it on the HUD and in `mavor status`, and wait for an explicit user action (`mavor doctor --fix` or daemon restart).
- **Portal session revoked mid-session (screen lock burns token):** the first failing `Emit` preserves the transcript in `mavor history`, shows the HUD error state, and marks the session revoked in `mavor status`. Never pop a consent dialog mid-dictation (steals focus).
- **X11 session (`$WAYLAND_DISPLAY` unset):** GNOME 50 removed the X11 session ([release notes](https://release.gnome.org/50/)). Refuse startup with a message stating X11 sessions are unsupported rather than only `"no Wayland session detected"`.
- **Shell extension disabled after a GNOME upgrade (if [OQ-GN5](#OQ-GN5) is yes):** missing D-Bus name is a first-class startup/emit failure naming the extension ID and declared Shell version, never silence.
- **Two concurrent dispatchers:** impossible by construction — one dispatcher per daemon lifetime ([§4.1](#41-pure-decision-vs-effectful-shell-and-one-writer-rules)).

### 5.3 What done looks like

- **If [OQ-GN1](#OQ-GN1) is ruled A (keep GNOME HUD + manual paste, no injection):**
  - `mavor doctor` probes `zwp_virtual_keyboard_manager_v1` (for paste/typing modes) and `zwlr_data_control_manager_v1` (for Wayland clipboard modes) and explicitly tells GNOME/KDE users to configure `[output] mode = "copy-only"` (with `clipboard_backend = "x11"` on GNOME) when absent.
  - Every `Emit` path enforces the bounded helper/chord (3 s) and length-proportional typing (capped at 60 s) deadlines.
  - `README.md` and `docs/user-guide.md` state the compositor matrix honestly (wlroots = full injection; GNOME = HUD + explicit manual paste).
- **If [OQ-GN1](#OQ-GN1) is ruled B (build GNOME/KDE synthetic injection):**
  - The 1-day GNOME 50 spike ([OQ-GN2](#11-decision-ledger)) result is recorded with observed GNOME Shell version and post-lock behavior.
  - `mavor doctor` reports the probed Wayland globals and resolved injection driver; `mavor status` reports active/revoked portal state.
  - Dictation injects into a focused window on KDE Plasma and GNOME without stealing focus, and a revoked/denied session fails visibly on the HUD while preserving transcripts in `mavor history`.

---

## 6. Non-goals

- **Rebuilding the GNOME HUD.** Already shipped via passive XWayland ([`gnome-hud.md`](gnome-hud.md)).
- **X11 desktop sessions.** GNOME 50 removed the X11 session; XWayland is used only inside GNOME Wayland for the shipped HUD and explicit X11 clipboard bridge.
- **macOS and Windows.** Covered by [`porting-to-macos.md`](porting-to-macos.md).
- **Changes to `audio.Recorder` or `speech.Transcriber`.** Both are already desktop-agnostic.
- **Preedit, inline partial text, or an IBus IME product.** Rejected in [§3.1](#31-injection--the-port-that-actually-matters) and [`wayland-dictation-stack.md`](../research/wayland-dictation-stack.md#17-what-an-ime-based-approach-would-actually-buy).
- **Publishing to `extensions.gnome.org`.** Separate decision if an extension is ever built.
- **Patching Mutter or building a generic plugin system.** Two or three backends per seam is a `switch`, not a plugin framework.

---

## 7. Risks

| # | Risk | Mitigation |
| :--- | :--- | :--- |
| R1 | `RemoteDesktop` portal prompts after every screen lock, making GNOME dictation unusable | Run the 1-day spike ([OQ-GN2](#11-decision-ledger)) *before* implementing a portal dispatcher |
| R2 | A GNOME release breaks an extension and injection stops silently | Treat missing D-Bus name as a named startup/emit error ([§5.2](#52-degenerate-cases)); pin and test one Shell version per release |
| R3 | The only Go `libei` binding (`libei-go-bindings`) is v0.1.0 third-party cgo | Start with D-Bus `NotifyKeyboardKeysym` (zero new cgo dependency) and adopt EIS only if latency requires it |
| R4 | `ydotool` mis-types on non-US keyboard layouts | Opt-in only; `mavor doctor` warns when `uinput` is active on a non-`us` layout |
| R5 | Hung clipboard/typing helper wedges the FSM in `Transcribing` | Enforce the 3-second helper/chord and length-proportional typing deadlines across all `Emit` implementations ([§5.1](#51-remaining-truth-telling-gaps-on-the-current-tree)) |
| R6 | `xdg-desktop-portal` changes non-sandboxed registration requirements (as in GNOME 50's `Registry.Register`) | Call `Registry.Register` from the first commit and treat portal refusal as a named startup error |

---

## 8. What I could not confirm

Checked 2026-09-06 unless noted:

- Whether a keyboard-only `RemoteDesktop` session with `persist_mode=2` survives daemon restart and screen lock on GNOME 50 without re-prompting (deferred to the 1-day spike in [OQ-GN2](#11-decision-ledger)).
- Closing comments on [mutter#973](https://gitlab.gnome.org/GNOME/mutter/-/issues/973) and [gnome-shell#1141](https://gitlab.gnome.org/GNOME/gnome-shell/-/issues/1141), and whether `ext-layer-shell-v1` has moved past Draft.
- Direct KWin confirmation that `virtual-keyboard-v1` remains absent in 2026 beyond the open bug tracker.
- Which Linux toolkits implement AT-SPI `EditableText.InsertText` in practice.
- Which `xdg-desktop-portal` release stabilized `GlobalShortcuts`, which Mutter release added `TRIGGER_RELEASE`, and when GNOME's permission store forgets a `GlobalShortcuts` grant.

---

## 9. Sequencing (what I would build, in order)

1. **Truth-telling on the current platform (regardless of [OQ-GN1](#OQ-GN1)):** probe `zwp_virtual_keyboard_manager_v1` and `zwlr_data_control_manager_v1` in `mavor doctor` via a lightweight read-only registry roundtrip, and enforce the bounded helper/chord and length-proportional typing deadlines across all dispatchers.
2. **One-day spike ([OQ-GN2](#11-decision-ledger), gated on [OQ-GN1](#OQ-GN1) = B):** throwaway program opening a keyboard-only `RemoteDesktop` session with `persist_mode=2`, typing a word, restarting, locking/unlocking the screen, and trying again on GNOME 50.
3. **Portal injection dispatcher (if [OQ-GN1](#OQ-GN1) is B and spike passes):** D-Bus `NotifyKeyboardKeysym` first, selected via capability probe, exercised on **KDE Plasma first** (where layer-shell HUD already works) before GNOME.
4. **GNOME push-to-talk (if [OQ-GN6](#OQ-GN6) is A):** opt-in `GlobalShortcuts` D-Bus client feeding daemon `start`/`stop`, keeping wlroots CLI bindings untouched.
5. **Only if portal fails and policy approves:** opt-in `uinput` ([OQ-GN3](#OQ-GN3)) or a Shell extension ([OQ-GN5](#OQ-GN5)).

---

## 10. Open Questions

1. 💬 **OQ-GN1: Should mavor pursue synthetic text injection on GNOME beyond HUD + manual paste?**

   A GNOME user runs mavor today with the shipped passive XWayland HUD and `[output] mode = "copy-only", clipboard_backend = "x11"`, then presses Ctrl+V after each utterance. Adding automatic typing or paste-chord injection requires either a portal dispatcher (possibly prompting after lock), an opt-in `uinput` grant, or a Shell extension.

   - **A — Keep GNOME on HUD + explicit manual paste.** Ship the `mavor doctor` capability probe and bounded `Emit` deadlines, document GNOME as HUD + manual paste, and defer injection until the portal story stabilizes or users demand it.
   - **B — Commit to GNOME/KDE synthetic injection.** Run the 1-day portal spike ([OQ-GN2](#11-decision-ledger)) and build a non-wlroots injection dispatcher so GNOME and KDE users get hands-free text entry.

   <!-- vantage: question id=OQ-GN1 leaning="A (Keep GNOME on HUD + explicit manual paste) — ship the truth-telling fixes now and defer injection until a user needs it or the portal spike proves prompt-free persistence." -->

   _Leaning:_ A (Keep GNOME on HUD + explicit manual paste) — ship the truth-telling fixes now and defer injection until a user needs it or the portal spike proves prompt-free persistence. _(Designer's leaning; owner may overturn.)_

   **Answer:**
   > _(empty — fill in when decided)_

2. 💬 **OQ-GN3: If GNOME/KDE injection is pursued and the portal re-prompts on lock, should opt-in `uinput` (`ydotool`) ship as a supported driver?**

   A user on GNOME or KDE wants prompt-free dictation without a Shell extension. Today mavor has no `uinput` driver. Supporting `ydotool` makes injection work on every Linux desktop, but puts `usermod -aG input` (an unscoped, systemwide input grant) into mavor's supported documentation.

   - **A — Ship as an explicit opt-in driver.** Users must set `advanced.injection_driver = "uinput"` and configure udev/`ydotoold` themselves; `mavor setup` never touches it.
   - **B — Never support `uinput`/`ydotool`.** Refuse the systemwide privilege footprint entirely; if the portal fails, GNOME stays manual-paste (or uses an extension).

   <!-- vantage: question id=OQ-GN3 leaning="A (Ship as an explicit opt-in driver) — never default and never wired by mavor setup, so users who accept the privilege trade-off have an escape hatch." -->

   _Leaning:_ A (Ship as an explicit opt-in driver) — never default and never wired by `mavor setup`, so users who accept the privilege trade-off have an escape hatch. _(Designer's leaning; owner may overturn.)_

   **Answer:**
   > _(empty — fill in when decided)_

3. 💬 **OQ-GN5: Should mavor ever own a GNOME Shell JavaScript extension for prompt-free injection?**

   The GNOME HUD already ships in pure Go over XWayland, so a Shell extension would exist solely for prompt-free `ClutterVirtualInputDevice` typing (and release-event hotkeys). Owning one adds a JavaScript component on GNOME's six-month release cycle with no API stability guarantee.

   - **A — Never own a GNOME Shell extension.** Keep mavor a pure Go/cgo daemon; rely on portals, opt-in `uinput`, or explicit manual paste on GNOME.
   - **B — Allow a Shell extension if portals fail.** Accept the six-month Shell maintenance burden to deliver prompt-free injection and native key-release on GNOME.

   <!-- vantage: question id=OQ-GN5 leaning="A (Never own a GNOME Shell extension) — with the HUD already solved in Go, taking on GNOME's unstable six-month JS ABI for injection alone is not worth the maintenance cost." -->

   _Leaning:_ A (Never own a GNOME Shell extension) — with the HUD already solved in Go, taking on GNOME's unstable six-month JS ABI for injection alone is not worth the maintenance cost. _(Designer's leaning; owner may overturn.)_

   **Answer:**
   > _(empty — fill in when decided)_

4. 💬 **OQ-GN6: If GNOME injection is pursued, should mavor add an opt-in `GlobalShortcuts` D-Bus client for push-to-talk?**

   A GNOME user binds `mavor toggle` in GNOME Settings because custom shortcuts have no key-release trigger. Adding a `GlobalShortcuts` portal client gives GNOME (and KDE) real hold-to-talk via `Activated`/`Deactivated` signals, but adds a D-Bus portal session and `Registry.Register` handshake that wlroots users never use.

   - **A — Add opt-in `GlobalShortcuts` alongside GNOME injection.** Hold-to-talk works on GNOME and KDE; wlroots keeps compositor CLI bindings untouched.
   - **B — Stay toggle-only on GNOME.** Keep hotkeys outside the daemon entirely and document `mavor toggle` as the GNOME interaction.

   <!-- vantage: question id=OQ-GN6 leaning="A (Add opt-in GlobalShortcuts alongside GNOME injection) — hold-to-talk is core to mavor, so if we build GNOME injection it should ship with release-event hotkeys while leaving wlroots unchanged." -->

   _Leaning:_ A (Add opt-in `GlobalShortcuts` alongside GNOME injection) — hold-to-talk is core to mavor, so if we build GNOME injection it should ship with release-event hotkeys while leaving wlroots unchanged. _(Designer's leaning; owner may overturn.)_

   **Answer:**
   > _(empty — fill in when decided)_

---

## 11. Decision Ledger

| ID | Ruling / Decision | Date | Settled in | Built |
| :--- | :--- | :--- | :--- | :--- |
| OQ-GN2 | If GNOME/KDE synthetic injection is approved ([OQ-GN1](#OQ-GN1) = B), run a 1-day GNOME 50 `RemoteDesktop` (`persist_mode=2`) spike to measure daemon-restart and screen-lock behavior before building or rejecting a portal dispatcher. _(Designer's decision under standard measure-before-building engineering practice; owner may overturn.)_ | 2026-12-17 | [§3.1](#31-injection--the-port-that-actually-matters), [§9](#9-sequencing-what-i-would-build-in-order) | No |
| OQ-GN4 | No silent or automatic fallback to clipboard-only mode when a compositor lacks `zwp_virtual_keyboard_manager_v1`: `copy-only` is an explicit `[output] mode` choice, and unavailable injection fails loudly in `mavor doctor` and daemon startup. _(Designer's decision aligned with [`gnome-clipboard-design-plan.md`](gnome-clipboard-design-plan.md) and the standing no-silent-fallback ruling; owner may overturn.)_ | 2026-12-17 | [§4.1](#41-pure-decision-vs-effectful-shell-and-one-writer-rules), [§5.2](#52-degenerate-cases) | Partial (`copy-only` explicit; startup capability probe pending) |
