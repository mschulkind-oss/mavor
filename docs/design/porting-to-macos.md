---
title: "macOS is not a fifth compositor"
author: "Matthew Schulkind"
date: 2026-12-18
status: in-review
stage: DESIGN
next: "Rule OQ-MAC2 (Apple Developer Program ownership) before any macOS code; if yes, run the §11 step-1 TCC/CGEventPost spike and rule OQ-MAC3–OQ-MAC5"
tags: [design, macos, porting, permissions, packaging, overlay, audio, tcc]
summary: "What porting mavor to macOS actually costs: three files block the build (two in internal/wayland, one in internal/output), five seams need new implementations, nine Linux assumptions sit below those seams with no interface in front of them, and the platform's permission model turns a CLI daemon into a signed, notarized .app."
vantage:
  status-chip: true
---

# macOS is not a fifth compositor

**Status:** 2026-12-18. Audited against `c05b980`. Nothing built. External macOS claims retain their 2026-09-06 check dates; [§13](#13-what-i-could-not-confirm) lists what cannot be confirmed without a Mac.

> **In short.** Porting mavor to macOS is not a fifth compositor backend — it is a second product: a signed, notarized `.app` that owns the main thread, ships its own audio resampler, and navigates TCC's signature-keyed permission model.

**Why it matters.** [`../../AGENTS.md`](../../AGENTS.md) says "`audio.Recorder`, `speech.Transcriber`, `overlay.Overlay`, and `output.Dispatcher` are four independent interfaces, and only the last two are desktop-specific." On macOS, all four plus `audio.Ducker` and nine unguarded Linux assumptions sit below or across the seams, AppKit claims `main()`, and a bare CLI binary is effectively un-grantable for Accessibility on current macOS.

**The shape.** A signed `mavor.app` bundle whose main thread runs `NSApplication` (hosting a non-activating `NSPanel` overlay and optional Carbon hotkey), while the existing daemon goroutine runs unchanged behind platform-selected seams and a pure path/permission/capability resolution layer.

**Cost.** An Apple Developer Program membership ($99/yr), per-release notarization and stapling on a native macOS runner, Mach-O dylib rpath rewriting, and a permission surface that re-prompts whenever the signing identity changes.

**Start at [§3](#3-three-macos-facts-that-reshape-the-product)** — the three platform facts that turn this from a port into a repackaging.

**Needs your ruling:** [OQ-MAC2](#OQ-MAC2), [OQ-MAC3](#OQ-MAC3), [OQ-MAC4](#OQ-MAC4), [OQ-MAC5](#OQ-MAC5).

**Reads with:**
[`../reference/how-mavor-works.md`](../reference/how-mavor-works.md) (the seams this doc tests, and the authority on what mavor is),
[`configuration-surface.md`](configuration-surface.md) (the cgo-always ruling and thread/provider defaults re-derived for Apple hardware),
[`output-modes.md`](output-modes.md) (the six shipped output modes and paste-first default),
[`../roadmap.md`](../roadmap.md) (where this thread is parked),
[`porting-to-gnome.md`](porting-to-gnome.md) (the sibling port question — a different desktop, testing the same claim).

---

## 1. The verdict

**P1. The four-interface claim is half true, and the false half is the
expensive half.** Writing `audio.Recorder`, `speech.Transcriber`,
`overlay.Overlay` and `output.Dispatcher` for macOS is real work but ordinary
work — a few thousand lines of cgo against documented Apple APIs. The work that
is *not* ordinary is everything the interfaces do not cover:
[§2.3](#23-below-the-seam-nine-linux-assumptions-with-no-interface-in-front-of-them)
counts nine platform dependencies with no seam in front of them, and
[§3](#3-three-macos-facts-that-reshape-the-product) counts three platform facts
that change the artifact mavor ships as.

**P2. On macOS the artifact is an `.app`, not a binary.** This is the ruling
everything else depends on. macOS's permission subsystem identifies a program
by its code signature and, in the Accessibility case, will not reliably show a
path-identified (non-bundled) program in System Settings at all
([§3.1](#31-tcc-keys-permission-to-a-signature-and-a-bare-binary-is-barely-addressable)).
A dictation tool whose entire job is to type into other applications cannot
ship as something the user is unable to authorize.

**P3. The keybind is a feature now, not a footnote.** On Linux the compositor
owns it: two lines in a sway config, zero code in mavor
([`../quickstart.md`](../quickstart.md)). macOS has no such file. Either mavor
registers a global hotkey itself — new code, a new run loop, a new failure mode
— or it ships without the interaction that defines it
([§3.3](#33-there-is-no-compositor-config-file-the-keybind-moves-inside)).

**P4. Keep the single cgo build on macOS, with whisper.cpp getting Metal for free.**
mavor's default model (`whisper-base.en`) is already whisper.cpp, which gets
Metal from Homebrew by default, and `sherpa-onnx-go-macos/v2 v2.0.3` now
declares a macOS **11.0** floor on Apple Silicon
([§6.2](#62-the-vendored-onnx-runtime-now-declares-macos-110-on-apple-silicon)),
removing the earlier SDK-floor blocker. macOS therefore keeps the single
cgo-always build ([`configuration-surface.md`](configuration-surface.md#4-the-build-is-cgo-always),
[OQ-MAC1](#decision-ledger)) with Mach-O dylib staging and a `LC_BUILD_VERSION`
regression test.

**P5. Do not start this to "prove the architecture is portable."** It is a real
port with a real recurring cost — a $99/yr membership, a notarization step on
every release, and a permission surface that re-prompts whenever the signature
changes ([§7](#7-distribution-and-what-it-costs-every-release)). Start it
because someone wants to dictate on a Mac.

> [!NOTE]
> **This doc's scope is macOS only.** Whether mavor should support desktops
> that are not wlroots at all is a different question with a different answer,
> because a non-wlroots Linux desktop shares mavor's process model, its paths,
> its packaging and its permission model — none of which macOS shares.

---

## 2. What the code actually says today

Verified 2026-12-18 against `c05b980`, in this container, with the Go toolchain
targeting `darwin/arm64`.

### 2.1 Three files block the build: two in `internal/wayland` and one in `internal/output`

Every non-cgo package that does not import
[`internal/wayland`](../../internal/wayland) (`audio`, `config`, `history`,
`ipc`, `models`, `perf`, `state`) compiles cleanly under
`GOOS=darwin GOARCH=arm64 CGO_ENABLED=0`. Three files block the Darwin build:
two in `internal/wayland` (`internal/overlay` fails only because it imports it)
and one in `internal/output`:

```console
$ GOOS=darwin GOARCH=arm64 CGO_ENABLED=0 go build ./internal/wayland/
# github.com/mschulkind-oss/mavor/internal/wayland
internal/wayland/shm.go:22:18: undefined: unix.MemfdCreate
internal/wayland/shm.go:22:52: undefined: unix.MFD_CLOEXEC
internal/wayland/shm.go:22:69: undefined: unix.MFD_ALLOW_SEALING
internal/wayland/shm.go:35:47: undefined: unix.F_ADD_SEALS
internal/wayland/shm.go:35:65: undefined: unix.F_SEAL_SHRINK
internal/wayland/shm.go:35:84: undefined: unix.F_SEAL_GROW
internal/wayland/virtualkbd.go:125:18: undefined: unix.MemfdCreate
internal/wayland/virtualkbd.go:125:51: undefined: unix.MFD_CLOEXEC
```

`allocShared` in
[`internal/wayland/shm.go#L22`](../../internal/wayland/shm.go#L22) and
`uploadKeymap` in
[`internal/wayland/virtualkbd.go#L125`](../../internal/wayland/virtualkbd.go#L125)
use `memfd_create` to hand the compositor a shared buffer or keymap it can map.
A third Linux-only call sits in
[`internal/output/x11_clipboard.go#L93`](../../internal/output/x11_clipboard.go#L93),
which sets `syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}` (masked in
`go build ./internal/output/` only because `internal/wayland` fails first);
Darwin's `syscall.SysProcAttr` has no `Pdeathsig` field. All three are the right
calls on Linux and have no darwin analogue.

**This is not the interesting fact, and it is worth saying why.** The tree
carries **no platform build tags at all** — the only `//go:build` lines in
mavor's own source are test tags (`integration`, `e2e`, `gnome`, `race`/`!race`).
Nothing selects an implementation by `GOOS`; there is no `_linux.go` suffix
anywhere. So the fix is not "guard `shm.go`, `virtualkbd.go`, and
`x11_clipboard.go`". The fix is that a platform axis has to be introduced to a
codebase that has never had one, and every seam listed below grows a second
implementation behind it at the same time.

### 2.2 The five seams, and what each needs on macOS

[`../reference/how-mavor-works.md`](../reference/how-mavor-works.md#the-seams)
names five, not the four in [`../../AGENTS.md`](../../AGENTS.md) —
`audio.Ducker` is a seam too. Line references verified 2026-12-18 against
`c05b980`:

| Seam | Declared at | Linux implementation | What macOS needs |
| :--- | :--- | :--- | :--- |
| `audio.Recorder` | [`internal/audio/audio.go#L26`](../../internal/audio/audio.go#L26) (plus optional `ChunkReader` at [`#L39`](../../internal/audio/audio.go#L39) and `ExitWatcher` at [`#L47`](../../internal/audio/audio.go#L47)) | a `parec` child writing 16 kHz mono s16le WAV, streaming PCM chunks, and reporting premature exit | capture plus **a resampler mavor does not have today** — macOS will not hand you 16 kHz ([§5.7](#57-audio-capture-is-not-a-like-for-like-swap)) — implementing `ChunkReader` (for live preview and incremental final transcription) and `ExitWatcher`, plus a microphone grant with two different denial behaviors ([§5.1](#51-permission-states-and-the-failure-path-for-each)) |
| `audio.Ducker` | [`internal/audio/ducking.go`](../../internal/audio/ducking.go) and [`internal/audio/osc.go`](../../internal/audio/osc.go) | `CommandDucker` (`pactl`/`wpctl`) plus `OSCDucker` (UDP network mixers), composed by `Duckers` | **local ducking is `NoopDucker`** (macOS exposes no supported per-app volume control; [§10](#10-non-goals)), while `OSCDucker` is pure UDP and **already portable** |
| `speech.Transcriber` | [`internal/speech/speech.go#L25`](../../internal/speech/speech.go#L25) | `whisper-cli`, supervised `whisper-server`, in-process sherpa-onnx, or `crisp-asr` | mostly portable for `whisper.cpp` and `sherpa-onnx` ([§6](#6-inference-on-apple-hardware)); `crispasr` auto-install is currently Linux-only ([`cmd/mavor/crispasr_setup.go`](../../cmd/mavor/crispasr_setup.go)) |
| `overlay.Overlay` | [`internal/overlay/overlay.go#L49`](../../internal/overlay/overlay.go#L49) | `overlay.WL` (`wlr-layer-shell`) and `overlay.X11` (passive GNOME XWayland HUD) | a non-activating `NSPanel`, which brings a main-thread requirement the interface cannot express ([§3.2](#32-appkit-owns-the-main-thread-and-so-does-the-hotkey)) |
| `output.Dispatcher` | [`internal/output/output.go#L20`](../../internal/output/output.go#L20) | six modes ([`output-modes.md`](output-modes.md)): default paste-based (`NewPaste`), native/wtype typing (`NewNative`/`NewWayland`), or explicit copy-only (`wl-copy`/X11) | `CGEventPost` (`Cmd-V` paste or Unicode typing) plus `NSPasteboard` — and the narrow `PostEvent` grant that gates event posting (not needed for `copy-only`) |

Two things about that table are good news and worth stating plainly, because
the rest of this doc is not:

- **The painter is already portable.** `overlay.Render(Scene) (*image.RGBA,
  error)` in [`internal/overlay/paint.go#L809`](../../internal/overlay/paint.go#L809)
  is a pure function with no compositor in it — pill, waveform, preview text,
  fonts, gradients, all of it — and already drives both `overlay.WL` and
  `overlay.X11`. A macOS overlay reuses every pixel of it and writes only the
  ~200 lines that put an `*image.RGBA` into a window.
- **The IPC layer and OSC ducker are already portable.** [`internal/ipc`](../../internal/ipc)
  is `net.Listen("unix", …)` and JSON (needing only a socket directory created
  on macOS; [§2.3](#23-below-the-seam-nine-linux-assumptions-with-no-interface-in-front-of-them)),
  and [`internal/audio/osc.go`](../../internal/audio/osc.go) is pure UDP.

**But the seams are still wired directly to Linux constructors.**
[`cmd/mavor/main.go#L164`](../../cmd/mavor/main.go#L164) constructs
`audio.NewParecRecorder` by name; `selectOutput` in
[`cmd/mavor/main.go#L403-L436`](../../cmd/mavor/main.go#L403-L436) constructs
Wayland and X11 dispatchers directly; and
[`cmd/mavor/history_cmd.go#L184`](../../cmd/mavor/history_cmd.go#L184) calls
`output.NewWayland().CopyOnly` directly. Only the overlay has a factory
([`internal/overlay/factory.go`](../../internal/overlay/factory.go)), and it
selects only between Linux `x11` and `wayland`. So "implement the interface" is
preceded by introducing platform-selected constructors across audio, output,
overlay, and history copy.

### 2.3 Below the seam: nine Linux assumptions with no interface in front of them

**Below the seam** *(coined here)* — a platform dependency reached by code that
is not behind one of mavor's five interfaces, and therefore not addressed by
implementing them. Not the same as a *seam implementation*, which is the
tractable half of this port; and not a mere packaging detail, because each of
these changes program behavior rather than build inputs.

| # | Where | The assumption | What macOS wants |
| :--- | :--- | :--- | :--- |
| 1 | [`cmd/mavor/service_cmd.go#L14`](../../cmd/mavor/service_cmd.go#L14) and [`cmd/mavor/binpath.go#L68-L76`](../../cmd/mavor/binpath.go#L68-L76) | writes a **systemd** user unit to `~/.config/systemd/user/mavor.service`, drives `systemctl --user`, and gates `watchBinary` upgrade-restart (`exitUpgraded = 75`) on systemd's `INVOCATION_ID` | a login item or launchd `LaunchAgent` plist in `~/Library/LaunchAgents` — and a lifecycle ruling on whether launchd should manage the daemon at all ([OQ-MAC5](#OQ-MAC5)) |
| 2 | [`cmd/mavor/logs_cmd.go#L47`](../../cmd/mavor/logs_cmd.go#L47) | prefers **journald** via `journalctl`, falling back to the log file | accept the file-only path macOS already falls back to (with unified-log `log show` deferred) |
| 3 | [`internal/config/config.go#L897-L962`](../../internal/config/config.go#L897-L962), [`internal/config/scratch.go#L49`](../../internal/config/scratch.go#L49), [`internal/history/history.go#L48-L56`](../../internal/history/history.go#L48-L56), [`cmd/mavor/paths_cmd.go#L51-L60`](../../cmd/mavor/paths_cmd.go#L51-L60), and [`cmd/mavor/logs_cmd.go#L70-L76`](../../cmd/mavor/logs_cmd.go#L70-L76) | **XDG** paths throughout: `~/.config`, `~/.cache`, `~/.local/share`, `~/.local/state` (including direct `XDG_STATE_HOME` fallbacks in `history`, `mavor paths`, and `mavor logs`) | `~/Library/Application Support`, `~/Library/Caches`, `~/Library/Logs` by default, while honoring explicitly set `XDG_*` variables ([OQ-MAC6](#decision-ledger)) |
| 4 | [`internal/config/config.go#L862-L890`](../../internal/config/config.go#L862-L890) | physical-core count read from `/sys/devices/system/cpu/cpu*/topology/core_id` | `sysctl hw.perflevel0.physicalcpu` — and on Apple Silicon this is a *behavior* change, not a portability nicety ([§6.4](#64-the-thread-default-is-wrong-on-apple-silicon-not-merely-unportable)) |
| 5 | [`internal/config/config.go#L918-L954`](../../internal/config/config.go#L918-L954) and [`internal/ipc/ipc.go#L76`](../../internal/ipc/ipc.go#L76) | socket lands in `$XDG_RUNTIME_DIR`, else `/tmp/mavor-<uid>` — **and nothing creates that directory** | macOS never sets `XDG_RUNTIME_DIR`, so the first `mavor daemon` on a Mac fails in `net.Listen` on a missing directory. The fix is `$TMPDIR` (per-user on macOS) created `0700`, because `/tmp` is shared and the socket accepts dictation commands and returns transcripts |
| 6 | [`cmd/mavor/gpu.go#L108-L166`](../../cmd/mavor/gpu.go#L108-L166) | falls back to parsing **`ldd`** output for `whisper`, `llama`, and `crispasr`, against markers for `cuda`/`vulkan`/`rocm`/`sycl` | `otool -L` and a `metal` marker (or relying on runtime `load_backend:` output) — with no metal entry, `doctor` on a Metal build reports no GPU |
| 7 | [`cmd/mavor/doctor.go#L77-L81`](../../cmd/mavor/doctor.go#L77-L81), [`#L117-L192`](../../cmd/mavor/doctor.go#L117-L192), [`#L287-L306`](../../cmd/mavor/doctor.go#L287-L306), [`#L369-L415`](../../cmd/mavor/doctor.go#L369-L415) | `doctor` checks `WAYLAND_DISPLAY`, `parec`, `wtype`, `wl-copy`/`wl-paste`, and `xclip`; `setup` and `--fix` detect Linux distros, shell `pacman`/`apt`/`dnf` under `sudo`, install a `systemctl` unit, and print sway keybind instructions | a wholly different check list — the permission states in [§5.1](#51-permission-states-and-the-failure-path-for-each) are what a macOS `doctor` and `setup` are *for* — never runs `sudo` or Linux package managers, and prints macOS launch/hotkey steps |
| 8 | [`cmd/mavor-bench/worker.go#L142`](../../cmd/mavor-bench/worker.go#L142), [`cmd/mavor-bench/engines.go#L193`](../../cmd/mavor-bench/engines.go#L193), and [`cmd/mavor-bench/mem.go#L95-L115`](../../cmd/mavor-bench/mem.go#L95-L115) | `peakKB = int64(ru.Maxrss)`, plus `/proc/<pid>/status` (`VmHWM`) and `/proc/<pid>/fdinfo` (VRAM) for in-process peak memory | `Maxrss` is **kilobytes on Linux and bytes on Darwin**, so every subprocess peak-memory number in a macOS benchmark run would be 1024× too large silently, while in-process `VmHWM`/VRAM silently read as zero without a macOS reader or explicit absence reporting. [`cmd/mavor-bench/machine.go#L57-L105`](../../cmd/mavor-bench/machine.go#L57-L105), [`internal/perf/perf.go`](../../internal/perf/perf.go), and [`internal/speech/gpuresidency.go`](../../internal/speech/gpuresidency.go) read `/proc` and `/sys` and already degrade cleanly to empty / `ResidencyUnknown` |
| 9 | [`cmd/mavor/build_tags.go#L6-L8`](../../cmd/mavor/build_tags.go#L6-L8) and [`cmd/mavor/version.go#L16`](../../cmd/mavor/version.go#L16) | `defaultBuildTags()` hardcodes `"wayland,layer-shell,cgo"` for `mavor --version` and daemon startup logs | platform-selected build-tag string (`"appkit,cgo"` on darwin) so version output and startup logs do not claim a Wayland backend |

Number 8 is the shape of this whole category: nothing crashes, nothing is
caught by a test, and a published table is wrong by three orders of magnitude.

> [!WARNING]
> Packaging carries the same pattern.
> [`../../scripts/sherpa-libs.sh`](../../scripts/sherpa-libs.sh) hardcodes the
> module `sherpa-onnx-go-linux/v2`, the triple `x86_64-unknown-linux-gnu` and
> the `.so` suffix. [`../../scripts/fix-rpath.sh`](../../scripts/fix-rpath.sh)
> uses `patchelf` to rewrite ELF `RUNPATH` to `$ORIGIN:$ORIGIN/../lib` (matching
> [`../../.goreleaser.yaml`](../../.goreleaser.yaml)); Mach-O wants
> `@loader_path` and `install_name_tool` — and `sherpa-onnx-go-macos/v2`
> (`build_darwin_arm64.go`) bakes `-Wl,-rpath,${SRCDIR}/lib/aarch64-apple-darwin`,
> the **module cache path on the build machine**, into every binary until it is
> rewritten. The `brews:` block installs `wtype` and `wl-clipboard` as
> dependencies and prints a caveat naming sway. None of that is behind a seam
> either.

---

## 3. Three macOS facts that reshape the product

### 3.1 TCC keys permission to a signature, and a bare binary is barely addressable

**TCC** — Apple's Transparency, Consent and Control subsystem, the database and
daemon that gates microphone, Accessibility, Input Monitoring and similar.
Field-standard Apple terminology; the mechanism is described in
[HackTricks' macOS TCC reference](https://hacktricks.wiki/en/macos-hardening/macos-security-and-privilege-escalation/macos-security-protections/macos-tcc/index.html).

**"Accessibility" is three services wearing one name**, and mavor needs the
narrowest of them. Apple's Developer Technical Support says so directly: posting
events "uses its own privilege… while this privilege shows up in the UI as
System Settings > Privacy & Security > Accessibility, it doesn't give you
complete accessibility access. It's just limited to posting events", and
`tccutil` carries separate `Accessibility`, `ListenEvent` and `PostEvent`
services ([Apple Developer Forums](https://developer.apple.com/forums/thread/789896),
and the [service-name list](https://developer.apple.com/forums/thread/679303)).

| What mavor would do | TCC service | Where the user grants it |
| :--- | :--- | :--- |
| type the transcript (`CGEventPost`) | `PostEvent` | Accessibility — a post-only grant |
| tap keys for a hotkey (`CGEventTap`) | `ListenEvent` | Input Monitoring |
| read the accessibility tree (`AXUIElement*`) | `Accessibility` | Accessibility |

mavor needs the first row. It needs the second **only if** it owns the hotkey
via an event tap ([§3.3](#33-there-is-no-compositor-config-file-the-keybind-moves-inside)),
and it needs the third never. That is worth knowing before writing a `doctor`
check that asks for more than the product uses.

**The microphone is a fourth grant and the strictest of them.**
`NSMicrophoneUsageDescription` is not advisory — Apple says a capture API used
without a reachable usage description means "the system terminates your app"
([requesting authorization to capture
media](https://developer.apple.com/documentation/avfoundation/requesting-authorization-to-capture-and-save-media),
[on macOS](https://developer.apple.com/documentation/bundleresources/requesting-authorization-for-media-capture-on-macos)).
And unlike Accessibility, the Microphone pane has **no "+" button**: an
application appears there only after it has asked, so a program that cannot ask
cannot be granted, and even device management "can't be given in a profile; it
can only be denied"
([Apple's TCC profile schema](https://github.com/apple/device-management/blob/release/mdm/profiles/com.apple.TCC.configuration-profile-policy.yaml)).
There is no manual repair for a microphone grant that never happened.

Three properties of TCC then hurt, in order:

**A grant is attached to an identity, and a bare binary's identity is its
path.** TCC rows carry a `client_type`: `0` for a bundle identifier, `1` for a
file path. A CLI binary gets `1`. On **macOS 26.1**, a path-identified client
that requests Accessibility creates the database row *and does not appear in
System Settings → Privacy & Security → Accessibility*, so the user has no
supported way to approve it; the reported workaround is a third-party `tccutil`
with SIP filesystem protections disabled
([yabai #2688](https://github.com/koekeishiya/yabai/issues/2688) — yabai is the
closest possible analogue: a CLI daemon whose whole function needs
Accessibility). This is the single fact that decides
[P2](#1-the-verdict).

**The grant does not even belong to the process that asked for it.** TCC
attributes a request to the *responsible process*: Apple's stated goal is that
when a helper triggers a prompt, "the app's name and usage description appear in
the alert" and "the user's decision is recorded for the whole app, not that
specific helper tool" ([Apple Developer
Forums](https://developer.apple.com/forums/thread/678819)). For a binary
launched from a terminal, the responsible process is **the terminal** — which is
why CLI tools using these APIs instruct the user to grant Accessibility to
Terminal.app or iTerm rather than to the tool
([`axcli`](https://github.com/andelf/axcli)), and why a Developer ID-signed CLI
with an embedded `Info.plist` can still get `false` from `AXIsProcessTrusted`
when run from a shell ([Apple Developer
Forums](https://developer.apple.com/forums/thread/750905)).

**launchd makes it worse, not better.** A binary started from a LaunchAgent is
seen as bundle-id-less, and reports of daemons denied protected access despite
an approved prompt are long-standing ([Apple Developer Forums: full disk access
from a launchd daemon](https://developer.apple.com/forums/thread/661178), [how
TCC relies on the bundle ID](https://developer.apple.com/forums/thread/698337),
and a practitioner write-up at [TCC launchd
woes](https://nunn.au/2023/11/28/tcc-launchd-woes)); the documented remedy is an
`AssociatedBundleIdentifiers` key pointing the daemon at a bundle. So
[§2.3](#23-below-the-seam-nine-linux-assumptions-with-no-interface-in-front-of-them)
item 1 is not "swap systemd for launchd" — it is "decide whether the daemon is
launched by launchd at all, or by the `.app` as a login item."

**A grant does not survive an identity change.** TCC stores the client's
*designated requirement* beside the grant. For a Developer ID signature that
requirement is built from the identifier and the certificate and is stable
across rebuilds; for an ad-hoc signature there is no team identifier, so it
degrades to the exact code-directory hash, which changes whenever the code does
([Eclectic Light: code signing and privacy
control](https://eclecticlight.co/2019/01/29/code-signing-for-the-concerned-5-signing-and-privacy-control/)).
Apple states the consequence plainly: "if your code is unsigned, or signed ad
hoc… the system can't tell that version N+1 of your code is the same as version
N, and thus you'll encounter excessive prompts" ([Apple Developer
Forums](https://developer.apple.com/forums/thread/678819)). Practically: an
ad-hoc `just install` re-prompts, and if the prompt is the one System Settings
will not show you
([above](#31-tcc-keys-permission-to-a-signature-and-a-bare-binary-is-barely-addressable)),
"re-prompt" means "stops working."

**The ecosystem has already converged on the answer.** `skhd` — a Homebrew
hotkey daemon, the closest analogue to mavor there is — has years of issues
about repeated Accessibility prompts
([#216](https://github.com/koekeishiya/skhd/issues/216),
[#371](https://github.com/koekeishiya/skhd/issues/371)), and its rewrite ships a
`.app` bundle for exactly this reason: "the bundle's stable identifier means TCC
entries persist across rebuilds and `brew upgrade`"
([`skhd.zig`](https://github.com/jackielii/skhd.zig/blob/main/README.md)).
espanso, a text expander with the same permission needs, has the same thread
([#2402](https://github.com/espanso/espanso/issues/2402)). **Signing is not a
distribution concern on macOS — it is a correctness concern, and it reaches the
maintainer's own iteration loop.**

> [!IMPORTANT]
> The consequence for `just install` is not cosmetic. On Linux, rebuilding and
> copying a binary to `~/.local/bin` changes nothing about whether it works. On
> macOS the developer's own iteration loop runs into the permission model on
> every build unless the local build is signed with a stable identity.

### 3.2 AppKit owns the main thread, and so does the hotkey

`overlay.WL` gives its Wayland connection a dedicated goroutine and turns every
public method into a message to it
([`../reference/how-mavor-works.md`](../reference/how-mavor-works.md#the-overlay-and-why-it-does-not-steal-focus)).
That is a clean design and it is the wrong shape for AppKit, which requires
`NSApplication` and window work on the **process's main thread**, driven by a
run loop that never returns. Carbon's `RegisterEventHotKey`
([§3.3](#33-there-is-no-compositor-config-file-the-keybind-moves-inside))
delivers to the same run loop.

So a macOS overlay does not merely implement `overlay.Overlay`. It claims
`main()`. `runDaemon` currently ends in a blocking `Serve`; on macOS the
blocking thing at the bottom of the process has to be the AppKit run loop, with
the daemon's own loop on a goroutine and the overlay's methods marshalled onto
the main thread. In Go the binding is `runtime.LockOSThread` called from an
`init()` — the documentation states that calling it from an init function is
what "cause[s] the main function to be invoked on that thread"
([`runtime`](https://pkg.go.dev/runtime#LockOSThread)) — and it belongs in the
overlay package rather than in every caller. **The `Overlay` interface cannot
express "and I need your main thread," which is why macOS requires restructuring
the daemon entry point rather than merely implementing the four interfaces
[`../../AGENTS.md`](../../AGENTS.md) lists.**

> [!IMPORTANT]
> **An unbundled executable is not allowed to create windows at all.** Apple
> documents that the default activation policy for "unbundled executables that
> don't have `Info.plist` files" is `.prohibited`, which "may not create windows
> or be activated"
> ([`NSApplication.ActivationPolicy`](https://developer.apple.com/documentation/appkit/nsapplication/activationpolicy-swift.enum/prohibited)).
> The escape is `setActivationPolicy(.accessory)`, corresponding to
> `LSUIElement`
> ([Apple](https://developer.apple.com/documentation/appkit/nsapplication/activationpolicy-swift.enum/accessory)) —
> which a bundle sets declaratively in its `Info.plist`. This is a second,
> independent reason the artifact is a bundle
> ([P2](#1-the-verdict)): inside one, the question does not arise.

### 3.3 There is no compositor config file: the keybind moves inside

Today mavor is driven from outside. [`../quickstart.md`](../quickstart.md)
tells the user to add two lines to their compositor config:

```text
bindsym $mod+grave exec mavor start
bindsym --release $mod+grave exec mavor stop
```

Push-to-talk is *free* on Linux because the compositor separates press from
release and mavor only has to expose two subcommands. macOS has no
user-editable system keybinding file with that expressiveness, and no
per-application hotkey daemon in the base system.

Three APIs can do it, and they are not interchangeable:

| API | Permission | Key-up | Notes |
| :--- | :--- | :--- | :--- |
| Carbon `RegisterEventHotKey` | **reportedly none** | yes — `kEventHotKeyReleased` | narrow scope: the program asks about one combination and never sees other input |
| `NSEvent.addGlobalMonitorForEvents` | **Accessibility** | unconfirmed | Apple documents the key-event requirement outright, and the monitor can only observe, never consume |
| `CGEventTap` | **Input Monitoring** | yes, header-documented | the only one that can swallow the key; `CGEventTapCreate` returns `NULL` when the mask is refused |

Both Carbon event kinds have existed since Mac OS X 10.0, so **push-to-talk is
directly expressible**: register once, handle `kEventHotKeyPressed` and
`kEventHotKeyReleased`, as [`soffes/HotKey`](https://github.com/soffes/HotKey/blob/main/Sources/HotKey/HotKeysController.swift)
does. Projects migrate *to* Carbon specifically to shed the Accessibility
requirement the other two carry
([electrobun #334](https://github.com/blackboardsh/electrobun/issues/334),
[AeroSpace #1012](https://github.com/nikitabobko/AeroSpace/issues/1012),
and Apple's own note that `NSEvent` global monitors need it
[here](https://developer.apple.com/forums/thread/707680)).

> [!WARNING]
> **"Permission-free" is a community claim, not an Apple statement**, and it is
> the load-bearing reason to prefer Carbon. Apple documents the requirement for
> the two competing APIs and says nothing either way about this one — which is
> suggestive and is not evidence. Test it before the plan depends on it
> ([§13](#13-what-i-could-not-confirm)).

The costs are real and should be stated before someone is surprised by them:

- **The obvious Go library will not help.**
  [`golang.design/x/hotkey`](https://github.com/golang-design/hotkey/blob/main/hotkey_darwin.m)
  moved its darwin backend off Carbon onto a `CGEventTap`, gates registration on
  `AXIsProcessTrusted`, and returns an error telling the user to grant the
  permission. Its own comment records a trap worth keeping either way:
  `CGEventTapCreate` can return a **non-NULL but inert** tap. Taking the
  permission-free path means writing the Carbon cgo shim by hand.
- **It is a new configuration surface.** `config.toml` grows a hotkey key,
  needing a parser, a validation error, and a `doctor` check for a combination
  already claimed — `RegisterEventHotKey` returns `eventHotKeyExistsErr` when
  another application holds it exclusively.
- **It is Carbon**, deprecated for over a decade and still the API every
  shipping Mac app uses for this. It does not support modifier-only chords, so
  a "hold Fn" or "hold right-Option" push-to-talk — a common dictation idiom —
  is not reachable this way, and it only fires when the frontmost application
  does not consume the event.
- **It needs the main thread** ([§3.2](#32-appkit-owns-the-main-thread-and-so-does-the-hotkey)).

The alternative is to keep mavor out of the hotkey business and tell users to
bind `mavor start`/`mavor stop` in a tool they already run — Karabiner-Elements,
Hammerspoon, `skhd`, Raycast. That preserves the Linux architecture exactly,
costs zero code, and pushes an Accessibility-class permission onto a
third-party app the user chose. It is [OQ-MAC3](#OQ-MAC3).

---

## 4. The proposed shape

```mermaid
flowchart TD
    subgraph app["mavor.app (signed, notarized)"]
        main["main thread: NSApplication run loop"]
        hk["RegisterEventHotKey (press / release)"]
        panel["overlay.Panel — non-activating NSPanel"]
        main --- hk
        main --- panel
    end
    subgraph daemon["daemon goroutine (unchanged)"]
        fsm["state.Machine"]
        ipc["ipc.Server on a Unix socket"]
    end
    hk -->|"start / stop"| fsm
    ipc -->|"start / stop / toggle / status"| fsm
    fsm --> rec["audio.Recorder — CoreAudio capture"]
    fsm --> stt["speech.Transcriber — whisper.cpp (Metal) + sherpa-onnx (cgo)"]
    fsm --> disp["output.Dispatcher — CGEventPost + NSPasteboard"]
    fsm -->|"marshalled to main"| panel
    cli["mavor CLI inside the bundle"] -->|"Unix socket"| ipc
```

Four claims that diagram makes, each of which is a decision:

**The `.app` is the artifact; the CLI lives inside it.** `mavor.app/Contents/
MacOS/mavor` is one binary with the same subcommands it has today. `mavor
daemon` brings up AppKit; every other subcommand is an IPC client and never
touches AppKit. A Homebrew formula or the user symlinks the inner binary onto
`PATH` so `mavor status` still works from a terminal. The bundle exists for the
`Info.plist` and the signature, not because mavor grows a GUI.

**The daemon keeps its architecture; only who blocks changes.** `state.Machine`,
`ipc.Server`, the recorder/transcriber/dispatcher wiring and the whole event
loop are unchanged and stay on a goroutine. The main thread runs AppKit and
does nothing else.

**Hotkey and IPC are two producers of the same events.** A hotkey press
produces exactly the request `mavor start` produces. There is no second path
through the state machine — see the one-writer rule in
[§5.4](#54-ordering-and-one-writer).

**The overlay is a window, not a layer.** A borderless, non-activating
`NSPanel` above the menu bar, ignoring mouse events, joining all Spaces, staying
stationary and marked full-screen-auxiliary, ordered in with
`orderFrontRegardless()` and never `makeKeyAndOrderFront`, is the direct
analogue of the layer-shell surface that "requests no exclusive zone and asks
for no keyboard interactivity"
([`../reference/how-mavor-works.md`](../reference/how-mavor-works.md#the-overlay-and-why-it-does-not-steal-focus)).
`paint.Render` supplies the pixels unchanged — blitted into a bitmap context and
set as a layer's contents, so there is no custom `NSView` and no `drawRect:` to
implement.

Two defaults will silently break it, and both are Apple-documented:

- **`hidesOnDeactivate` defaults to `true` on `NSPanel`** and `false` on
  `NSWindow` ([Apple](https://developer.apple.com/documentation/appkit/nswindow/hidesondeactivate)).
  Left alone, the HUD disappears exactly when it is needed — whenever mavor is
  not the frontmost application, which is always.
- **Raising the window level opts the panel into `transient` collection
  behavior**, which hides it from Mission Control. `stationary` undoes that.

Neither produces an error. Both produce a HUD that is missing some of the time,
which reads as flakiness rather than as a wrong constant.

### 4.1 Pure decision vs. effectful shell, and what moves out from below the seams

Every macOS-specific state decision is kept **pure and unit-testable on Linux**
so the effectful macOS shells stay thin and mechanical:

- **Pure decision functions** (no AppKit, CoreAudio, or TCC calls): platform
  path resolution (defaulting to `~/Library/...` while honoring explicitly set
  `XDG_*` variables; [OQ-MAC6](#decision-ledger)), platform-aware output config
  defaults and validation (`output.clipboard_backend`, `output.paste_chord`),
  Apple Silicon performance-core thread clamping, permission-state transition
  and diagnostic-message mapping (`granted` / `denied` / `unknown` -> action +
  System Settings pane), minimum-OS version comparison, and `Maxrss` unit
  normalization.
- **Effectful shells** (darwin-tagged only): the AppKit main-thread host
  (`NSApplication`, `NSPanel`, optional Carbon hotkey), CoreAudio capture +
  16 kHz resampler, `CGEventPost`/`NSPasteboard` output dispatcher, and
  `CGPreflightPostEventAccess` / `AVCaptureDevice.authorizationStatus` probes.

Below-the-seam items that become platform-selected functions (behavior specified
in [§5](#5-behavior-the-implementation-must-get-right)):

- **Paths.** One place decides config, cache, state, and runtime directories
  per platform (and `history`, `FailedRecordingsDir()` in
  [`internal/config/scratch.go#L39`](../../internal/config/scratch.go#L39),
  `mavor paths --json`, `mavor logs`, and `mavor gc` all read from it rather
  than duplicating `~/.local/state` fallbacks). macOS defaults:
  `~/Library/Application Support/mavor` for config and state (including
  `history.jsonl` and `failed-recordings/`), `~/Library/Caches/mavor/models`
  for models and `~/Library/Caches/mavor-bench` for benchmark caches,
  `~/Library/Logs/mavor/daemon.log` for the log, `$TMPDIR/mavor.sock` for the
  socket; any explicitly set `XDG_*` variable still wins ([OQ-MAC6](#decision-ledger)).
- **Physical cores.** `sysctl hw.perflevel0.physicalcpu` on macOS
  ([§6.4](#64-the-thread-default-is-wrong-on-apple-silicon-not-merely-unportable)).
- **Service management.** Login item vs. launchd — see [OQ-MAC5](#OQ-MAC5).
  Under a Login Item, `restartOnUpgrade()` stays off (no supervisor would
  restart an `exitUpgraded` exit); under a LaunchAgent, the plist must set
  `MAVOR_RESTART_ON_UPGRADE=1` alongside `KeepAlive` if auto-restart on binary
  replacement is wanted, because `launchd` does not set `INVOCATION_ID`.
- **Logs.** `mavor logs` reads the daemon log file on macOS. `log show` is a
  nice-to-have and not part of the first build.
- **Ducking.** Local `[ducking]` gets `NoopDucker` and warns when enabled in
  config rather than silently doing nothing; network `[ducking.osc]`
  (`OSCDucker`) works unchanged over UDP.
- **`doctor` and `setup`.** A macOS check list dominated by permissions
  ([§5.1](#51-permission-states-and-the-failure-path-for-each)); `mavor setup`
  skips Linux distro package installation and `systemctl`, prompts for
  Microphone and `PostEvent` grants, pulls configured models, and prints macOS
  launch/hotkey steps instead of sway instructions.
- **GPU probe.** `otool -L` plus a `metal` marker, or — better — lean entirely
  on the `load_backend:` lines whisper.cpp prints at startup, which
  [`cmd/mavor/gpu.go`](../../cmd/mavor/gpu.go) already calls "the authoritative
  signal" and which is platform-free.
- **Benchmark harness.** `Maxrss` unit conversion by platform, in-process
  peak-memory/VRAM reporting (native macOS reader or explicit absence rather
  than silent zero from `/proc`), and machine facts from `sysctl` instead of
  `/proc`.
- **Build identity.** `defaultBuildTags()` in
  [`cmd/mavor/build_tags.go#L6-L8`](../../cmd/mavor/build_tags.go#L6-L8) selects
  `"appkit,cgo"` on darwin so `mavor --version` and daemon startup logs report
  the actual backend.

---

## 5. Behavior the implementation must get right

### 5.1 Permission states, and the failure path for each

Three grants matter, and they fail differently. mavor holds a **permission
state** for each — `granted`, `denied`, or `unknown` — refreshed at daemon
start and re-checked at the point of use.

| Grant | Needed for | Checked with | On denial |
| :--- | :--- | :--- | :--- |
| Microphone | any recording at all | `AVCaptureDevice.authorizationStatus` before capture, **and** a non-silence check after it | **Fatal to a dictation cycle.** The FSM goes to `Error`, the overlay shows the error pill, the log names the grant and the System Settings pane, and the daemon keeps running. Do not retry the capture; a denied grant does not become granted by trying again |
| Accessibility (`PostEvent`) | `CGEventPost` delivery (`Cmd-V` in `paste-*` modes, or Unicode keystrokes in `type-*` modes; not needed for `copy-only`) | `CGPreflightPostEventAccess()` before emitting; `CGRequestPostEventAccess()` to ask | **Degrade, do not fail.** Skip `CGEventPost`, leave the transcript on `NSPasteboard` (do not restore or clear it in `paste-restore-previous`/`paste-clear`, and still write it in `type-*` as the recovery floor), still write history, and tell the user once per daemon lifetime rather than once per utterance |
| Hotkey registration | push-to-talk, if mavor owns the hotkey | `RegisterEventHotKey`'s own status | **Degrade.** Log which combination was refused; IPC (`mavor start`) still drives everything. Never exit |

Six rules follow, and each exists because the obvious implementation gets it
wrong:

1. **Pre-flight, do not discover.** `CGEventPost` is declared to return
   **`void`** — there is no error channel, and without the grant it simply
   produces no keystrokes, which is exactly the failure `mavor history` exists
   to recover from (the same silent failure
   [pynput reports](https://github.com/moses-palmer/pynput/issues/389); the
   WindowServer-side gate is described by
   [Objective-See](https://objective-see.org/blog/blog_0x36.html)). Call
   [`CGPreflightPostEventAccess()`](https://developer.apple.com/documentation/coregraphics/cgpreflightposteventaccess())
   *before* emitting — the post-specific check, macOS 10.15 and later — and
   treat `false` as "typing is unavailable". `AXIsProcessTrusted` is the coarser
   fallback and asks for more than mavor uses.
2. **A revoked grant is a mid-session event, not a startup condition.** The
   user can revoke Accessibility or the microphone in System Settings while the
   daemon runs. Every emission re-checks; a state change from `granted` to
   `denied` logs once at `WARN` and degrades from that point on.
3. **The clipboard is the floor.** `output.Wayland` runs typing and optional
   copying independently and joins errors
   ([`internal/output/output.go`](../../internal/output/output.go)), and
   `paste-*` / `copy-only` modes always write the clipboard. On macOS
   `NSPasteboard` has no permission gate at all, so it is the one thing that
   always works: when `PostEvent` is denied, skip `CGEventPost` and leave the
   transcript on `NSPasteboard` (never restoring or clearing it) so the user
   can paste manually instead of losing the utterance.
4. **Never prompt during a dictation.** The system permission dialog steals
   focus, which destroys the text destination mavor was about to type into. All
   prompting happens in `mavor setup` and `mavor doctor`, never inside a
   recording cycle.
5. **A rebuilt binary is indistinguishable from a new program.** After a local
   rebuild with a changed signature, treat `unknown` as `denied` for the
   purpose of user messaging — say "the grant is gone because the binary
   changed", not "permission denied", because the two need different actions.

6. **A denied microphone can look exactly like a quiet room.** Which failure
   you get depends on which capture API you picked, and this is the strongest
   argument for treating the choice as a design decision rather than an
   implementation detail. On the AVFoundation path a missing usage description
   **terminates the process**
   ([§3.1](#31-tcc-keys-permission-to-a-signature-and-a-bare-binary-is-barely-addressable)).
   On the Core Audio path — the direct `parec` analogue, and what the Go
   bindings use — denial is silent: Apple states that until permission is
   granted "the system only vends black video frames and **silent audio
   samples**"
   ([`requestAccess`](https://developer.apple.com/documentation/avfoundation/avcapturedevice/requestaccess(for:completionhandler:))),
   and that a denied app's "audio recordings contain only silence"
   ([`authorizationStatus`](https://developer.apple.com/documentation/avfoundation/avcapturedevice/authorizationstatus(for:))).
   **So: check the authorization status before capturing, and check the samples
   after.** A capture whose peak amplitude is exactly zero for its whole
   duration is reported as a permission problem, not transcribed as silence.
   Without that check mavor would record, transcribe nothing, emit nothing, and
   log no error — a failure with no symptom at all.

> [!WARNING]
> **Synthesizing arbitrary Unicode is not guaranteed to work, by Apple's own
> documentation.** `CGEventKeyboardSetUnicodeString` overrides the string a
> keyboard event carries, and its header says outright that "application
> frameworks may ignore the Unicode string in a keyboard event and do their own
> translation based on the virtual keycode and perceived event state." Apple's
> DTS names the two strategies real macro tools use: per-character event
> synthesis, which "runs into edge cases like this emoji problem", and setting
> the clipboard then synthesizing Cmd-V, which is more reliable for complex text
> and clobbers the clipboard ([Apple Developer
> Forums](https://developer.apple.com/forums/thread/706245)).
>
> mavor is unusually well placed here, because its shipped default output mode
> is already paste-based (`paste-leave-transcript`, [`output-modes.md`](output-modes.md))
> and `copy-only` writes the clipboard without posting key events. The
> `NSPasteboard`-plus-`Cmd-V` strategy is therefore aligned with the Linux
> default (`paste-leave-transcript`, `paste-restore-previous`, `paste-clear`),
> while per-character Unicode injection covers `type-only` and
> `type-leave-transcript` — subject to verifying whether modifier-bearing posts
> land reliably on current macOS ([§13](#13-what-i-could-not-confirm)).

### 5.2 Degenerate cases, and what each one does

- **No microphone at all** (no built-in, none connected): the recorder's
  `Start` fails; identical handling to a denied grant, different message.
- **Microphone disappears mid-recording** (Bluetooth headset drops): surface the
  failure immediately via `ExitWatcher.UnexpectedExit()`
  ([`internal/audio/audio.go#L47`](../../internal/audio/audio.go#L47)), stop the
  capture, transcribe what was captured if it exceeds the minimum utterance
  length, otherwise discard and return to `Idle`. Never hang waiting for a
  device.
- **Empty or whitespace-only transcript**: `CleanText(text) == ""` is a no-op —
  never touch `NSPasteboard` or post `CGEventPost` (matching
  [`internal/output/paste.go#L193-L196`](../../internal/output/paste.go#L193-L196)).
- **Stacked dictations or external copy during paste settlement**: macOS has
  only `NSPasteboard.general` (no `PRIMARY` selection) and exposes an atomic
  `changeCount`. In `paste-restore-previous` and `paste-clear`, wait the
  `350 ms` settlement window after posting `Cmd-V`, then re-check `changeCount`;
  if it advanced since mavor's write, another app or a newer dictation took over
  the clipboard — skip restore/clear so the newer content wins (matching
  [`output-modes.md`](output-modes.md)).
- **Non-text or concealed pasteboard content in `paste-restore-previous`**:
  snapshot plain-text (`NSPasteboardTypeString`) before writing; if the prior
  pasteboard has no string representation (e.g., an image) or carries
  `org.nspasteboard.ConcealedType` / `org.nspasteboard.TransientType`, skip
  restoration and log at `WARN` rather than overwriting it with empty text.
- **Linux `config.toml` copied onto macOS (existing state)**: an unset
  `output.paste_chord` defaults to `cmd+v`, while an explicit Linux-only chord
  such as `shift+insert` fails config validation with an actionable error naming
  `cmd+v` (Mac keyboards lack a standard `Insert` `CGKeyCode`, and
  `ParsePasteChord` in [`internal/config/chord.go#L11-L48`](../../internal/config/chord.go#L11-L48)
  must be extended to recognize `cmd`/`command` as a modifier rather than
  rejecting `"cmd+v"` as multiple keys). Likewise, an unset
  `output.clipboard_backend` defaults to `pasteboard` on macOS, while an
  explicit Linux-only value (`wayland` or `x11`, which `mavor config init`
  writes on Linux) fails config validation with an actionable error naming
  `pasteboard` (or omitting the key); `output.copy_command` remains an optional
  paste-mode helper override and is ignored by `copy-only`. Optional
  `[[output.rules]]` entries
  ([`internal/config/config.go#L188-L193`](../../internal/config/config.go#L188-L193),
  backed by Linux Sway IPC in
  [`internal/output/inspector_sway.go`](../../internal/output/inspector_sway.go)
  and [`internal/output/routing.go`](../../internal/output/routing.go)) are
  Linux compositor-IPC routing rules and are out of scope for the first macOS
  port: a non-empty `[[output.rules]]` list on darwin fails config validation
  with an actionable error stating that `[[output.rules]]` is not supported on
  macOS, rather than silently matching nothing. An explicit `paths.socket` or
  `XDG_RUNTIME_DIR` whose resolved socket path exceeds Darwin's 103-byte
  `sockaddr_un.sun_path` limit (104 bytes minus NUL) fails fast at
  validation/startup rather than with an opaque `bind` error.
- **Intel vs Apple Silicon.** Both are buildable, and cgo cannot cross-compile,
  so both need a native build. See [OQ-MAC4](#OQ-MAC4).
- **macOS older than the floor.** The vendored Apple Silicon dylibs declare
  macOS 11.0 ([§6.2](#62-the-vendored-onnx-runtime-now-declares-macos-110-on-apple-silicon)).
  `mavor doctor` states the floor and `mavor daemon` refuses to start below it
  with that version in the message, rather than failing later in `dyld`.
- **No window server** (SSH session, `launchd` daemon context): the `NSPanel`
  cannot be created. The overlay falls back to `Noop` exactly as it does when a
  compositor has no layer-shell
  ([`internal/overlay/factory.go`](../../internal/overlay/factory.go)); this is
  never fatal, because dictation works fine with no indicator.
- **Full-screen application in the foreground.** The panel must still be
  visible over it, which is a `collectionBehavior` choice; a panel that
  disappears over full-screen apps is a bug, not a limitation.
- **Hotkey combination already registered** by another app: registration fails,
  logged by name, IPC still works.
- **Two Macs, one home directory** (network home): out of scope, and the socket
  path lives in `$TMPDIR` rather than the home directory partly for this
  reason.

### 5.3 Defaults, with units

| Knob | Default | Unit / notes |
| :--- | :--- | :--- |
| `output.mode` | `paste-leave-transcript` | same six modes as Linux ([`output-modes.md`](output-modes.md)); `copy-only` needs no `PostEvent` grant |
| `output.clipboard_backend` | `pasteboard` on macOS | replaces Linux's `wayland` default ([`internal/config/config.go#L527`](../../internal/config/config.go#L527)); accepts `""` or `pasteboard` for all six modes, rejects Linux-only `wayland`/`x11` |
| `output.paste_chord` | `cmd+v` on macOS | replaces Linux's `shift+insert` default ([`internal/config/config.go#L53`](../../internal/config/config.go#L53)); requires extending `ParsePasteChord` ([`internal/config/chord.go#L11-L48`](../../internal/config/chord.go#L11-L48)) to recognize `cmd`/`command` |
| paste settlement window | `350 ms` | wait after `Cmd-V` before `paste-restore-previous` / `paste-clear` (matches Linux `LeaseDuration` at [`internal/output/paste.go#L180`](../../internal/output/paste.go#L180)), gated by `NSPasteboard.changeCount` |
| `Emit` deadline | `3 s` paste/copy; length-proportional capped at `60 s` for `type-*` | check `ctx.Err()` before posting so a stalled pasteboard or event post cannot wedge the FSM in `Transcribing` |
| `advanced.threads` | `sysctl hw.perflevel0.physicalcpu`, clamped to ≥ 1 | threads; **performance cores only**, not `runtime.NumCPU()` ([§6.4](#64-the-thread-default-is-wrong-on-apple-silicon-not-merely-unportable)) |
| hotkey | unset — no hotkey is registered unless configured | the Linux default is also "no keybind until you write one" |
| local `[ducking] enabled` | `false`, and forced `false` on macOS with a warning when set | boolean (`[ducking.osc]` remains available over UDP) |
| socket path | `$TMPDIR/mavor.sock`, directory mode `0700` | `$TMPDIR` is per-user on macOS |
| permission re-check | on every emission, and at daemon start | not a timer; see [§5.1](#51-permission-states-and-the-failure-path-for-each) rule 2 |
| macOS floor | 11.0 on Apple Silicon (10.15 on Intel if built), stated by `doctor` and enforced at daemon start | guarded by a dylib `LC_BUILD_VERSION` test ([§6.2](#62-the-vendored-onnx-runtime-now-declares-macos-110-on-apple-silicon), [OQ-MAC1](#decision-ledger)) |

### 5.4 Ordering and one writer

- **The FSM stays the only writer of dictation state.** Hotkey events and IPC
  requests are two producers feeding one consumer; they do not get their own
  paths. A hotkey press arriving while a transcription is in flight is
  serialized by the same machinery that serializes a second `mavor start`
  today.
- **The main thread is the only writer of the panel.** The overlay's public
  methods stay callable from any goroutine and marshal onto the main thread,
  which is the same contract `overlay.WL` offers via its channel today.
- **The permission state has one writer**, the daemon goroutine, and is
  published for `doctor` and `status` to read.
- **Key release without a matching press is dropped**, not treated as a stop.
  This actually happens: the hotkey is registered while the key is already
  down, or a modifier is released first.

### 5.5 Forbidden

- **The overlay must never take focus.** This is the product's central
  invariant, not a polish item — a HUD that activates is a HUD that eats the
  dictation.
- **`mavor daemon` must never block on a permission prompt.**
- **Never write the input device's sample rate**
  ([§5.7](#57-audio-capture-is-not-a-like-for-like-swap)). It is writable, and
  it reconfigures audio for every application on the machine.
- **Never transcribe a capture that is uniformly silent.** That is a permission
  report, not a transcript ([§5.1](#51-permission-states-and-the-failure-path-for-each) rule 6).
- **Nothing outside `~/Library/…` and `$TMPDIR` is written**, and no
  transcript ever leaves the machine — the outbound-request rule in
  [`../../AGENTS.md`](../../AGENTS.md) is unchanged by this port.
- **No `sudo`.** Neither `mavor setup` nor `mavor doctor --fix` installs
  anything with elevated privileges on macOS; they print what to run.
- **`tccutil`, SIP-disabling workarounds and TCC database edits are never
  suggested by mavor**, in code or in documentation. They are how the yabai
  thread works around
  [§3.1](#31-tcc-keys-permission-to-a-signature-and-a-bare-binary-is-barely-addressable);
  they are not something a dictation tool asks its users to do.

### 5.6 What done looks like

Observable, on a Mac, by a human:

1. A user installs mavor, opens it, is prompted once for the microphone and
   once for Accessibility, and grants both from System Settings without editing
   a database or disabling SIP.
2. Holding the configured hotkey shows the pill with a live waveform over
   whatever application is focused; the focused application does not lose
   focus, and its text cursor does not move.
3. Releasing pastes the transcript into that application and leaves the same
   text on the clipboard (under the default `paste-leave-transcript` mode).
4. Denying Accessibility and repeating step 2 still leaves the transcript on
   the clipboard and in `mavor history`, and says once in the log why nothing
   was typed.
5. `mavor doctor` on a Mac with no grants names all three, names the System
   Settings pane for each, and exits non-zero (when `output.mode = "copy-only"`
   and Microphone is granted, a missing `PostEvent` grant is reported as
   informational/not-required and does not fail `doctor`).
6. Quitting and relaunching does not re-prompt. Installing an update signed
   with the same identity does not re-prompt.
7. `mavor status` from a terminal answers, with the daemon running from the
   `.app`, and `mavor paths --json` reports `~/Library/...` and
   `$TMPDIR/mavor.sock` (or honors explicitly set `XDG_*` overrides).

### 5.7 Audio capture is not a like-for-like swap

`parec` is asked for 16 kHz mono s16le and delivers it
([`internal/audio/audio.go#L57-L66`](../../internal/audio/audio.go#L57-L66)). **macOS
will not do that.** Apple's own technote says the converter behind the HAL
handles "ANY variant of the PCM formats… consequently, the device's sample rate
should match the desired sample rate. If sample rate conversion is needed, it
can be accomplished by buffering the input and converting the data on a separate
thread" ([TN2091](https://developer.apple.com/library/archive/technotes/tn2091/_index.html)),
and `AVAudioInputNode` "doesn't support format conversion" when rendering from a
device
([Apple](https://developer.apple.com/documentation/avfaudio/avaudioinputnode)).
Format and channel count are negotiable; **sample rate is not**.

Two consequences the implementer must not discover on their own:

- **Resampling is part of the recorder's job**, at whatever rate the default
  input device runs (48 kHz on most Macs), down to the 16 kHz every model in the
  catalog expects. Anti-aliasing matters — a naive decimation from 48 kHz feeds
  the model aliased noise and degrades transcription in a way that looks like a
  bad model rather than a bad resampler.
- **Never set the device's sample rate.** `kAudioDevicePropertyNominalSampleRate`
  is writable and it changes the rate **for every application on the machine**,
  not just this one. That is a forbidden behavior in the sense of
  [§5.5](#55-forbidden): a dictation tool must not reconfigure the user's audio
  hardware.
- **Implement `ChunkReader` and `ExitWatcher`, not only `Recorder`.** Live
  preview (`preview.enabled`) and live-final incremental transcription
  (`advanced.final_mode = "auto"`, the catalog default) read resampled 16 kHz
  mono s16le PCM chunks via `audio.ChunkReader`
  ([`internal/audio/audio.go#L39`](../../internal/audio/audio.go#L39)) while
  capture is running, and mid-capture device loss surfaces immediately through
  `audio.ExitWatcher`
  ([`internal/audio/audio.go#L47`](../../internal/audio/audio.go#L47)).
  Implementing only `Start`/`Stop`/`Level` silently breaks live preview and
  incremental finalization.

The mechanism is the implementer's, and the two shapes have different costs.
**In-process** (a cgo binding such as `malgo`, which vendors its C and needs no
Homebrew package) keeps everything in one process and resamples for you.
**Subprocess** — `ffmpeg -f avfoundation -i ":0" -ac 1 -ar 16000` — is the true
`parec` analogue and slots directly into the existing injection point at
[`internal/audio/audio.go#L57`](../../internal/audio/audio.go#L57), making the
change the same shape as swapping `parec`'s arguments; the price is a large
GPL-licensed runtime dependency and unmeasured buffering latency. My leaning is
in-process, because cgo is already the status quo
([`configuration-surface.md`](configuration-surface.md#4-the-build-is-cgo-always))
and a dictation daemon should not depend on ffmpeg being installed — but the
seam is genuinely wide enough for either, and this is one of the few places
where I am happy to delegate.

> [!NOTE]
> `ebitengine/oto` is not a candidate whatever the shape: it is a playback
> library with no input API at all. Naming it here so nobody spends an afternoon
> looking.

---

## 6. Inference on Apple hardware

### 6.1 whisper.cpp gets Metal for free; Core ML is opt-in and costs a step

`WHISPER_METAL` no longer exists — whisper.cpp maps it to a deprecation warning
pointing at ggml's `GGML_METAL`, and ggml sets `GGML_METAL_DEFAULT ON` for any
Apple target, with shader embedding on whenever Metal is
([whisper.cpp `CMakeLists.txt`](https://github.com/ggml-org/whisper.cpp/blob/master/CMakeLists.txt),
[ggml `CMakeLists.txt`](https://github.com/ggml-org/ggml/blob/master/CMakeLists.txt)).
In the default embedded configuration there is **no `.metallib` to ship** — the
Metal source is compiled at process start from a `__DATA` section — which
removes an entire packaging hazard.

Homebrew's `whisper-cpp` delegates to a `ggml` formula that disables Metal only
on Intel, so Apple Silicon bottles get Metal
([`ggml.rb`](https://github.com/Homebrew/homebrew-core/blob/master/Formula/g/ggml.rb),
[`whisper-cpp.rb`](https://github.com/Homebrew/homebrew-core/blob/master/Formula/w/whisper-cpp.rb)).
**This is the direct opposite of the Linux situation**, where
[`../roadmap.md`](../roadmap.md) records that distro whisper.cpp builds are
CPU-only and a Vulkan build has to be produced by hand. On macOS the packaged
binary is already accelerated.

Core ML is a separate, opt-in encoder path (`-DWHISPER_COREML=1`) needing a
per-model `.mlmodelc` the user generates locally with Python tooling; published
encoder speedups are 1.9–3.4× on an M1 Pro
([whisper.cpp Core ML support](https://github.com/ggml-org/whisper.cpp#core-ml-support),
[PR #566](https://github.com/ggml-org/whisper.cpp/pull/566)). Homebrew does not
build it. **Out of scope for a first port**: it adds a Python toolchain to a
user's setup path and a multi-second first-run compile, to accelerate a stage
Metal already handles.

### 6.2 The vendored ONNX Runtime now declares macOS 11.0 on Apple Silicon

[`../../go.mod`](../../go.mod) pins `sherpa-onnx-go-macos/v2 v2.0.3`; that
module ships prebuilt dylibs for both architectures. Reading the Mach-O
`LC_BUILD_VERSION` load command out of each, in this container, 2026-12-17:

| Library | arch | declared minimum macOS |
| :--- | :--- | ---: |
| `libonnxruntime.dylib` | arm64 | **11.0** |
| `libsherpa-onnx-c-api.dylib` | arm64 | 11.0 |
| `libonnxruntime.dylib` | x86_64 | **10.15** |
| `libsherpa-onnx-c-api.dylib` | x86_64 | 10.15 |

Both arm64 dylibs now target macOS 11.0 (Big Sur, the first Apple Silicon OS),
and mavor's default model (`whisper-base.en`) is already whisper.cpp rather than
sherpa ([`internal/config/config.go#L32`](../../internal/config/config.go#L32)).
macOS therefore keeps the single cgo-always build
([`configuration-surface.md`](configuration-surface.md#4-the-build-is-cgo-always),
[OQ-MAC1](#decision-ledger)) with Mach-O dylib staging (`@loader_path` +
`install_name_tool`). Because an earlier module release (`v1.13.7`) accidentally
shipped an arm64 `libonnxruntime.dylib` with a **26.5** floor from its CI
runner's SDK, a unit test must assert `LC_BUILD_VERSION <= 11.0` on the
vendored dylib so a future bump cannot silently narrow the supported fleet
([§9](#9-risks) R3).

### 6.3 The `provider = "cpu"` hardcode is a Linux fact stated as a universal one

[`internal/speech/sherpa.go#L1155-L1157`](../../internal/speech/sherpa.go#L1155-L1157)
and [`#L1349-L1351`](../../internal/speech/sherpa.go#L1349-L1351) set
`provider := "cpu"` unconditionally, with a comment reading "The ONNX Runtime
vendored by the sherpa-onnx Go binding is a CPU-only build shipping no
execution-provider libraries" —
[`configuration-surface.md`](configuration-surface.md#9-chosen-for-you-threads-gpu-and-the-sherpa-provider)
records the same, verified against `sherpa-onnx-go-linux` on 2026-09-05, and
[`internal/speech/sherpa_test.go#L320`](../../internal/speech/sherpa_test.go#L320)
asserts it with the comment "the vendored ONNX Runtime has no other."

**On macOS that is false.** Re-verified 2026-12-17 against
`sherpa-onnx-go-macos/v2 v2.0.3`: `libonnxruntime.dylib` links
`/System/Library/Frameworks/CoreML.framework` and exports
`OrtSessionOptionsAppendExecutionProvider_CoreML`, and
`libsherpa-onnx-c-api.dylib` imports that symbol, so it was built without
`SHERPA_ONNX_DISABLE_COREML`. sherpa-onnx accepts `provider="coreml"` and takes
that branch on Apple platforms with `ORT_API_VERSION >= 15`
([`provider.cc`](https://github.com/k2-fsa/sherpa-onnx/blob/master/sherpa-onnx/csrc/provider.cc),
[`session.cc`](https://github.com/k2-fsa/sherpa-onnx/blob/master/sherpa-onnx/csrc/session.cc)).

> [!WARNING]
> Available is not the same as faster. The only measurement I found is one user
> reporting CoreML **10% slower than CPU** for an offline model on an M2 Max
> ([sherpa-onnx #2910](https://github.com/k2-fsa/sherpa-onnx/issues/2910), open
> with no maintainer reply). The ORT CoreML EP partitions unsupported operators
> back to the CPU, and the transfers can cost more than the accelerator saves.
> Do not restore a `provider` config key on the strength of the capability
> alone — restore it when a benchmark on Apple hardware says it earns its
> place. Until then the honest macOS value is still `cpu`, for a different
> reason than the Linux one, and the comment and the test both have to say so.

### 6.4 The thread default is wrong on Apple Silicon, not merely unportable

`PhysicalCores` ([`internal/config/config.go#L862`](../../internal/config/config.go#L862))
degrades to `runtime.NumCPU()` when `/sys` is unreadable, so a macOS build
compiles and runs — and produces the wrong number twice over.

On an Intel Mac, `NumCPU` counts hyperthreads, so the default is roughly double
the physical cores the benchmark curve says to use
([`configuration-surface.md`](configuration-surface.md#9-chosen-for-you-threads-gpu-and-the-sherpa-provider)).
On Apple Silicon there is no SMT, so `NumCPU` equals the physical count — but
that count includes **efficiency cores**, and scheduling inference threads onto
them is slower than not having them. macOS publishes the split:
`hw.perflevel0.physicalcpu` is the performance-core count and
`hw.perflevel1.physicalcpu` the efficiency-core count
([Apple Developer Forums](https://developer.apple.com/forums/thread/692671),
[Eclectic Light on sysctl](https://eclecticlight.co/sysctl-information/)).
**`hw.perflevel0.physicalcpu` is the macOS equivalent of counting distinct
`core_id` values, and `hw.physicalcpu` is not.**

---

## 7. Distribution, and what it costs every release

**Signing and notarization stop being optional the moment
[§3.1](#31-tcc-keys-permission-to-a-signature-and-a-bare-binary-is-barely-addressable)
is true.** Notarization requires a Developer ID certificate, which requires
Apple Developer Program membership at **99 USD per membership year**
([enrollment](https://developer.apple.com/programs/enroll/)); notarization is
listed as a paid-membership feature and is not available to free accounts
([membership comparison](https://developer.apple.com/support/compare-memberships/)).

The recurring costs, stated so nobody discovers them later:

| Cost | Cadence | Notes |
| :--- | :--- | :--- |
| Developer Program membership | annual, 99 USD | lapses silently; an expired membership does not revoke shipped software but does stop the next release |
| Notarize + staple | **every release** | a network round trip to Apple in the release pipeline, with its own failure modes and latency |
| A macOS runner | every release | for the **build**: cgo cannot cross-compile, so darwin is native — the same wall [`../../.goreleaser.yaml`](../../.goreleaser.yaml) already documents for linux/arm64. Not for notarization ([below](#7-distribution-and-what-it-costs-every-release)). GitHub's `macos-latest` is arm64 and free on public repositories, so the money cost here is zero and the cost is pipeline complexity |
| Two architectures | every release | Intel and Apple Silicon are separate native builds ([OQ-MAC4](#OQ-MAC4)) |
| Re-prompting on identity change | whenever signing changes | including for the maintainer's own local builds ([§3.1](#31-tcc-keys-permission-to-a-signature-and-a-bare-binary-is-barely-addressable)) |

**A bare binary cannot be notarized the way it is built, and cannot be stapled
at all.** `notarytool submit` accepts only disk images, signed flat installer
packages, and zip archives; and Apple states that "although tickets are created
for standalone binaries, it's not currently possible to staple tickets to them"
([customizing the notarization
workflow](https://developer.apple.com/documentation/security/customizing-the-notarization-workflow)).
An unstapled artifact needs an online Gatekeeper lookup at first launch, so a
user with no network at that moment is blocked. **A bundle inside a signed
installer package can be stapled**, which is the third independent reason the
artifact is not a loose binary. Note also that `altool` was decommissioned on
2023-11-01 — the tool is `notarytool`.

**Notarization does not need a macOS runner.** Apple ships a web Notary API
whose stated purpose is to "avoid a macOS dependency when uploading your app to
the notary service" ([Notary API](https://developer.apple.com/documentation/NotaryAPI)).
`codesign` still does, or a non-Apple reimplementation does the signing off-Mac.
Since the darwin build needs a Mac anyway for cgo, this changes little here —
but it means "notarization forces a macOS runner" is not a reason for anything.

**Homebrew is a partial escape hatch and worth understanding precisely.**
Homebrew quarantines **casks** and not **formulae** — the quarantine code exists
only on the cask path
([`cask/quarantine.rb`](https://github.com/Homebrew/brew/blob/main/Library/Homebrew/cask/quarantine.rb)) —
so a formula-installed binary is never evaluated by Gatekeeper.
But Gatekeeper was never the obstacle — **TCC is**, and TCC wants a stable
signed identity regardless of how the bits arrived. A brew-installed
ad-hoc-signed mavor still lands in
[§3.1](#31-tcc-keys-permission-to-a-signature-and-a-bare-binary-is-barely-addressable)'s
trap; `skhd.zig` ships a bundle explicitly so its grants "persist across
rebuilds and `brew upgrade`"
([README](https://github.com/jackielii/skhd.zig/blob/main/README.md)). So
Homebrew changes the distribution story and not the permission story.

The existing `brews:` block in [`../../.goreleaser.yaml`](../../.goreleaser.yaml)
carries a deliberate comment that casks are macOS-only and mavor is Linux-only.
A macOS port inverts that: a **cask** delivering a signed `.app` is the natural
macOS artifact, and the formula stays for Linux. That route is now
unconditional about signing — Homebrew has ended support for casks that fail
Gatekeeper checks
([Homebrew #20755](https://github.com/Homebrew/brew/issues/20755)), and removed
the `--no-quarantine` flag that used to be the way around it. There is no
half-measure left: ship a notarized cask, or do not ship a cask.

> [!NOTE]
> Gatekeeper's UX moved too. macOS 15 removed the Control-click override, so an
> unsigned artifact now sends the user to System Settings > Privacy & Security
> to allow it ([Apple](https://developer.apple.com/news/?id=saqachfa)). Any
> install instructions mavor writes have to match the macOS the reader is on.

---

## 8. Alternatives considered

**Ship a bare CLI binary and tell users to grant Accessibility to their
terminal.** This is not a workaround so much as what already happens: TCC
attributes the request to the responsible process, which for a shell-launched
binary is the terminal
([§3.1](#31-tcc-keys-permission-to-a-signature-and-a-bare-binary-is-barely-addressable)),
and CLI tools in this space instruct exactly that
([`axcli`](https://github.com/andelf/axcli)). It needs no bundle, no signing and
no membership — and it means every program the user ever runs in that terminal
can synthesize keystrokes, the daemon dies with the terminal window, and the
instructions amount to "please weaken your machine." **Rejected.** It is a
development expedient, not a distribution story; it is fine for the maintainer
during a spike and must not reach a README.

**Do not port the overlay; ship dictation with no HUD.** Cuts the AppKit
main-thread problem entirely: no `NSPanel`, no run loop inversion, `Noop`
overlay. Tempting, and it is genuinely the smallest thing that could work.
**Rejected for the shipped product, accepted as a milestone.** The overlay is
how a user knows mavor is listening, and a dictation tool with no listening
indicator is a different, worse product — but it makes an excellent step 3 in
[§11](#11-what-i-would-build-in-order).

**Use the Accessibility API instead of synthesizing keystrokes.** Two shapes,
both rejected. `AXUIElementPostKeyboardEvent` has been deprecated since macOS
10.9 and takes a `CGCharCode` — an 8-bit character — so it cannot carry
arbitrary Unicode at all
([`AXUIElement.h`](https://github.com/phracker/MacOSX-SDKs/blob/master/MacOSX10.13.sdk/System/Library/Frameworks/ApplicationServices.framework/Versions/A/Frameworks/HIServices.framework/Versions/A/Headers/AXUIElement.h)).
Setting the focused element's text value directly would avoid events entirely,
but needs the *full* `Accessibility` grant rather than the narrow `PostEvent`
one ([§3.1](#31-tcc-keys-permission-to-a-signature-and-a-bare-binary-is-barely-addressable)),
works only where an application implements the accessibility text protocols
properly — excluding most terminals, editors and Electron apps, which is
precisely mavor's audience — and fails silently where it does not.
**Rejected**, and I did not research the second shape far enough to rule it out
on evidence rather than on shape ([§13](#13-what-i-could-not-confirm)).

**Per-character Unicode injection as the macOS default instead of
clipboard-and-paste.** Avoids synthesizing a modifier chord (`Cmd-V`) and never
touches `NSPasteboard`, at the cost of `CGEventKeyboardSetUnicodeString`'s
documented emoji and framework edge cases
([Apple Developer Forums](https://developer.apple.com/forums/thread/706245)) and
diverging from mavor's shipped `paste-leave-transcript` default
([`output-modes.md`](output-modes.md)). **Rejected as the default; retained for
`type-only` and `type-leave-transcript`** — and held as the fallback default
only if the step-1 spike ([§11](#11-what-i-would-build-in-order)) finds that
modifier-bearing `Cmd-V` posts are dropped on current macOS
([§13](#13-what-i-could-not-confirm)).

**Let a third-party hotkey tool drive `mavor start`/`mavor stop`.** Preserves
the Linux architecture exactly and costs nothing.
**Not rejected — it is [OQ-MAC3](#OQ-MAC3)**, and it is the right first
milestone regardless of the eventual answer, because it unblocks everything
else while the hotkey question is open.

**Ship the macOS build without sherpa, whisper.cpp only.** Deletes the Mach-O
dylib staging and `@loader_path` rewriting, at the cost of splitting mavor's
single cgo-always build ([`configuration-surface.md`](configuration-surface.md#4-the-build-is-cgo-always))
and making the sherpa model catalog unreachable on macOS. **Rejected**
([OQ-MAC1](#decision-ledger)): `sherpa-onnx-go-macos/v2 v2.0.3` lowered the
arm64 ORT floor to macOS 11.0, removing the only hard blocker to keeping one
unified build across platforms.

**Wait.** Do none of this, and revisit when someone actually wants to dictate on
a Mac. **This is the null alternative and it is not obviously wrong** — see
[P5](#1-the-verdict). Nothing in this doc expires; the evidence is dated and
re-checkable.

---

## 9. Risks

| Risk | Mitigation |
| :--- | :--- |
| **R1.** Accessibility cannot be granted to the shipped artifact at all on some macOS version, making typing impossible | Prove it before writing anything else: [§11](#11-what-i-would-build-in-order) step 1 is a spike whose only deliverable is a grant that appears in System Settings and a keystroke that lands |
| **R2.** `CGEventPost` fails silently — it returns `void` — so the daemon reports success and types nothing | Pre-flight `CGPreflightPostEventAccess()`; there is no return value to trust ([§5.1](#51-permission-states-and-the-failure-path-for-each) rule 1). The clipboard path is the floor |
| **R3.** The ORT minimum-OS number moves on any module bump, silently narrowing or widening the supported Mac fleet | Assert it in a test that reads `LC_BUILD_VERSION` out of the vendored dylib and fails when it exceeds the declared floor — the check that found it needs no Mac to run |
| **R4.** `Maxrss` and similar unit differences produce plausible, wrong published numbers | Platform-specific conversion with a unit test per platform; the benchmark harness is the one place in the tree whose output is a document people quote |
| **R5.** Notarization breaks a release at the worst time (expired certificate, Apple-side outage, a new hardened-runtime requirement) | Notarize on every tag from the start, never only on the release the user is waiting for |
| **R6.** The AppKit main-thread inversion destabilizes the Linux daemon during refactoring | The inversion lives entirely in `runDaemon`'s platform-selected entry point; `daemon.Daemon` keeps its current signature and its tests, which do not know a main thread exists |
| **R7.** Carbon hotkey registration turns out to need Accessibility after all, or modifier-bearing synthetic events are dropped on current macOS | Both are unverified claims ([§13](#13-what-i-could-not-confirm)) and both are cheap to test. Fold them into the step-one spike, where a bad answer costs a day rather than a milestone |
| **R8.** The macOS port bit-rots because CI only builds Linux | Add a macOS job in [`.github/workflows/ci.yml`](../../.github/workflows/ci.yml) that compiles and runs unit tests from the first commit of the port |
| **R9.** A denied microphone produces silence rather than an error, so mavor transcribes nothing and reports nothing | The non-silence check in [§5.1](#51-permission-states-and-the-failure-path-for-each) rule 6. This is cheap, and it is the only thing standing between the user and a tool that appears to work and does nothing |

---

## 10. Non-goals

- **The Mac App Store.** Sandboxing forbids `CGEventTap` and complicates
  everything in [§3](#3-three-macos-facts-that-reshape-the-product). Direct
  distribution only.
- **A GUI.** The `.app` bundle exists for the `Info.plist` and the signature.
  No preferences window, no dock icon, no menu bar item in the first build.
- **Windows.** `sherpa-onnx-go-windows` is already in
  [`../../go.mod`](../../go.mod) as an indirect dependency; that is not an
  argument, and none of this doc's analysis carries over.
- **iOS.** The sherpa module's build tags say `!ios` and mean it.
- **Per-application audio ducking on macOS.** I could not find a supported API
  for setting another application's volume, and I am not proposing an
  unsupported one. macOS gets `NoopDucker`.
- **Core ML for whisper.cpp** ([§6.1](#61-whispercpp-gets-metal-for-free-core-ml-is-opt-in-and-costs-a-step)).
- **Changing the Linux backend.** Every platform-selected function this port
  introduces keeps the current Linux behavior byte for byte; a refactor that
  changes what Linux does is a different commit with a different justification.
- **Making `mavor setup` or `mavor doctor --fix` install anything with `sudo` on macOS.**

---

## 11. What I would build, in order

**One.** A throwaway spike, in whatever language is fastest, answering the four
questions everything else assumes. Build a minimal signed `.app`; request the
post-event grant; confirm the entry appears in System Settings and can be
granted (R1); post a Unicode string into TextEdit and into a terminal (R2);
register a Carbon hotkey and confirm it fires press *and* release with no
permission prompt; post a Cmd-V chord and confirm it lands (R7); and request the
microphone, confirming the bundle's own name — not the terminal's — appears in
the Microphone pane and that captured samples are not all zero. **If the first
of those does not work cleanly, stop** — everything else in this doc is
predicated on it, and the yabai thread is a live report that it may not.

**Two.** Make the tree compile for darwin. Introduce the platform axis: guard
`internal/wayland` and `internal/output/x11_clipboard.go` (`Pdeathsig`), give
`internal/overlay` a `Noop` on darwin, split the paths and the core count out
from below the seam
([§4.1](#41-pure-decision-vs-effectful-shell-and-what-moves-out-from-below-the-seams)),
create the socket directory, fix the `Maxrss` units. No new behavior on macOS;
no behavior change on Linux. This is the largest commit and the least
interesting one.

**Three.** Audio in, text out, no HUD and no hotkey: a `Recorder` that captures
at the device rate and resamples to 16 kHz
([§5.7](#57-audio-capture-is-not-a-like-for-like-swap)), a
`CGEventPost`+`NSPasteboard` `Dispatcher`, whisper.cpp from Homebrew, driven
entirely by `mavor start`/`mavor stop` over the socket. At the end of this step
mavor dictates on a Mac, badly, from a terminal. It is the first point where
someone can use it.

**Four.** The bundle and the permission surface: `mavor.app`, the `Info.plist`
usage strings, a signed local build, the permission states of
[§5.1](#51-permission-states-and-the-failure-path-for-each), and a macOS
`doctor` that names the three grants and their System Settings panes.

**Five.** The main-thread inversion and the `NSPanel` overlay, reusing
`paint.Render` unchanged. This is where the daemon's entry point grows a
platform-selected shape.

**Six.** The hotkey, whichever way [OQ-MAC3](#OQ-MAC3) lands — toggle first,
then push-to-talk.

**Seven.** Release engineering: a macOS runner, notarization, stapling, a cask.
Last on purpose. Everything before it is usable by the person building it, and
none of it is usable by anyone else.

---

## 12. Open Questions

1. 💬 **OQ-MAC2: Is someone willing to own an Apple Developer Program membership ($99/yr) and per-release notarization?**

   A user downloads mavor on macOS and tries to grant Accessibility so it can type. Without a paid Developer ID signature, TCC degrades the grant to an exact binary hash that breaks on every rebuild, and Homebrew refuses unnotarized casks. Starting the port without a permanent signing owner ships a broken permission loop.

   - **A — Defer macOS until someone owns the membership.** Keep this design parked; write no macOS code until a maintainer commits to the $99/yr membership and release notarization.
   - **B — Commit to Apple Developer Program ownership and start.** Approve the $99/yr membership and notarization pipeline, then run the [§11](#11-what-i-would-build-in-order) step-1 TCC spike.

   <!-- vantage: question id=OQ-MAC2 leaning="A (Defer macOS until someone owns the membership) — without a stable Developer ID signature, TCC defeats the product on every update, so a 'no' here is a 'no' to the port." -->

   _Leaning:_ A (Defer macOS until someone owns the membership) — without a stable Developer ID signature, TCC defeats the product on every update, so a "no" here is a "no" to the port. _(Designer's leaning; owner may overturn.)_

   **Answer:**
   > _(empty — fill in when decided)_

2. 💬 **OQ-MAC3: If macOS proceeds, should mavor own the global hotkey or delegate it?**

   A Mac user installs mavor and wants push-to-talk. On Linux the compositor binds `mavor start`/`mavor stop`, so mavor has zero hotkey code. On macOS, owning a Carbon `RegisterEventHotKey` hotkey adds a new config key, a hand-written cgo shim, and no modifier-only chords, while delegating requires a third-party app like Karabiner, Hammerspoon, `skhd`, or Raycast.

   - **A — Delegate for the first macOS release, add built-in later.** Keep the daemon identical to Linux at first and document third-party bindings; add Carbon hotkeys later if demanded.
   - **B — Build Carbon `RegisterEventHotKey` into the first release.** Ship self-contained push-to-talk out of the box, after verifying in step 1 that Carbon requires no extra permission.

   <!-- vantage: question id=OQ-MAC3 leaning="A (Delegate for the first macOS release, add built-in later) — delegation costs zero code, unblocks earlier milestones, and avoids blocking on unverified Carbon permission behavior." -->

   _Leaning:_ A (Delegate for the first macOS release, add built-in later) — delegation costs zero code, unblocks earlier milestones, and avoids blocking on unverified Carbon permission behavior. _(Designer's leaning; owner may overturn.)_

   **Answer:**
   > _(empty — fill in when decided)_

3. 💬 **OQ-MAC4: If macOS proceeds, should releases target Apple Silicon only or Intel too?**

   Because mavor is cgo-always, each macOS architecture needs a native CI runner and build. On Intel Macs, Homebrew's `ggml` disables Metal, so accurate dictation models run CPU-only and slowly, while maintaining a second darwin architecture doubles release-matrix and dylib-staging cost.

   - **A — Apple Silicon (`darwin/arm64`) only.** Ship one fast Metal-accelerated macOS target and avoid maintaining a slow, unaccelerated Intel release.
   - **B — Ship both Apple Silicon and Intel (`darwin/amd64`).** Maintain two native macOS builds so Intel Mac users can install mavor despite CPU-only whisper.cpp latency.

   <!-- vantage: question id=OQ-MAC4 leaning="A (Apple Silicon only) — Intel gets no Metal from packaged ggml, which is where dictation latency comes from, and doubles native release cost for a degraded experience." -->

   _Leaning:_ A (Apple Silicon only) — Intel gets no Metal from packaged `ggml`, which is where dictation latency comes from, and doubles native release cost for a degraded experience. _(Designer's leaning; owner may overturn.)_

   **Answer:**
   > _(empty — fill in when decided)_

4. 💬 **OQ-MAC5: Should `mavor.app` run as a Login Item owning the daemon, or be managed by a `launchd` LaunchAgent?**

   A Mac user runs `mavor service install` expecting dictation to start at login. `launchd`-started bare binaries have a documented history of TCC denials unless wired to a bundle via `AssociatedBundleIdentifiers`, whereas running `mavor.app` as a Login Item matches macOS's TCC model at the cost that quitting the app stops dictation.

   - **A — `mavor.app` is the daemon process and registers as a Login Item.** `launchd` manages nothing; the symlinked CLI inside the bundle still talks over the Unix socket.
   - **B — Use a `launchd` LaunchAgent with `AssociatedBundleIdentifiers`.** Mirror Linux systemd `KeepAlive` restart behavior, contingent on verifying TCC microphone prompts from a LaunchAgent.

   <!-- vantage: question id=OQ-MAC5 leaning="A (mavor.app is the daemon process and registers as a Login Item) — it matches macOS TCC attribution cleanly and keeps the CLI unchanged over the Unix socket." -->

   _Leaning:_ A (`mavor.app` is the daemon process and registers as a Login Item) — it matches macOS TCC attribution cleanly and keeps the CLI unchanged over the Unix socket. _(Designer's leaning; owner may overturn.)_

   **Answer:**
   > _(empty — fill in when decided)_

---

## 13. What I could not confirm

I have no Mac in this container, so nothing below was executed on the platform
it describes. Each of these is a claim someone should check on real hardware
before treating it as settled:

- **Whether a signed, notarized `.app` actually appears in System Settings →
  Accessibility on current macOS.** [§3.1](#31-tcc-keys-permission-to-a-signature-and-a-bare-binary-is-barely-addressable)
  documents the *bare binary* failing there; the bundled case is the assumption
  the whole plan rests on, which is why it is step one of
  [§11](#11-what-i-would-build-in-order) rather than a footnote.
- **Whether `dyld` loads the `v2.0.3` arm64 `libonnxruntime.dylib` cleanly on
  older Apple Silicon macOS versions down to 11.0.** The `LC_BUILD_VERSION`
  minimum (`11.0`) is read directly from the file and is not in doubt; runtime
  loading after `@loader_path` rewriting is not yet observed on a Mac.
- **Homebrew's `whisper-cli` reporting Metal on an Apple Silicon Mac.** Read
  from the formula and the ggml CMake defaults, not from running the binary.
- **That Carbon's `RegisterEventHotKey` needs no permission.** Apple documents
  the requirement for the two competing APIs and says nothing either way about
  this one. Every source asserting it is community-written. It is suggestive; it
  is not evidence, and [OQ-MAC3](#OQ-MAC3) leans on it.
- **Whether `RegisterEventHotKey` works from a process with no `.app` bundle.**
  It needs a Carbon event target and a window-server connection. Moot if
  [P2](#1-the-verdict) holds, which is why it is not a risk row.
- **Whether modifier-bearing synthetic events still land on macOS 26.** A single
  uncorroborated report claims they are dropped for daemons without a full
  signature while bare-key posts still work. The underlying gate it names is
  real; the regression is one source. This decides whether the
  clipboard-and-paste path in
  [§5.1](#51-permission-states-and-the-failure-path-for-each) lands cleanly.
- **Whether writing text through the accessibility tree is viable anywhere
  useful.** Rejected in [§8](#8-alternatives-considered) on shape, not on a
  measurement.
- **Whether an embedded `__TEXT,__info_plist` section gives a bare binary its
  own microphone grant.** An Apple engineer has recommended it; a developer in
  the same thread reports it failing; nobody demonstrates it working for the
  microphone specifically. It is cheap to test and nothing here depends on it,
  because [P2](#1-the-verdict) does not need it to be true.
- **Whether an unbundled process in `.accessory` policy can actually show the
  panel.** Apple documents that the policy permits windows; every unbundled
  example I found sets `.regular` instead. Moot inside a bundle, which is where
  the plan puts it.
- **Whether `AVCaptureAudioDataOutput` honors a 16 kHz `AVSampleRateKey`.** If
  it does, it is the one path that hands mavor its native format with no
  resampler of its own — worth ten minutes before writing one
  ([§5.7](#57-audio-capture-is-not-a-like-for-like-swap)).
- **Whether a LaunchAgent-launched bare binary can prompt for the microphone at
  all.** No source either way. It is the failure mode
  [OQ-MAC5](#OQ-MAC5) exists to avoid.
- **Whether macOS offers any supported per-application volume control.** I
  could not find one, which is why local ducking is a non-goal rather than a
  gap (network `[ducking.osc]` works over UDP).
- **Every performance claim about CoreML and Metal.** The numbers in
  [§6](#6-inference-on-apple-hardware) are other people's, on other people's
  machines, and none of them came from the model set mavor actually ships.
  [`../reports/model-benchmarks.md`](../reports/model-benchmarks.md) is
  generated from a real run on a named machine; nothing here meets that bar.

---

## Decision Ledger

| ID | Ruling / Decision | Date | Settled in | Built |
| :--- | :--- | :--- | :--- | :--- |
| OQ-MAC1 | Keep mavor's single cgo-always build on macOS with Mach-O dylib staging (`@loader_path` + `install_name_tool`), using the same default model as Linux (`whisper-base.en`, matching Linux's retained default in [`choosing-a-model.md`](../choosing-a-model.md)) and guarding the arm64 `LC_BUILD_VERSION <= 11.0` floor in a unit test; `sherpa-onnx-go-macos/v2 v2.0.3` eliminated the earlier 26.5 SDK floor. _(Designer's decision aligned with [`configuration-surface.md`](configuration-surface.md#4-the-build-is-cgo-always); owner may overturn.)_ | 2026-12-17 | [§1](#1-the-verdict), [§6.2](#62-the-vendored-onnx-runtime-now-declares-macos-110-on-apple-silicon) | No |
| OQ-MAC6 | Honor explicitly set `XDG_*` environment variables on macOS and default to `~/Library/...` (`Application Support`, `Caches`, `Logs`) otherwise. _(Designer's decision following standard macOS CLI convention; owner may overturn.)_ | 2026-12-17 | [§4.1](#41-pure-decision-vs-effectful-shell-and-what-moves-out-from-below-the-seams) | No |
