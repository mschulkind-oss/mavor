---
status: in-review
stage: DESIGN
next: "Rule OQ-PRS1 — choose the receipt mechanism and CLIPBOARD restore contract"
---

# Restoration waits for a receipt, not a stopwatch

**Status:** 2026-12-18, verified against `c17d4e0`. MEASURED: the late-reader
hazard reproduced on real headless Sway, and the front-edge registration
handshake (P4 in the [dispatch reference](../reference/paste-based-output-dispatch.md))
landed with a permanent regression in
[`paste_test.go`](../../test/integration/paste_test.go). UNMEASURED: the
original host incident was never reproduced on the host, and no clipboard
manager runs in the test harness, so the `cliphist` interaction below is
reasoned from its watch-based design rather than measured in CI.

> **In short:** In `paste-restore-previous`, `output.Paste` restores the user's
> previous `CLIPBOARD` and `PRIMARY` on a 350 ms timer. Because Wayland
> selection transfer is demand-driven, a reader scheduled after that timer reads
> the restored text instead of the transcript — the wrong thing gets pasted.
> Restoration needs a consumption receipt, not a stopwatch.

**Why it matters.** Since [`output-modes.md`](./output-modes.md) (`D2`,
2026-10-16) made `paste-leave-transcript` the default, default-config users no
longer hit this race. Users who opt into `paste-restore-previous` still do, and
a lost race silently pastes stale text with no warning in the logs.

**The shape.** Two fresh in-process `zwlr_data_control_source_v1` objects per
`Emit` in `internal/wayland` (one for `CLIPBOARD`, one for `PRIMARY`) serve the
active transcript, turning `send` events into exact receipts on `PRIMARY` and
`cancelled` events into immediate takeover detection on both buffers.

**Cost.** Adding data-control ownership extends `internal/wayland` to receive
incoming `SCM_RIGHTS` file descriptors and adds compositor-level acceptance
tests. Even then, `CLIPBOARD` has anonymous readers when a clipboard manager
runs, so `CLIPBOARD` cannot use a `send` count as a receipt.

**Start at [Why `--paste-once` cannot cover either buffer](#why---paste-once-cannot-cover-either-buffer)**
— it explains why subprocess `wl-copy` cannot close the race and why in-process
ownership is the only receipt mechanism available.

**Needs your ruling:** [OQ-PRS1](#OQ-PRS1).

**Reads with:** [`output-modes.md`](./output-modes.md) (the six output modes,
principles P3–P6, and rulings D1–D6),
[`paste-based-output-dispatch.md`](../reference/paste-based-output-dispatch.md)
(the current `wl-copy` Timed Lease driver and its defaults),
[`how-mavor-works.md`](../reference/how-mavor-works.md) (daemon architecture).

---

## The problem

In `paste-restore-previous`, `output.Paste` (`Timed Lease` in the
[dispatch reference](../reference/paste-based-output-dispatch.md#principles--invariants))
holds both selections for a fixed 350 ms window, kills the `wl-copy` holders,
and writes the previous selections back. Nothing in that sequence observes
whether the focused application consumed the paste. A reader scheduled after the
window therefore receives the restored previous text, which is indistinguishable
in the log from a paste that succeeded: the daemon records what it wrote, never
what the reader read.

Reproduced on real headless Sway: with a 200 ms lease, a reader at +50 ms
receives the transcript from both buffers, while the same read at +300 ms
returns `prior clipboard` and `prior primary`. The host journal showed the same
shape: every dispatch logged
`output: paste lease completed duration_ms=350` and `output: holders reaped`
whether or not the paste landed.

Two edges of the same guess can hand a reader the wrong text:

- **Front edge (closed).** Separate `wl-copy` processes must exec, connect, and
  call `set_selection` before they own anything. This used to be a 20 ms sleep;
  it is now a bounded read-back (`waitForSelections` in
  [`paste.go`](../../internal/output/paste.go), `SelectionRegistrationTimeout = 500 ms`),
  and a slow holder logs
  `output: selection holders did not serve the transcript before the chord`.
- **Back edge (open).** The restore can overtake a reader scheduled more than
  350 ms after the chord. Closing this edge requires a receipt or a policy
  change on `CLIPBOARD`, which is [OQ-PRS1](#OQ-PRS1).

## Who reads the selection

Which buffer matters depends on the focused application, and `mavor` does not
route by application ([deferred](./active-application-output-routing.md)):

| Reader | Buffer | When it reads |
| :--- | :--- | :--- |
| Kitty's default `shift+insert` → `paste_from_selection` (verified in kitty 0.49's `kitty.conf(5)`) | `PRIMARY` | synchronously, when it handles the injected chord |
| A GUI application's `shift+insert` | `CLIPBOARD` | synchronously, when it handles the injected chord |
| Pi, on `ctrl+v` or right-click, via `readClipboardText` → `wl-paste --no-newline --type text` | `CLIPBOARD` | asynchronously, after awaiting terminal-clipboard and file/image probes |
| `cliphist`, on every new ownership | `CLIPBOARD` | within milliseconds of the write |

On the reporting machine, `mavor`'s chord is consumed by Kitty reading
`PRIMARY`. Pi's clipboard read runs on `ctrl+v` and right-click rather than
`shift+insert`, so Pi is the window the paste lands in, not a reader racing
`mavor`'s restore.

## Why `--paste-once` cannot cover either buffer

`wl-copy --paste-once` looks like a ready-made receipt because the holder exits
after serving one read. Measured on headless Sway, a
`--paste-once --primary --foreground` holder served the transcript once and
exited, and a second read returned `Nothing is copied`.

It fails on **both** buffers in the current driver:

- **On `CLIPBOARD`, clipboard managers consume it.** A watch-based manager such
  as `cliphist` reads every new ownership immediately, terminating the holder
  before the target pastes. Re-arming the holder triggers another ownership
  event and another manager read.
- **On `PRIMARY`, the front-edge registration handshake consumes it.**
  `waitForSelections` in [`paste.go`](../../internal/output/paste.go) polls
  `wl-paste -p -n` before injecting the chord to prove the holder owns
  `PRIMARY`. With `--paste-once`, `mavor`'s own read-back *is* the single read:
  it terminates the `PRIMARY` holder before `wtype` runs. Dropping the read-back
  would re-open the front-edge race that P4 just closed.

## A count is not a mechanism

Counting `send` events on `CLIPBOARD` is the same class of guess as a fixed
timer: it assumes a known number of readers, and there is none. A target pastes
once, `cliphist` reads once per ownership, a manager may be absent entirely, and
some applications read a selection more than once. Any fixed count either
restores while a paste is still pending or stalls waiting for a reader that
never arrives.

A `send` event supplies a fact about one read — that it happened, when it
completed, and which MIME type was requested — not the identity of the
requester. It is a receipt only where the readers of that buffer are knowable:

- **`PRIMARY` qualifies.** No watch-based clipboard manager reads `PRIMARY`, so
  the first completed `send` is the target's paste.
- **`CLIPBOARD` does not qualify in general.** With a watch-based manager,
  readers are anonymous. Detecting a clipboard manager to switch behavior is
  foreclosed by [`output-modes.md`](./output-modes.md#principles) (P3: one
  behavior unconditionally, no environment detection).

Restoring on the start of the next dictation is also foreclosed by
[`output-modes.md`](./output-modes.md#decision-ledger) (`D5`, 2026-10-16): in a
stacked dictation the next recording can begin before the previous emission
settles, so each emission must settle its own baseline independently.

## Proposed in-process data-control shape

If [OQ-PRS1](#OQ-PRS1) chooses in-process receipts (Option A or B), `output.Paste`
replaces its foreground `wl-copy` holders during `Emit` across the built-in
paste modes (`paste-leave-transcript`, `paste-restore-previous`, `paste-clear`)
with in-process `zwlr_data_control_manager_v1` sources in `internal/wayland`.
Custom `copy_command` paths are unchanged, and `wl-copy` stays in place for
post-`Emit` persistence (restored prior text or a persisted transcript) so
selections survive daemon exit.

### Pure decision vs. effectful shell

- **Pure settlement machine.** Holds per-buffer state (`unregistered`, `owned`,
  `served`, `taken_over`, `timed_out`, `cleaning_up`, `settled`) independently
  for `PRIMARY` and `CLIPBOARD`. Given an event (`registered`,
  `registration_failed`, `chord_started`, `chord_completed(err)`,
  `send_completed(buffer)`, `cancelled(buffer)`, `cleanup_completed(buffer)`,
  `deadline_expired`, `device_failed`, `context_cancelled`) plus the active
  output mode and prior-snapshot status, it decides the next action for each
  buffer (`wait`, `restore`, `clear`, `leave`, `skip_restore`, or
  `cancel_cleanup`). `registered` advances only `unregistered` buffers to
  `owned` (never overwriting `taken_over` or `settled`). `cancelled(buffer)`
  acts on `unregistered` and `owned`, transitioning to `taken_over` with
  `cancel_cleanup`. `send_completed(PRIMARY)` acts only when `PRIMARY` is
  `owned` and `chord_started` has occurred, transitioning `PRIMARY` immediately
  through `served` into `cleaning_up` with the mode's cleanup action;
  `send_completed(CLIPBOARD)` never transitions `CLIPBOARD` (it is logged for
  evidence only). `deadline_expired` acts on any `owned` buffer, transitioning
  immediately through `timed_out` into `cleaning_up` with the mode's cleanup
  action. In `paste-leave-transcript` and Option B, `CLIPBOARD` (while `owned`)
  transitions to `cleaning_up` (`leave`) as soon as both `chord_started` has
  occurred and `PRIMARY` has left `unregistered`/`owned` (checked on
  `chord_started` as well as when `PRIMARY` enters `cleaning_up`, `taken_over`,
  or `settled`). `registration_failed`, `chord_completed(err)` (when
  `err != nil`), `device_failed`, and `context_cancelled` transition
  still-active (`unregistered`/`owned`) buffers whose selection was set
  directly into `cleaning_up` with the mode's cleanup action (`leave` on
  `CLIPBOARD` in `paste-leave-transcript` and Option B; `restore`/`clear`/
  `skip_restore` on restored buffers in `paste-restore-previous` — both buffers
  under Option A, `PRIMARY` only under Option B; `clear` on `PRIMARY` in
  `paste-leave-transcript` and on both buffers in `paste-clear`), and
  transition any `unregistered` buffer whose selection was never set directly
  to `settled` with no cleanup. `taken_over`, `cleaning_up`, and `settled`
  ignore `send_completed`, `deadline_expired`, and `cancelled` — only
  `cleanup_completed(buffer)` advances `taken_over` or `cleaning_up` to the
  absorbing `settled` state, so an in-flight writer finishing during takeover
  drain cannot trigger a restore over the user's newer copy, and no later event
  can re-trigger cleanup or `cancel_cleanup`. No I/O or Wayland calls live here.
- **Per-`Emit` Wayland connection.** For the built-in Wayland paste path (not
  custom `copy_command`), `output.Paste` probes `wl_seat` and
  `zwlr_data_control_manager_v1` v2+ once at startup and in `mavor doctor`
  (retiring the obsolete `wl-copy --paste-once` check, bounded by
  `SelectionRegistrationTimeout` (`500 ms`) and `ctx`) so missing protocols fail
  fast. Each `Emit` opens a fresh dedicated Wayland `Conn` and closes it before
  returning, keeping paste independent of the overlay's `Display` and
  `zwlr_layer_shell_v1` (so paste works with the overlay disabled and never
  contends with the overlay render loop on `Conn.Dispatch`), avoiding idle
  `data_offer` traffic and compositor-restart reconnect state, and ensuring
  queued fds are closed when `Emit` ends. Any
  `zwlr_data_control_device_v1.data_offer` received during `Emit` is destroyed
  immediately (`zwlr_data_control_offer_v1.destroy`) because prior snapshots
  stay on `wl-paste` (both buffers under Option A; `PRIMARY` only under
  Option B).
- **Incoming `SCM_RIGHTS` delivery.** `Conn.Dispatch` in
  [`conn.go`](../../internal/wayland/conn.go) receives incoming `SCM_RIGHTS`
  file descriptors atomically with `MSG_CMSG_CLOEXEC` (so child processes such
  as `wtype` and daemonized `wl-copy` can never inherit a reader's pipe write
  end and wedge the reader waiting for EOF), queues them in FIFO order under
  `Conn.mu`, and delivers them to event handlers in decode order.
  - `Conn.Close` marks the connection closed and drains and closes any remaining
    queued fds under `Conn.mu`; if `Conn.Dispatch` acquires `Conn.mu` after
    `Conn.Close` has already run, it closes its newly received fds immediately
    instead of enqueuing them, so every fd has a single owner and is closed
    exactly once without leaking or racing `Conn.Dispatch`.
  - A zero-byte `recvmsg` is treated as `io.EOF` (compositor disconnect). If
    `recvmsg` reports `MSG_CTRUNC` (or a `send` event decodes with an empty FIFO
    queue), the queue can no longer align with events, so `Conn.Dispatch` closes
    any `SCM_RIGHTS` fds present in that control buffer (likewise on a zero-byte
    `recvmsg` carrying unexpected ancillary data), then fails and closes the
    connection loudly rather than leaking descriptors, shifting descriptors, or
    substituting fd `0`.
- **Bounded transfer writers.** Each source advertises plain-text MIME types
  (`text/plain;charset=utf-8`, `text/plain`, `UTF8_STRING`, `STRING`, `TEXT`)
  and hands each offered-MIME `send` fd to a bounded writer goroutine (setting
  the fd non-blocking so the default `250 ms` write deadline is enforced by the
  runtime poller rather than blocking an OS thread) that writes the cleaned
  UTF-8 transcript bytes. Each writer closes its fd and feeds `send_completed`
  (or a logged transfer failure) to the pure machine; a `send` for an unoffered
  MIME type closes the fd immediately without writing and does not emit
  `send_completed`.

### Ownership, concurrency, and failure paths

#### Sources, registration, and concurrency

- **Two single-use sources per `Emit` and bounded registration.** In
  `wlr-data-control-unstable-v1`, reusing a `zwlr_data_control_source_v1` across
  `set_selection` and `set_primary_selection` (or across dispatches) raises a
  fatal `used_source` protocol error. Each `Emit` therefore allocates two fresh
  sources — one for `CLIPBOARD` and one for `PRIMARY` — which also identifies
  which buffer each `send` and `cancelled` event belongs to. Both the initial
  registry/bind roundtrip and post-`set_selection` registration share the
  `SelectionRegistrationTimeout` (`500 ms`) and `ctx` bound.
  - Any `send` or `cancelled` event arriving during registration (such as
    `cliphist` reading `CLIPBOARD` immediately after `set_selection`) is served
    and forwarded to the pure machine rather than dropped, except that `PRIMARY`
    treats `send_completed` as a paste receipt only after `chord_started` so an
    unexpected pre-chord `PRIMARY` read never restores `PRIMARY` before `wtype`
    injects the chord (`cancelled` still marks the buffer `taken_over`
    immediately, and `registered` does not overwrite `taken_over` or `settled`
    back to `owned`). If neither buffer is `owned` when registration completes
    (both are already `taken_over` or `settled`), `Emit` skips injecting the
    chord (neither buffer holds the transcript;
    [`output-modes.md`](./output-modes.md#principles) P4–P5), logs the
    pre-chord takeover, waits for any buffer still draining `taken_over` to
    reach `settled`, and returns `nil`; if only one buffer was taken over, the
    other still serves the transcript and `wtype` runs normally.
  - If registration times out or fails, `Emit` emits `registration_failed`,
    skips injecting the chord, waits for any buffer already draining
    `taken_over` to reach `settled`, runs bounded cleanup (including draining
    already-started in-flight `send` writers) for still-active
    (`unregistered`/`owned`) buffers whose selection was set, closes `Conn` and
    waits for the reader goroutine to exit, and returns the error (joined with
    any cleanup error).
- **Dedicated reader goroutine and async `wtype`.** Once the data device is
  bound, a single dedicated reader goroutine owns all `Conn.Dispatch()` reads
  and forwards protocol events (`registered` from `wl_display.sync`,
  `cancelled`, `finished`, socket/protocol errors) to the settlement loop over a
  channel; the settlement loop owns the pure machine and `select`s on protocol
  events, writer-completion events (`send_completed`), `wtype` completion
  (`chord_completed`), cleanup completions (`cleanup_completed`), the `350 ms`
  ceiling timer, and `ctx.Done()`.
  - Running `wl_display.sync` through the reader goroutine avoids concurrent
    `Conn.Dispatch()` calls, lets `SelectionRegistrationTimeout` (`500 ms`) and
    `ctx.Done()` interrupt registration immediately, and keeps `Conn.Dispatch()`
    serving `send` events that arrive during registration or while `wtype` is
    executing without stalling the reader.
  - `wtype` runs in its own goroutine under a cancellable sub-context derived
    from `ctx` so the settlement loop keeps draining protocol and writer events
    while the chord is injected, and `finished`, socket errors, or cancellation
    abort `wtype` immediately.
  - The `350 ms` ceiling timer starts once `wtype` succeeds if any buffer is
    still `owned`, giving the focused window the full window after chord
    injection (if no buffer remains `owned`, no timer is needed). On the normal
    path (no `finished`, socket/protocol error, or `ctx.Done()`), `Emit` waits
    for `chord_completed` before tearing down the settlement loop and returning
    so a fast `PRIMARY` receipt never cancels `wtype` while it is still
    releasing modifier keys.
  - Every channel send from the reader, writer, cleanup, and `wtype` goroutines
    selects on a shutdown signal so closing the paste connection and cancelling
    shutdown always lets all goroutines exit cleanly before `Emit` returns.
- **Destroyed-source tombstone until `wl_display.delete_id`.** When `mavor`
  destroys a `zwlr_data_control_source_v1`, the compositor may still have a
  `send` event (carrying an `SCM_RIGHTS` fd) in flight for that object ID.
  `Conn` installs a tombstone handler on the destroyed ID under `Conn.mu`
  *before* sending the `destroy` request and keeps it until
  `wl_display.delete_id` arrives; the tombstone pops and closes any late `send`
  fd (and ignores `cancelled`) so the FIFO descriptor queue never shifts onto a
  later event.

#### Per-buffer settlement and handoff

- **Per-buffer settlement by mode.** Each buffer settles independently under the
  same receipt ceiling (default `350 ms`, matching current `LeaseDuration`):

  | Mode | `PRIMARY` settles on | `CLIPBOARD` settles on |
  | :--- | :--- | :--- |
  | `paste-restore-previous` (Option A) | First `send_completed`, `cancelled`, or `350 ms` ceiling (restores immediately) | `350 ms` lease or `cancelled` (restores on lease expiry; `Emit` waits for both) |
  | `paste-restore-previous` (Option B) | First `send_completed`, `cancelled`, or `350 ms` ceiling (restores immediately) | Handed off to persistent `wl-copy` once `chord_started` and `PRIMARY` has left `unregistered`/`owned` (unless `CLIPBOARD` is `taken_over`) |
  | `paste-leave-transcript` | First `send_completed`, `cancelled`, or `350 ms` ceiling (destroying the source clears `PRIMARY`) | Handed off to persistent `wl-copy` once `chord_started` and `PRIMARY` has left `unregistered`/`owned` (unless `CLIPBOARD` is `taken_over`) |
  | `paste-clear` | First `send_completed`, `cancelled`, or `350 ms` ceiling | `350 ms` ceiling or `cancelled` so GUI readers keep the full window; destroying the source is the clear |

- **Immediate takeover detection.** When any external client copies during
  `Emit`, the compositor emits `zwlr_data_control_source_v1.cancelled` on that
  buffer's source. The settlement machine marks the buffer `taken_over` and
  emits `cancel_cleanup`, cancelling any pending restore, clear, or leave write
  ([`output-modes.md`](./output-modes.md#principles) P5;
  [`output-modes.md`](./output-modes.md#decision-ledger) D4) and closing the
  check-then-restore race window in the current polling driver. On
  `cancel_cleanup`, the shell skips spawning `wl-copy`, destroys the cancelled
  source (installing its tombstone first, ignoring `net.ErrClosed` if `Conn` is
  already closed) so no new `send` writers can start, drains any already-started
  in-flight `send` writers for that buffer (bounded by the `250 ms` per-fd write
  timeout), and emits `cleanup_completed(buffer)` so the buffer reaches
  `settled`.
- **Zero-vacancy, non-blocking handoff.** When a buffer settles and needs a
  persistent `wl-copy` handoff (restore of non-empty prior text, or `leave`),
  the pure machine transitions that buffer to `cleaning_up` first so the
  `cancelled` event triggered by `mavor`'s own `wl-copy` is ignored rather than
  misclassified as external takeover.
  - The shell launches `wl-copy` off the `Conn.Dispatch` loop under a detached
    `context.Background()` bounded by `ClipboardLaunchTimeout` (`3 s`) while the
    in-process source remains alive (giving atomic compositor takeover with zero
    vacancy gap for concurrent readers, including GUI apps in
    `paste-leave-transcript` or Option B when `PRIMARY` settles early), then
    installs the tombstone and destroys the source (ignoring `net.ErrClosed` if
    `Conn` is already closed) so no new `send` writers can start, drains any
    already-started in-flight `send` writers for that buffer (bounded by the
    `250 ms` per-fd write timeout), and emits `cleanup_completed(buffer)` so the
    buffer reaches `settled`.
  - For a clear (`paste-clear` or a zero-byte prior snapshot in
    `paste-restore-previous`) or a skipped restore (unreadable prior snapshot,
    logged), installing the tombstone and destroying the in-process source first
    (immediately clearing the selection and closing the writer set) and then
    draining already-started in-flight writers completes cleanup without
    spawning `wl-copy`. Because each started writer holds its own pipe fd
    independent of the Wayland source object and draining proves every started
    transfer finished, `RestoreDelay` is not needed on the in-process path.
  - On the happy path, `Emit` waits for both buffers to reach `settled` (all
    cleanup handoffs and `cancel_cleanup` drains finished) *before* closing the
    paste `Conn` (keeping each in-process source alive until its `wl-copy`
    handoff completes) and then waits for the reader goroutine to exit before
    returning. If a `wl-copy` handoff fails or exceeds `ClipboardLaunchTimeout`
    (`3 s`), the shell still installs the tombstone, destroys the in-process
    source, drains already-started in-flight writers, logs the failure, joins
    the cleanup error into `Emit`'s return value, and emits
    `cleanup_completed(buffer)` so that buffer reaches `settled` and the other
    buffer's handoff still completes.
- **Idempotent receipts and unread-buffer ceiling.** The first completed `send`
  on `PRIMARY` transitions it to `served` and starts cleanup; any additional
  `send` arriving before source destruction is served or closed cleanly without
  double-restoring. When the focused window is a GUI app that reads `CLIPBOARD`,
  nothing ever reads `PRIMARY`, so the `350 ms` ceiling expires cleanly and logs
  `receipt_timeout` distinctly from `receipt_served`.

#### Failure paths, degenerate inputs, and cancellation

- **Transfer errors are not receipts.** If writing to a `send` fd fails (for
  example `EPIPE` or write timeout), the shell closes the fd, logs the buffer
  and MIME type, and does not emit `send_completed`.
- **Unchanged degenerate inputs.** Empty cleaned transcripts still return early
  before touching selections, invalid paste chords fail before snapshotting or
  connecting, and empty or unreadable prior snapshots keep the existing behavior
  from
  [`paste-based-output-dispatch.md`](../reference/paste-based-output-dispatch.md#bounded-restoration-and-failure-reporting)
  (zero-byte snapshot clears; unreadable snapshot skips restoration and logs).
- **Chord injection failure.** If `wtype` fails to inject the paste chord,
  `Emit` logs the error, skips waiting for a receipt that will never arrive,
  waits for any buffer already in `cleaning_up` or draining `taken_over` to
  reach `settled` (never re-running cleanup for `cleaning_up`, `taken_over`, or
  `settled` buffers), runs immediate per-buffer cleanup for still-active
  (`owned`) buffers (including leaving the transcript on `CLIPBOARD` in
  `paste-leave-transcript` or Option B so the user can still paste manually),
  closes `Conn` and waits for the reader goroutine to exit once both buffers
  reach `settled`, and returns the `wtype` error (joined with any cleanup
  error).
- **Missing protocol, connect failure, `finished`, or mid-`Emit` socket error.**
  `set_primary_selection` requires `zwlr_data_control_manager_v1` version 2 or
  later (version 1 covers `CLIPBOARD` only).
  - If the compositor omits `wl_seat` or `zwlr_data_control_manager_v1` v2+,
    initialization fails loudly and `mavor doctor` reports it; there is no
    silent fallback to an unlogged timed guess.
  - If a per-`Emit` connect, bind, or context cancellation occurs before
    selections are set, `Emit` returns the error without falling back to
    `wl-copy` holders and skips restoration because no selection was
    overwritten.
  - If the compositor sends `zwlr_data_control_device_v1.finished` (seat removed
    or access revoked) or the reader goroutine reports a socket/protocol error
    mid-`Emit` (such as `MSG_CTRUNC`, an empty fd queue on `send`,
    `wl_display.error`, or compositor disconnect), the shell cancels any
    in-flight `wtype` goroutine (and waits for it to exit before `Emit`
    returns), destroys still-active sources (installing tombstones first) and
    the device if the socket is still live (or closes `Conn` on a dead socket),
    aborts waiting on active sources, waits for any buffer already in
    `cleaning_up` or draining `taken_over` to reach `settled` (never
    double-restoring it), runs bounded cleanup (including draining
    already-started in-flight `send` writers, bounded by their `250 ms` write
    deadline) for still-active (`unregistered`/`owned`) buffers whose selection
    was set, closes `Conn` (if still open) and waits for the reader goroutine to
    exit, and returns the error joined with any cleanup error.
- **Serialization and cancellation.** `Emit` remains serialized in spoken order
  ([`output-modes.md`](./output-modes.md#principles) P6). Context cancellation
  after selections are set skips injecting the chord (if not yet started) or
  cancels any in-flight `wtype` goroutine and waits for it to exit, destroys
  still-active sources immediately (installing their tombstones first), waits
  for any already-started in-flight `send` writers (bounded by their `250 ms`
  write deadline) and any buffer already in `cleaning_up` or draining
  `taken_over` to reach `settled` (never re-running cleanup for `cleaning_up`,
  `taken_over`, or `settled` buffers), runs bounded cleanup (detached
  `context.Background()` with `ClipboardLaunchTimeout = 3 s` per buffer) for
  still-active (`unregistered`/`owned`) buffers whose selection was set, closes
  `Conn` and waits for the reader goroutine to exit, and returns `ctx.Err()`
  joined with any cleanup error.

### Risks

| Risk | Mitigation |
| :--- | :--- |
| Late `send` event on a destroyed source leaves an orphaned `SCM_RIGHTS` fd in the FIFO queue and shifts later events | Keep a tombstone handler on destroyed source IDs until `wl_display.delete_id` arrives, popping and closing any late fd |
| Incoming `SCM_RIGHTS` pipe fd without `FD_CLOEXEC` is inherited by `wtype` or daemonized `wl-copy`, wedging the pasting app waiting for EOF | Receive `SCM_RIGHTS` atomically with `MSG_CMSG_CLOEXEC` so child processes never inherit reader pipe fds |
| Kernel truncates ancillary data (`MSG_CTRUNC`), dropping one or more `SCM_RIGHTS` fds and desynchronizing the FIFO queue | Fail and close the paste connection loudly on `MSG_CTRUNC` rather than delivering mismatched fds to later events |
| Slow or hung reader blocks pipe writes and stalls `Conn.Dispatch`, delaying `cancelled` or receipts on the other buffer | Serve each `send` fd in a bounded writer goroutine (`250 ms` write timeout), install the tombstone and destroy the source before draining writers so no new writers start during teardown |
| Synchronous `wl-copy` handoff blocks `Conn.Dispatch` or leaves a vacancy gap while replacing the in-process source | Transition the buffer to `cleaning_up`, launch `wl-copy` off the dispatch loop under a detached `3 s` timeout while the in-process source remains alive until handoff completes, then install the tombstone, destroy the source, and drain writers |
| Compositor advertises `zwlr_data_control_manager_v1` v1 without `set_primary_selection` | Require v2+ during binding and fail loudly at startup and in `mavor doctor` rather than sending an invalid opcode |
| Late `CLIPBOARD` reader past `350 ms` under Option A still reads restored text | Log every `CLIPBOARD` `send` with MIME type and elapsed time so future changes rest on measured readers |

### Non-goals

- **No per-application routing.** Selecting which buffer to write by focused
  window stays deferred in
  [`active-application-output-routing.md`](./active-application-output-routing.md).
- **No clipboard-manager detection.** Behavior does not vary based on whether
  `cliphist` or another watcher is running
  ([`output-modes.md`](./output-modes.md#principles) P3).
- **No `send`-count heuristics on `CLIPBOARD`.** `CLIPBOARD` reads are logged
  for evidence, never counted to guess when a paste finished.
- **No change to the default mode.** `paste-leave-transcript` remains the
  unconditional default ([`output-modes.md`](./output-modes.md#decision-ledger) D2).

### What done looks like

- On a terminal target (such as Kitty), `PRIMARY` restores immediately once its
  `send` write completes without waiting out the 350 ms timer, and daemon logs
  record `receipt_served` with buffer, MIME type, and elapsed time.
- On a GUI target where `PRIMARY` is never read, the ceiling expires cleanly and
  daemon logs record `receipt_timeout` rather than claiming a receipt.
- An external copy during `Emit` triggers `cancelled` and cancels pending
  cleanup for that buffer without a polling gap, while `mavor`'s own `wl-copy`
  handoff (restore or `leave`) is never misclassified as external takeover.
- Headless Sway integration tests cover immediate `PRIMARY` receipt restore
  while `CLIPBOARD` continues serving its lease, unread-buffer ceiling expiry,
  `cancelled` takeover suppression, clean `wl-copy` handoff, paste with the
  overlay disabled, and `CLIPBOARD` `send` MIME-type logging; `internal/wayland`
  unit tests cover FIFO `SCM_RIGHTS` delivery with `FD_CLOEXEC` verified on
  received fds, `MSG_CTRUNC` fail-loud handling, and destroyed-source tombstone
  fd draining.

## Open Questions

1. 💬 **OQ-PRS1: How should `paste-restore-previous` handle restoration on `PRIMARY` and `CLIPBOARD`?**

   Sam enables `paste-restore-previous` and dictates into a terminal or a busy
   browser while `cliphist` watches `CLIPBOARD`. Today `mavor` waits 350 ms and
   restores both buffers blindly; any reader scheduled past 350 ms pastes Sam's
   old clipboard instead of the transcript. Because `cliphist` reads `CLIPBOARD`
   anonymously and `wl-copy --paste-once` breaks registration on `PRIMARY`,
   deciding how to close this race chooses both the mechanism and whether
   `CLIPBOARD` stays restored.

   - **A — In-process receipt on `PRIMARY`, timed lease on `CLIPBOARD`.**
     Terminals restore `PRIMARY` immediately on receipt with zero front-edge
     polling and exact takeover detection, and `CLIPBOARD` reads are logged;
     slow GUI readers past 350 ms still risk reading restored `CLIPBOARD`.
   - **B — In-process receipt on `PRIMARY`, stop restoring `CLIPBOARD`.**
     Neither buffer can race a late reader (`CLIPBOARD` stays on the transcript,
     relying on a clipboard manager for prior history); users without a
     clipboard manager lose their previous `CLIPBOARD`.
   - **C — Keep the timed lease and defer in-process data-control.**
     No Wayland data-control code is added; default `paste-leave-transcript`
     users are unaffected, while `paste-restore-previous` remains documented as
     timed and imperfect.

   <!-- vantage: question id=OQ-PRS1 leaning="A (In-process receipt on PRIMARY, timed lease on CLIPBOARD) — keeps paste-restore-previous honoring both buffers for users without a clipboard manager, closes the terminal race and takeover gap cleanly, and logs CLIPBOARD sends so future changes rest on measured readers." -->

   _Leaning:_ A (In-process receipt on `PRIMARY`, timed lease on `CLIPBOARD`) —
   keeps `paste-restore-previous` honoring both buffers for users without a
   clipboard manager, closes the terminal race and takeover gap cleanly, and
   logs `CLIPBOARD` sends so future changes rest on measured readers.

   **Answer:**
   > _(empty — fill in when decided)_
