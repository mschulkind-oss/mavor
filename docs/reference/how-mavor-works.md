---
title: "How mavor works"
author: "Matthew Schulkind"
date: 2026-09-05
status: accepted
verified: 2026-09-05
verified_commit: 7e52f94
covers:
  - internal/state/
  - internal/daemon/
  - internal/ipc/
  - internal/audio/
  - internal/speech/
  - internal/models/
  - internal/config/
  - internal/output/
  - internal/overlay/
  - internal/history/
  - internal/wayland/
  - cmd/mavor/main.go
tags: [architecture, fsm, ipc, daemon, wayland, speech, reference]
summary: "As-built reference for the mavor daemon: the per-cycle state machine and its ordered output dispatcher, the five interfaces the external world sits behind, what happens on every failure path, and the invariants a maintainer breaks by accident."
---

# How `mavor` works

**Status:** Core reference verified 2026-09-05 against `7e52f94`; overlay and
GNOME/output statements reconciled 2026-10-02 against `f8c9f02`-based
work, with [measured HUD QA](../qa/gnome-hud-qa.md); stacked-dictation lifecycle
reconciled 2026-10-09 against `4877cfa`/`1208a3b` plus the changes in this
landing commit. The `stacked-dictations` design doc was retired into this
reference on 2026-10-10, having reached `BUILT` with no open questions; the
rulings behind it that a maintainer would otherwise undo are in
[Why it's this way](#why-its-this-way). No new whole-system stamp is claimed.

`mavor` is one long-lived daemon whose shared mutable state is a lifecycle phase
plus a per-cycle snapshot: one recording slot and an ordered queue of stopped
cycles awaiting output. A hotkey-launched CLI pokes it over a Unix socket; a
control request opens or closes the recording slot, and the daemon paints one
overlay pill per live cycle. Audio capture, speech recognition, typing and the
on-screen indicator each sit behind an interface, so the daemon's own tests run
in milliseconds with no compositor and no audio server.

| Component | Lives in |
| :--- | :--- |
| The state machine and its listeners | `internal/state` (`Machine`, `Snapshot`, `State`, `Event`) |
| Side-effect dispatch, the whole pipeline | `internal/daemon` (`Daemon.startRecording`, `stopRecording`, `decodeWorker`, `runDispatcher`) |
| Wire protocol between CLI and daemon | `internal/ipc` (`Request`, `Response`, `Send`) |
| Capture, level metering, VAD, ducking | `internal/audio` (`Recorder`, `ParecRecorder`, `Ducker`, `DetectSpeech`) |
| Speech recognition, every runtime | `internal/speech` (`Transcriber`, `StreamTranscriber`, `WordTranscriber`, `Resolve`, `Factory`) |
| The model catalog, and the runtime and placement it implies | `internal/models` (`Catalog`, `RuntimeFor`, `Select`) |
| The config file, and the defaults `config init` scaffolds | `internal/config` (`Config`, `Default`, `Resolve`) |
| Output dispatch (paste, typing, and opt-in routing) | `internal/output` (`Dispatcher`, `Paste`, `Wayland`, `RoutingDispatcher`, `WindowInspector`, `SwayInspector`) — see [`paste-based-output-dispatch.md`](paste-based-output-dispatch.md) |
| The HUD | `internal/overlay` (`Overlay`, `Visual`, `Scene`) — the shared painter supplies both layer-shell and GNOME XWayland presenters |
| Wayland wire protocol, layer-shell, shm | `internal/wayland` — hand-written, no cgo in this package |
| Transcript recovery log | `internal/history` (`Store`, `Entry`) |
| Process wiring, every subcommand | `cmd/mavor` (`runDaemon` builds the daemon; `transcribe` bypasses the daemon to run speech backends headlessly) |

**Reads with:** [`incremental-final-transcription.md`](incremental-final-transcription.md)
(live-final `streaming` and `segments` execution modes),
[`batch-word-timestamp-cli.md`](batch-word-timestamp-cli.md)
(headless `mavor transcribe` and `speech.WordTranscriber`),
[`../user-guide.md`](../user-guide.md) (the same system from the
outside), [`../research/`](../research/) (domain notes on whisper.cpp, Wayland
input and audio capture that back these choices).

---

## Principles

These are read out of the code as written, and the IDs are cited elsewhere.

**P1. The FSM is the only shared mutable state.** Every other component is
either stateless or owns state nobody else touches. The one mutex that matters
guards the phase, the recording slot and the pending queue in `state.Machine`.

**P2. Side effects hang off state *transitions*, never off IPC requests.**
`Daemon.handleRequest` only calls the machine's control methods
(`RecordStart`/`RecordStop`); all doing happens on the transition. This is why
`status` can never have a side effect, and why a control request the machine
absorbs produces no work.

**P3. Listeners run off the lock,** so a listener may call back into
`state.Machine` without deadlocking. Nothing registers one today — the daemon
paints the overlay from the control path and the decode worker, because a stack
row depends on facts the machine does not own (a warning window, an error) — but
the mechanism stays tested.

**P4. Every external dependency is behind an interface with a mock in the same
package.** `audio.MockRecorder`, `audio.MockDucker`, `speech.Mock`,
`speech.MockStreamTranscriber`, `output.Mock` and `overlay.Noop` all ship in the
production package, not in `_test.go` files, so any package can drive the
daemon.

**P5. Degrade, don't die.** An unavailable selected HUD backend → the
logged `Noop` overlay; output still depends on the selected driver. Typing copies only
in `type-leave-transcript` mode. Copy-only output never
attempts injection. Output errors → the cycle still completes and the transcript is
already in the history log.

## Invariants and one-writer rules

**I1. `state.Machine` owns the state word, and nothing holds a copy.** `Daemon`
has no state field; it asks the machine. The overlay keeps a `Scene` describing
what it is drawing, but only writes it — it never reads it back to make a
decision.

**I2. Every FSM call site is in `internal/daemon`.** `startRecording` and
`stopRecording` (reached from `handleRequest`) drive `RecordStart`/`RecordStop`;
`abortCycle` calls `AbortRecording`; the dispatcher calls `Finish(id)` after a
cycle's output is out. The machine is exported and nothing enforces this.

**I3. Listeners run off the lock so a listener may re-enter the machine.** Not
incidental: a listener callback that reads `State()` or `Snapshot()` takes the
same lock, so holding it across listeners would deadlock. No production code
registers one today; the machine is painted from the control path and the decode
worker.

**I4. At most one recording exists, and at most one decode runs at a time.**
Capture is single-instance by the recording slot (`RecordingID` is one id or
none) and, as a backstop, by `ParecRecorder`'s own mutex. Decode is
single-instance because one `decodeWorker` goroutine drains the `decodeQueue`.
Any number of stopped cycles may await output (`Pending`, capped at
`state.MaxPending`); `Idle` is reached only when the last one has been typed —
Idle means typed, not merely decoded. The `WaitGroup` covers the decode worker and the dispatcher, so shutdown waits
for in-flight output before exiting.

**I5. Shutdown order is `Serve` → `wg.Wait` → stop monitors → restore ducking →
close the overlay → close the transcriber.** Each step is load-bearing:
`ipc.Server.Serve` waits on its own connection handlers, so no new control
request can start after it returns; the daemon's `wg.Wait` drains the decode
worker and the dispatcher, so nothing is still writing to `wl-copy` after the
binary exits; the overlay closes last because a final cycle's completion paints
it, and a closed overlay refuses posts.

**I6. `ParecRecorder` guards its own single-capture invariant** with a mutex and
a nil check, independently of the FSM. Two overlapping guards for the same
property; the recorder's is the backstop, and it is what turns a double-start
into an error rather than two capture processes fighting over one file.

**I7. One daemon per socket path.** Before binding, the server dials an existing
socket file: a successful dial means a live daemon and the new process refuses
to start; a failed dial means a stale file from a crash, which is unlinked.

**I8. The CLI is stateless.** `mavor toggle` re-reads the config on every
invocation and holds nothing between runs. Two rapid keypresses are two
independent processes, and their order at the daemon is the socket accept order.

**I9. The transcript reaches disk before it reaches the screen.** The
dispatcher appends to the history log *before* calling `Emit`, in the same
spoken order as what is typed, because a mis-targeted or swallowed emit is
exactly when the user needs the text back.

---

## The state machine

A lifecycle phase, one recording slot, and an ordered queue.

`state.Machine` holds a `Phase` — `Ready`, `Initializing`, or `Failed` — plus a
`Snapshot`: the id of the active recording (`0` when none) and the ordered ids of
stopped cycles awaiting output. A single `State` cannot say "recording and
transcribing", so the machine derives the coarse word the IPC wire still
carries from that snapshot:

| Condition | `State()` |
| :--- | :--- |
| `Phase == Initializing` | `initializing` |
| `Phase == Failed` | `failed` |
| `RecordingID != 0` | `recording`, however many cycles are pending |
| `RecordingID == 0 && len(Pending) > 0` | `transcribing` |
| otherwise | `idle` |

Control requests drive the recording slot through `RecordStart`/`RecordStop`
(`Toggle` is "advance the slot": start if none, stop if one). A completed cycle
is retired by `Finish(id)`, which is idempotent, so a late or cancelled
completion is harmless. `EventToggle`, `EventRecordStart`, `EventRecordStop` and
the two completion events stay as the legacy `Apply` entry points and delegate
to these methods; `EventTranscribeDone`/`Failed` retire the oldest pending id.

| From \ Event | `Toggle` / `RecordStart` | `RecordStop` | `Finish(id)` |
|---|---|---|---|
| no recording, no pending | → `recording` (new id) | — | — |
| recording | — (toggle stops instead) | → `transcribing`, id appended | — |
| no recording, pending | → `recording` (new id; pending untouched) | — | retire `id`; → `idle` iff empty |

Three things about this table are load-bearing:

**Events with no edge are absorbed silently.** `RecordStart` returns
`changed=false` when it refuses, no listener fires, and the caller gets the
unchanged snapshot back. There is no "invalid transition" signal anywhere, which
is what makes a duplicate `mavor stop` harmless.

**Start no longer waits for the previous dictation (in `after-stop` mode).** A toggle while a
transcription is in flight opens a new recording; at most one recording exists,
but any number of stopped cycles may be queued for output. This is the "stacked
dictations" behavior: a follow-up thought is captured immediately and typed after
the earlier one. The queue is bounded at `state.MaxPending`; a start beyond it is
refused and logged rather than growing disk use without limit. In live-final
modes (`streaming` and `segments`), stacking is disabled because the single main
recognizer stays held across capture — see
[`incremental-final-transcription.md`](incremental-final-transcription.md#invariants-and-ownership).

**The toggle and the push-to-talk pair are separate vocabularies over the same
slot.** `Toggle` means "advance"; `RecordStart` and `RecordStop` name a direction
and are no-ops in the wrong state. A held key that repeats, or a `stop` that
arrives after the compositor already sent one, changes nothing. `stop` with no
recording is a no-op even while other cycles transcribe.

> [!WARNING]
> There is no way to abort a transcription short of killing the daemon. The FSM
> has no cancel event and the IPC protocol has no verb for one, and adding
> either needs `Recorder` and `Transcriber` to support abandonment first.

The listener mechanism is a map of IDs to callbacks with a returned unsubscribe
closure. Listeners fire **only on change** and **only off the lock**. No
production code registers one — the daemon paints explicitly — so this is used
by tests today.

## One dictation cycle

```mermaid
sequenceDiagram
    participant K as Compositor keybind
    participant C as mavor start/stop
    participant D as daemon
    participant M as state.Machine
    participant A as ParecRecorder
    participant S as Transcriber
    participant O as output.Wayland

    K->>C: $mod+grave pressed
    C->>D: {"action":"start"} over the socket
    D->>M: RecordStart() → new cycle id
    D->>A: Duck audio, Start capture
    D->>D: level monitor + streaming preview goroutines
    D-->>C: {"state":"recording"}
    K->>C: key released
    C->>D: {"action":"stop"}
    D->>M: RecordStop() → id appended to Pending
    D->>A: Stop capture inline → WAV path, then restore ducked audio
    D->>D: enqueue cycle for the single decode worker
    D->>D: Energy check — skip only if quiet and no preview recognized words
    D->>S: Transcribe(ctx, wav)
    S-->>D: text
    D->>D: strip non-speech markers — a marker-only transcript ends the cycle here
    D->>D: flatten to one line (output.CleanText)
    D->>O: Emit — selected paste, typing, or clipboard driver
    D->>M: Finish(id) — Idle only after the last pending cycle
```

The side effects run **inline on the handler goroutine**: `handleRequest` calls
`RecordStart`/`RecordStop`, which duck, start capture, stop capture and enqueue
the cycle before the IPC response is written. So the state in the response is the
state after side effects were attempted, which is what makes the integration
tests deterministic — and what puts a fork/exec inside the client's round-trip
budget. Capture stop is part of the stop edge on purpose: the WAV is on disk
before the cycle is queued, so a following start can never interleave a `Stop`
with a `Start`.

Recognition and output are the exception. One `decodeWorker` goroutine
recognizes queued cycles in capture order, and one `runDispatcher` goroutine
types and records the finished transcripts, also in spoken order — a slow `Emit`
for cycle 1 never stalls decoding cycle 2. Both are tracked by the daemon's
`WaitGroup`, so shutdown waits for them, and a cycle is retired from the machine
only after its output is out. That is why `Idle` means everything has been typed,
not merely decoded: two dictations can be in flight at once, and the second
finishing first does not move it ahead in the text.

**Both temporary files are removed at the end of every cycle** — the captured
WAV and the `.txt` sidecar whisper-cli writes beside it — so a completed
dictation leaves no audio on disk. What survives is the text, in the history
log, and only the text.

## Live preview while you speak

Recording starts two monitor goroutines, both cancelled on the way out of
`Recording`:

- **The level meter** samples `Recorder.Level()` on a fixed tick and pushes it
  to `Overlay.SetLevel`, which is what animates the waveform.
- **The preview** feeds the overlay's subtitle line via `Overlay.SetText`.

A third monitor, the residency sampler below, is not tied to a recording: it
runs for the life of the daemon, because residency changes when the model loads
or when something else takes the card, not when you speak.

A recording that starts while an earlier cycle is still awaiting output — the
stacked case — **skips its live preview** (ruling
[OQ-SD6](#why-its-this-way)). Capture is
never delayed for a preview, and the one recognizer behind it is still finishing
the earlier cycle's final decode, so no new stream is started for the second
recording. Its transcript is unaffected: the earlier cycle types on its own
schedule, and the skipped recording is transcribed normally when it stops.

Two mechanisms can produce that text, and which one runs is decided **once, at
daemon start**, by `speech.ResolvePreview` — not per recording and not by a type
assertion on the main transcriber:

- **Companion model** — a streaming recognizer loaded *alongside* the main
  model, fed the same PCM through `StartStream` and then `FeedChunk`, each call
  returning the accumulated partial text. The designated companion is
  `zipformer-streaming`. What that slot is selected on is not accuracy over a
  whole clip but **update cadence** — how often the painted text changes and
  how long the longest gap between two changes lasts. (The term is this
  project's own, for the thing the benchmark report has no column for; its
  liveness measure, time to first token, says when the preview starts and
  nothing about what follows.) Cadence is the right criterion because the
  provisional preview never emits, while a stall in the overlay is felt
  immediately. The [qualified finalized-backup exception](../design/visible-model-initialization.md#the-qualified-exception)
  now makes companion accuracy relevant on failed GPU-enabled main requests.
  Three earlier occupants were chosen on download size, on opening words and on
  accuracy in turn, and each was replaced
  ([`choosing-a-model.md`](../choosing-a-model.md#you-do-not-have-to-choose-the-preview-companion)).
- **Phrase mode** — no second model. Frames are accumulated,
  `audio.CalculateRMS` classifies each as speech or silence, and a silence run
  of `preview.pause_ms` following at least `preview.min_phrase_ms` of speech
  cuts a slice, writes it to a temporary WAV, and transcribes that slice with
  the **main** model in the background.

`preview.source = "auto"` resolves in this order:

1. **The main model already decodes incrementally** (the catalog's `Streaming`
   flag — seven entries, the streaming zipformers, the streaming FastConformer,
   the Nemotron streaming exports and the streaming Parakeet). Its own partials
   are read directly and no second model is loaded.
2. **The companion is installed** — load it and run it alongside.
3. **Otherwise** fall back to phrase mode, warn, and record the model in
   `PreviewPlan.Missing` — which the daemon logs and `mavor doctor` fails on.

An explicit value overrides the order: `"phrases"` forces phrase mode, and a
model name forces that companion. Step 3 is the only case that ever downgrades
— a model *named* in the config and not installed is fatal at daemon start, and
never a quiet substitution. A companion that fails to load for any other reason
(corrupt files, an unreadable directory) degrades to phrase mode with a warning,
because a broken preview must never cost the user dictation.

The companion loads at daemon start rather than lazily at the first recording,
so the first dictation is not the slow one — resident memory traded for
first-use latency, deliberately. The bill for that trade is the companion's
peak resident set, 161 MB for `zipformer-streaming`, held for the whole life of
the daemon on top of the main model. `preview.source` takes a model name, so
another companion is one config key away: `zipformer-streaming-20m` is 112 MB,
and `nemotron-streaming-en-560ms` is 966 MB for text that is far more accurate
and arrives in visible lumps.

`zipformer-streaming` emits upper case with almost no punctuation, which is why
`daemon.soften()` lowercases an all-upper-case partial on its way to
`Overlay.SetText`. That transform exists for this class of companion; do not
remove it as cosmetic.

### The residency note

The strip below the preview is a fact about the model rather than about the
utterance: `speech.ResidencyProbe` reads the supervised child's own
`/proc/<pid>/fdinfo`, sums its amdgpu footprint, and compares VRAM against the
size of the GGML file the child loaded. Whisper uploads the weight file to the
device as one buffer, so a footprint below the file's size — or amdgpu's own
`amd-evicted-vram` counter showing a model's worth pushed out on the kernels
that print it — means the weights were evicted into system RAM (GTT), the state
in which dictation works but is slower than the configuration promised. The
probe answers `ResidencyUnknown` for a stopped child, a non-amdgpu card, a
container that cannot see the host's process table, and every runtime with no
warm GPU child (sherpa, subprocess, remote); the daemon then paints nothing, and
never fails a dictation over it. The same fact is in the daemon's status reply,
which is what `mavor doctor`'s `GPU model residency` line reports.

The status reply carries the footprint, not only the verdict: `residency` names
the state and `residency_vram_bytes`, `residency_gtt_bytes` and
`residency_evicted_bytes` are what the reading behind it saw, and `mavor doctor`
prints them after the verdict. That is deliberate, because the rule above
answers a narrower question than the one a slow dictation asks. It asks whether
the *weights* are still on the card, and they stay there while the compute
buffers and KV cache the decode actually streams from are pushed into system
RAM — the same PCIe-bound slowness with the same symptom, reported as `vram`.
The byte counts are what tell the two apart, and they cost the probe nothing: it
has already summed them.

> [!WARNING]
> Provisional preview never emits. Successful main results remain authoritative.
> Only a failed supervised local GPU-enabled main request may use finalized,
> fully covered companion text from that same recording, with a visible warning
> and one whole-result dispatch. Startup, context, invalid input, CPU and remote
> failures do not qualify. Incomplete or empty backup preserves the original
> error. Do not wire partial `SetText` into `Emit`. See the
> [qualified exception](../design/visible-model-initialization.md#the-qualified-exception).


By default, captured audio goes directly to final transcription, regardless of
energy or preview evidence; it does not wait for the preview to finish decoding.
`advanced.silence_filter = true` opts into the final recording's energy check,
which measures loudness, not intelligibility. With that setting enabled, if
any preview recognized words, final transcription runs even when the recording
fails that check. This includes words recognized while finishing the preview at
stop; only a quiet recording with no words recognized yet waits for that finish.
Empty text and non-speech annotations do not count, and evidence is reset for
every recording. Preview text still never becomes output.

Setting `preview.enabled = false` disables the preview entirely; the level meter
is unaffected. Only with `advanced.silence_filter = true` can the energy check
reject quiet or very short speech without preview recognition. An energy-check
error still proceeds to transcription. Preview phrase pauses, long-audio
chunking, and final non-speech annotation stripping are independent of this
setting.

## The IPC protocol

One connection carries one JSON request and one JSON response, then closes. The
protocol is deliberately not an RPC: it exists so a short-lived, hotkey-launched
process can nudge a daemon.

```json
→ {"action":"toggle"}
← {"state":"recording"}
```

Four actions — `toggle`, `start`, `stop`, `status` — of which only the first
three change anything. An unknown action comes back as
`{"error":"unknown action …"}`, and a response always carries exactly one of
`state` or `error`. The socket is a Unix domain socket under
`$XDG_RUNTIME_DIR`, so its permissions are the user's runtime directory's; there
is no authentication and none is needed.

## The seams

Five interfaces stand between the daemon and everything external. Each is
defined in the package that also holds both the production implementation and
the mock, which is why the daemon's unit tests need no Wayland, no audio and no
cgo.

| Interface | Contract | Production implementation |
| :--- | :--- | :--- |
| `audio.Recorder` | `Start`, `Stop() (wavPath, error)`, `Level()` | `ParecRecorder` — a `parec` child writing 16 kHz mono s16le |
| `audio.Ducker` | `Duck`, `Restore` | `CommandDucker` over `wpctl` or `pactl`, auto-detected |
| `speech.Transcriber` | `Transcribe(ctx, wavPath) (string, error)` | chosen by `speech.Factory` — see below |
| `output.Dispatcher` | `Emit(ctx, text) error` | `Paste` (default), `Native` / `Wayland` (typing), `Clipboard` / `X11Clipboard` (copy only), or `RoutingDispatcher` (wrapping pre-constructed dispatchers when `[[output.rules]]` is configured, backed by `output.WindowInspector` / `SwayInspector` over `$SWAYSOCK`) |
| `overlay.Overlay` | `Show(Visual)`, `ShowStack([]Visual)`, `SetLevel`, `SetText`, `SetNotice`, `Close` | `overlay.WL` — layer-shell; `overlay.X11` — passive GNOME XWayland |

Three optional interfaces are discovered by type assertion, so an implementation
opts in by having the methods: `audio.ChunkReader` (a recorder that can hand
over PCM mid-capture), `speech.StreamTranscriber` (a transcriber that decodes
incrementally), and `speech.WordTranscriber` (`TranscribeWords(ctx, wavPath) (Result, error)`
for word-level timestamps and confidence scores). The daemon uses `Transcriber`
and `StreamTranscriber`; the headless `mavor transcribe` command bypasses the
daemon entirely and invokes `Transcriber` or `WordTranscriber` directly on WAV
files. A transcriber that implements `io.Closer` is closed at shutdown,
and one with a `Start(context.Context) error` method is started before the
daemon serves — that is how the warm whisper-server child is supervised.

**The seams are independent.** Speech runtime is derived from the model; output
is explicitly configured. `overlay.NewDefault` selects XWayland for GNOME desktop
tokens (case-insensitive, colon-separated), layer-shell otherwise. Constructor
failure is logged before the daemon falls back to `Noop`. Neither selection nor
capability probing proves compositor presentation or final text delivery.

### Runtime and placement

Two terms, and keeping them apart is the whole of this seam. Both are defined in
[`configuration-surface.md` §3](../design/configuration-surface.md#3-two-axes-welded-into-one-enum),
which coined them.

**Runtime** — the inference library that executes a model. There are exactly
two: whisper.cpp, and ONNX Runtime reached through sherpa-onnx. **A runtime is
never configured.** It is a property of the model, recorded in the catalog and
read back by `models.RuntimeFor`.

**Placement** — where that runtime executes relative to the daemon process. It
is an independent question that happens to have a different default answer for
each runtime.

| Placement | What it means | Model stays warm |
| :--- | :--- | :--- |
| `in-process` | The runtime is linked into the daemon; the model is resident. **The sherpa default.** | For the life of the daemon |
| `local-server` | mavor starts and supervises a `whisper-server` child and posts audio to it over loopback HTTP. **The whisper default.** | For the life of the child |
| `subprocess` | A fresh `whisper-cli` per utterance. | No |
| `remote` | An HTTP server someone else runs, named by URL in `advanced.server`. | Not mavor's problem |

`models.Select` derives the pair from the model name plus the two `[advanced]`
keys that can influence it, and `speech.Resolve` adds the path the model
occupies on this machine. Only `auto` and `subprocess` can be *asked* for; the
other two are derived. Naming a placement the model's runtime cannot provide —
`subprocess` on a sherpa model, `advanced.server` with a sherpa model — is an
error at daemon start, not something quietly ignored.

One derived placement is then downgraded by the machine it is about to run on.
`speech.AdjustForEnvironment` turns `local-server` into `subprocess` when
neither `whisper-server` nor `whisper-cpp-server` is on `$PATH` — some
distributions package the CLI without the server — and appends a warning saying
the model will reload for every utterance. That is safe precisely because the
user did not ask for `local-server`: it was derived, so falling back costs a
warm model and nothing else. A placement the user *did* write is left alone to
fail loudly. `mavor doctor` calls the same function, so the placement it prints
is the one the daemon will use rather than the one `Select` returned.

There is no endpoint to configure for `local-server`: whisper.cpp's server binds
a host and a port, so the supervisor takes a free loopback port, starts the child
there, and `Supervisor.Endpoint` is how the client finds it. The client discovers
the request path the same way — whisper.cpp serves `/inference`, hosted services
serve `/v1/audio/transcriptions`, and whichever answers first is remembered for
the daemon's life.

### Vocabulary

The runtime-neutral `[vocabulary]` table is the one place a user states the words
the model gets wrong. `speech.LoadVocabulary` unions `words` with the lines of
`file`, and what that list *becomes* is decided by the model:

| Model kind | Mechanism |
| :--- | :--- |
| whisper (any placement) | an initial prompt, rendered once at construction and capped at 224 tokens — mavor truncates at a phrase boundary and warns, because whisper.cpp clips silently |
| transducer (parakeet, zipformer) | a hotwords file, which **forces `modified_beam_search`**: sherpa-onnx ignores hotwords under greedy decoding without complaint |
| CTC, paraformer, moonshine, sensevoice | nothing at all — biasing lives inside transducer beam search only |

The last row is reported by `mavor doctor` rather than being an error. The user
never picks a decoding method; beam search is a consequence of configuring a
vocabulary on a model that can use one.

### What the interfaces foreclose

Real constraints, stated so nobody rediscovers them the hard way:

- **`Transcribe` takes a local filesystem path**, so a network backend reads and
  uploads the file itself.
- **`Transcribe` returns one string** — no segments, no timestamps, no
  confidence. `whisper-cli` is invoked with `-nt`, which strips timestamps at
  the source.
- **Per-call recognition parameters do not exist.** Model, thread count, GPU
  on/off and the vocabulary prompt are fixed when the transcriber is
  constructed; language and temperature are unreachable without changing the
  interface.
- **`Visual` is a closed enum carrying no data.** Elapsed time, an error
  message, or "which model is loading" cannot be expressed; the live text and
  level ride separate methods precisely because `Visual` could not carry them.
  A stack is a slice of these, one per live dictation, and still carries only
  states.
- **The audio format contract is invisible.** 16 kHz mono s16le is chosen in
  `audio.DefaultCommand` because whisper wants it, but no signature states it. A
  recorder that produced 48 kHz stereo would type-check and fail at runtime.
- **The input device is not a parameter.** `parec` takes it from `PULSE_SOURCE`
  in the ambient environment, which the daemon logs and never sets.

## Failure modes

Every row was traced through the code.

| Failure | What happens | What the user sees |
| :--- | :--- | :--- |
| Capture fails to start (`parec` missing, no audio server) | `abortCycle`: the error pill joins the live stack, ducking is restored, and the cycle is retired without entering `Pending` | The error pill alongside any other live rows, then nothing typed for that cycle |
| Capture starts but records nothing | `Stop` rejects a zero-length WAV; same error path | The error pill |
| A WAV with a header and no samples | Reaches final transcription by default; with `silence_filter = true`, rejected unless preview words override | Depends on the final model result; empty text and annotations are not typed |
| With `silence_filter = true`, energy check finds no speech and no preview recognized words | The cycle completes without calling the transcriber | Pill vanishes, nothing typed |
| With `silence_filter = true`, energy check rejects quiet or short speech, but the preview recognized words | Run final transcription despite low energy; never emit preview text | Main model's final transcript gets typed, if non-empty |
| The transcriber errors | The error pill joins the live stack, then the cycle is retired; later stacked dictations still type | The error pill alongside any other live rows |
| Whisper decodes near-silence to `[BLANK_AUDIO]` or `(machine whirring)` | `speech.StripNonSpeech` cuts the annotation; what is left is empty, so this becomes the empty-transcript row | Pill vanishes, nothing typed |
| A dictation longer than ~30s | whisper-cli writes one line per window; `output.CleanText` joins them before the transcript is recorded or typed | One flowing line, and `mavor history` recovers the same string that was typed |
| Empty transcript | Logged at Warn, `Emit` never called | Pill vanishes, nothing typed |
| Output dispatch fails (paste supervisor times out or chord synthesis fails) | Error is logged at Warn and the cycle completes | Nothing pasted — **but the transcript is preserved in the history log** (recover with `mavor history --pick`) |
| Typing fails (`wtype` / virtual keyboard fails in a type mode) | Error is logged at Warn and the cycle completes | Nothing typed — text is in history; `type-leave-transcript` also leaves it on the clipboard |
| No whisper server on `$PATH` under a derived `local-server` placement | `AdjustForEnvironment` downgrades to `subprocess` and warns | The model reloads per utterance — slower, otherwise identical |
| The model named in the config is not installed | `speech.Resolve` fails; the daemon never starts | An error naming the model, the directory searched, and the `models pull` to run |
| `preview.source` names a model that is not installed | `speech.ResolvePreview` fails; the daemon never starts | The same shape of error. A *named* model is a request, never a hint |
| The companion is missing under `source = "auto"` | Warn, fall back to phrase mode, daemon starts | A worse preview, and a **failing** `doctor` check naming the model and the `mavor setup` that downloads it |
| The companion fails to load for any other reason | Warn, fall back to phrase mode, daemon starts | A worse preview; dictation is unaffected |
| A second daemon starts | The live socket is detected, `Serve` errors, the process exits non-zero | An error on stderr |
| Shutdown while recording | `Run` calls `Recorder.Stop` and `removeCapture` on the shutdown path, so the partial WAV is stopped and deleted rather than left behind | Nothing typed for that recording; no audio left on disk |
| Shutdown while transcribing | The root context kills the transcriber mid-run | **The transcript is lost** — it is written to history only after a successful `Transcribe` |

> [!WARNING]
> Several of these are indistinguishable from success in the moment: the pill
> disappears and nothing is typed. The history log is the tiebreaker — if a
> transcript exists there, recognition worked and delivery is what failed.

> [!WARNING]
> `ipc.ErrAddrInUse` and `daemon.ErrNotRunning` are exported, documented as
> return values, and **never returned by anything**. The real errors are
> `fmt.Errorf` values, so `errors.Is` against either sentinel always reports
> false. Do not build a caller on them without first making them real.

> [!WARNING]
> `Overlay.Show` posts to the render goroutine and returns without waiting, so a
> `nil` means "queued", not "drawn". This is deliberate — it is what stops a
> wedged compositor from wedging the toggle path — but it means a surface that
> has stopped painting reports success on every call, and the error surfaces
> only at `Close`.

> [!WARNING]
> `ParecRecorder.Start` spawns a goroutine that waits on the context so that
> cancellation stops capture, and `Stop` does not cancel it. One such goroutine
> accumulates per recording for the daemon's lifetime. Harmless at a few hundred
> bytes per dictation, and worth knowing before anything makes recordings long
> or frequent.

## The overlay, and why it does not steal focus

The HUD separates painting from presentation. `overlay.RenderInto` turns a Scene
into pixels: pill, waveform and fitted preview. Both real backends consume this
same painter. `overlay.WL` presents a layer-shell surface through the hand-written
Wayland client; `overlay.X11` presents an alpha XWayland window through pure-Go
XGB and queries read-only Mutter monitor layout through pure-Go D-Bus.
Neither adds a production GTK/libX11 dependency or Shell extension.

Each backend has one resource-owning loop. Audio setters enqueue bounded samples;
visual/text updates keep the latest desired state. A stack is one `ShowStack`
call carrying the ordered rows — the recording pill first when a capture is
live, then one transcribing pill per queued cycle — and the painter draws one
pill per row inside the surface it allocated at startup; a stack longer than the
three reserved rows collapses into a `+N` count rather than growing the canvas.
Preview clears when the primary row changes. Complete frames erase older text.
Layer-shell requests no exclusive
zone or keyboard interactivity. XWayland sets non-focusable hints and an empty
SHAPE input region before mapping, never activates or grabs input. The margin is
a gap below the existing usable-area reservation, not a fixed panel height.

GNOME uses the primary usable monitor rectangle, not focus/pointer following.
Ambiguous scale/layout hides the HUD with diagnostics rather than guessing.
Monitor/work-area changes are polled and rebuilt, so brief disappearance is
expected. Fractional output is resampled. Shell overview and secure UI remain
in charge. On transport loss, desired state survives bounded same-session retries;
Close cancels retries and unblocks transport. New-login credentials are not discovered.

The optional `overlay.FrameObserver` returns a
[frame receipt](../design/gnome-hud.md#frame-acknowledgment-contract): successful
production submission, **not presentation**. Wayland Screen stays empty; GNOME
Screen is X protocol space. Real capture drivers independently measure screenshot
placement. The shared `test/desktop` image validator compares receipt-driven
painter pixels in memory with real compositor screenshots and rejects wrong
states, waveform/preview omissions and duplicates. Comparison images are never
exported as screenshots. [HUD QA](../qa/gnome-hud-qa.md) records measured support
and unverified physical/lifecycle cases.

## What is not here

The empty space, verified by search rather than assumed:

- **No cancel or abort.** A toggle during transcription now starts the next
  recording (see [the state machine](#the-state-machine)); nothing cancels or
  drops a queued cycle.
- **No per-utterance model or language selection.** Both are config, read at
  daemon start; changing either needs a restart.
- **No text post-processing** — no punctuation restoration beyond what the model
  emits, no custom replacement, no filler-word stripping. Whitespace
  normalisation in `output.CleanText` is the only transformation, and it exists
  to stop interior newlines becoming Return keystrokes.
- **No model integrity check.** `models pull` downloads to a `.part` file and
  renames, which makes a partial download visible, but there is no checksum and
  no resume; the daemon's precondition is that the file exists.
- **No metrics or health endpoint.** Structured logs only, though the timings
  are in them.
- **No multi-seat or multi-instance story.** One socket path per user runtime
  directory.
- **No keybinding of its own.** Binding is entirely the compositor's job.
- **No X11 or GNOME injection.** GNOME Wayland has explicit
  [copy-only output](../user-guide.md#gnome-wayland-manual-paste), independently
  of its passive HUD and display-only preview. Clipboard startup is bounded to three seconds; ownership is not. Explicit
  `clipboard_backend = "x11"` uses a supervised xclip owner through XWayland;
  replacement/daemon shutdown reap it. See
  [the ownership design](../design/gnome-clipboard-design-plan.md#x11-ownership-lifecycle).
  Dispatch errors still only reach logs, so Idle does not establish success.

## Testing surfaces

- **Unit** (`just test`): every package, mocks throughout, no Wayland and no
  audio. They do need a C toolchain — `internal/speech` links sherpa-onnx
  unconditionally, so `CGO_ENABLED=0 go test ./internal/daemon/` does not build.
  The daemon tests drive the whole pipeline and assert the exact overlay call
  sequence.
- **Integration** (`just test-int`, `-tags=integration`): a headless wlroots Sway
  with a private D-Bus, optional Waybar, an optional PipeWire null sink, and a
  whisper shim on a prepended PATH. Assertions are pixel bands from `grim`
  screenshots and real clipboard reads through `wl-paste` — which is how "the
  overlay does not overlap Waybar" is checked at all.
- **End to end** (`just test-e2e`, `-tags=e2e`): the same harness driving the
  real `whisper-cli` against a real `tiny.en`, which is what verifies the
  `-otxt` sidecar contract that the mocks would otherwise only assume.
- **Storybook** (`just storybook`): renders every overlay state to a screenshot
  report.

## Current values

Verified at `7e52f94`, except the preview companion, which has moved three
times since and is current as of 2026-09-13. The prose above says what each of these
is for; this table is the only place the values themselves are stated.

| Value | Setting | Defined in |
| :--- | :--- | :--- |
| IPC socket | `$XDG_RUNTIME_DIR/mavor.sock` | `config.Default`, `defaultSocket` |
| CLI request timeout | 2s (`doctor` uses 500ms) | `cmd/mavor` call sites of `ipc.Send` |
| Server connection deadline | 5s | `ipc.Server.handle` |
| Liveness dial before binding | 100ms | `ipc.prepareSocket` |
| Error pill duration | 1.5s | `daemon.New` default |
| Level meter and preview tick | 30ms | `daemon.startLevelMonitoring`, `startStreamingMonitoring` |
| Phrase-mode silence threshold | 450ms | `config.DefaultPauseMS`, `preview.pause_ms` |
| Phrase-mode minimum phrase | 600ms | `config.DefaultMinPhraseMS`, `preview.min_phrase_ms` |
| Speech RMS threshold | 0.012 normalized | `audio.SpeechRMSThreshold` |
| Pre-filter minimum speech | 150ms | `daemon.runTranscription` |
| Capture format | 16 kHz mono s16le | `audio.DefaultCommand`, `audio.DefaultSampleRate` |
| VAD frame | 480 samples (30ms) | `audio.FrameSamples` |
| Recording directory | `$TMPDIR/mavor-recordings` | `cmd/mavor.runDaemon` |
| History log | `$XDG_STATE_HOME/mavor/history.jsonl` | `history.DefaultPath` |
| History retention | 500 entries | `history.DefaultMax` |
| Pending dictations | 8 | `state.MaxPending` |
| Visible pill rows | 3 (a longer stack shows `+N` on its last row) | `overlay.maxStackRows` |
| Default model | `whisper-base.en` | `config.DefaultModel` |
| Default preview | enabled, `source = "auto"` | `config.Default` |
| Default preview companion | `zipformer-streaming` | `speech.DefaultCompanionModel` |
| Default placement | derived: `local-server` for whisper, `in-process` for sherpa | `models.Select` |
| Default threads | this machine's physical core count | `config.PhysicalCores` |
| Default GPU | `auto` (whisper only; sherpa is CPU-only on this build) | `config.Default`, `config.GPUOff` |
| Vocabulary boost | 1.5 | `config.DefaultBoost` |
| whisper prompt cap | 224 tokens | `speech.WhisperPromptTokenCap` |
| Overlay top margin | 8px | `config.DefaultTopMargin` |

The full config surface is the `toml`-tagged fields of `config.Config` — one
top-level `model` key and the `[preview]`, `[ducking]`, `[vocabulary]`,
`[overlay]`, `[advanced]` and `[paths]` tables. It is not reproduced here, and
neither is the scaffold `mavor config init` writes, because the scaffold is
generated from `config.Default()` and a test asserts the two parse to the same
value.

> [!WARNING]
> The schema was rewritten in place with **no compatibility aliases**. A config
> file written before `6eed074` parses to zero known keys and contributes
> nothing; `config.File.SchemaLooksStale` detects exactly that shape and
> `mavor doctor` says so, pointing at `mavor config init --force`. The same
> applies to model names: `base.en` and the other bare aliases were deleted, not
> redirected.

## Why it's this way

Rulings a maintainer would otherwise undo. The bare `OQ-` ids are the ones the
design doc this reference replaced used; the `OQ-SD*` ids are the
stacked-dictations ones, prefixed so the two numbering runs cannot collide.

| ID | Ruling | Why it stays |
| :--- | :--- | :--- |
| OQ-1 | The core contract stays batch: one recording, one `Transcribe`, one string | Streaming arrived as an *optional* interface and a preview channel instead. Whisper is meaningfully worse on short chunks, and keeping the emitted text on the batch path is what lets both runtime families share one pipeline |
| OQ-2 | The error channel is a fourth `Visual`, held briefly, and not a message | `ShowStack` carries panes, not payloads, so no failure path can block on rendering text. The detail lives in the log and the history file |
| OQ-3 | Zero audio retention: both temporary files are deleted at the end of every cycle | The directory was an unbounded, personal archive nobody had decided to keep. Recovery is the transcript in the history log, not the audio |
| OQ-4 | The FSM grew `Recording × TranscribeFailed → Idle`, and nothing else | That edge was a real bug — a failed capture start left the overlay claiming RECORDING until two more keypresses cleared it. A cancel event is still deliberately absent |
| OQ-5 | No implementation registry. The model name selects the implementation, by way of the catalog | A plugin architecture for a single-user tool is the wrong trade. The `engine` key this ruling originally referred to is itself gone: it welded *which model* to *where its runtime runs*, and those are now derived separately |
| OQ-6 | Side effects stay synchronous on the handler goroutine | The response then reports the state after side effects were attempted, which is what makes the integration tests deterministic. The cost is a fork/exec inside the client's 2s budget — revisit if a recorder ever grows a slow start |
| OQ-SD1 | Finished transcripts are typed in spoken order — strictly increasing cycle id — never in completion order | Typing is sequential and the user is composing prose. A later, faster dictation that overtakes an earlier one drops a sentence in the wrong place, silently and unrecoverably except from history, so out-of-turn completions park instead |
| OQ-SD2 | The pill stack is bounded at a fixed row count, and the canvas reserved for it is never resized | The surface is allocated once at startup; resizing re-centres it, blocks the render loop on a compositor round-trip, and can race a stale configure. A longer stack collapses to a `+N` count instead of growing |
| OQ-SD3 | Stacking applies to the default `after-stop` final mode only; the opt-in live-final modes do not stack | Those modes already serialize on the main recognizer during capture, so stacking there would let a second recording capture while its live feeding silently waited. Keeping them out is the honest boundary until that is designed |
| OQ-SD5 | Ducking is tied to capture, not to the pipeline: background audio returns the moment capture stops, even while typing is still queued | The restore used to run on `Idle`, which with stacking means "everything finished" — media would stay muted through the whole transcription tail, and the restore could race a new capture's duck |
| OQ-SD6 | A recording that starts while an earlier cycle awaits output skips its live preview | There is one companion recognizer and it is still finishing the earlier cycle, so delaying capture for a preview inverts the priority. The transcript is unaffected: it is transcribed normally when it stops |
| OQ-SD7 | A failed cycle's error pill joins the live stack rather than replacing it | Replacing the scene hides a recording that is still running, so the user loses the evidence that dictation is live. The failed cycle is retired, and history still records it |
