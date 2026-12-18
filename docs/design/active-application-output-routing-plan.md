---
status: accepted
stage: DECIDED
planning-actions: none
depends-on:
  - active-application-output-routing.md
next: "Implement Task s1 ([[output.rules]] config schema and shared paste-chord validation in internal/config)"
---

# Plan: Active-application output routing (`[[output.rules]]`)

**Status:** 2026-12-18. Completed against the tree, written against `c6c1585`.
**Design:** [`active-application-output-routing.md`](active-application-output-routing.md).

**Precedence:**
1. The design doc wins on behavior. If this plan implies different behavior, the plan is wrong.
2. The tree wins on fact — cosmetic drift only (moved line, renamed helper with the same role). Follow the tree and note it in the report and commit.
3. This plan is advice and is the first thing to be wrong. Never twist code to match the plan.

**Stop and report (do not commit)** when any non-cosmetic assumption breaks: a predicted red test does not fail as expected, a named file is dirty with unrelated work, a named symbol is gone, the fix requires files outside the task's fence, or an unrelated gate fails outside the task's scope.

## Map

| Path | Change |
| :--- | :--- |
| `internal/config/chord.go` | **new** — `ParsePasteChord(chord string) (mods []string, key string, err error)` moved from `internal/output/paste.go` so config validation and `wtype` chord formatting share one parser without an import cycle |
| `internal/config/config.go` | Add `OutputRule` struct, `Output.Rules []OutputRule` (`toml:"rules,omitempty"`), `Output.TypingDelivered()`, and per-rule validation in `Output.ValidateMode()` |
| `internal/config/config_test.go` | Add unit tests for `[[output.rules]]` loading, omission, and every invalid rule shape (empty matcher, empty override, invalid mode, invalid chord, chord on non-paste mode, `typing_delay_ms < 1` or on non-typing mode, `x11` conflict) |
| `internal/output/paste.go` | Have `ChordToWtypeArgs` delegate parsing to `config.ParsePasteChord` |
| `internal/output/routing_core.go` | **new** — pure types and functions: `WindowInfo`, `EffectiveOutput`, `FindFocusedWindow`, `MatchGlob`, `ResolveEffectiveOutput` |
| `internal/output/routing_core_test.go` | **new** — table tests for `FindFocusedWindow`, `MatchGlob`, and `ResolveEffectiveOutput` |
| `internal/output/inspector_sway.go` | **new** — `WindowInspector` interface, `DefaultInspectTimeout` (`50ms`), `MaxSwayReplyBytes` (`4 MiB`), `ErrNoSwaySock`, and `SwayInspector` speaking i3/Sway binary IPC over `$SWAYSOCK` |
| `internal/output/inspector_sway_test.go` | **new** — in-process fake Unix-socket tests for `SwayInspector` (happy path, unfocused tree, timeout, >4 MiB cap, truncated header, invalid JSON, unset `$SWAYSOCK`) |
| `internal/output/routing.go` | **new** — `RoutingDispatcher` implementing `Dispatcher` and `Close() error` with pre-constructed deduplicated dispatchers and structured routing logs |
| `internal/output/routing_test.go` | **new** — unit tests for `RoutingDispatcher` (empty/whitespace short-circuit, rule match, fallback on no-match/IPC error/unset `$SWAYSOCK`, startup failure cleanup, `Close()` ownership, `INFO` omits `title`) |
| `cmd/mavor/main.go` | Split single-dispatcher creation into `buildSingleOutput`; in `selectOutput`, bypass `RoutingDispatcher` when `len(cfg.Rules) == 0` and construct `RoutingDispatcher` with `NewSwayInspector()` when `len(cfg.Rules) > 0` |
| `cmd/mavor/clipboard_test.go` | Add `selectOutput` coverage confirming zero routing wrapper when `Rules` is empty and `*output.RoutingDispatcher` when `Rules` is non-empty |
| `cmd/mavor/doctor.go` | Union tool requirements across top-level `[output]` and `[[output.rules]]` in `getMissingTools`, `checkWtype`, `checkClipboard`, and `checkOutput`; add conditional `"Active-window routing"` check + pure `routingVerdict` helper when `len(cfg.Output.Rules) > 0` |
| `cmd/mavor/doctor_test.go` | Add unit tests for `routingVerdict` (matched rule, unmatched fallback, unset `$SWAYSOCK` warning, IPC error warning) and rule-expanded tool requirements |
| `test/integration/routing_test.go` | **new** (`//go:build integration`) — real headless Sway test launching two distinct GTK4 windows (`test/gnome/client/consumer.c`), focusing each via `h.swaymsg`, verifying per-window rule routing and empty-workspace default fallback |
| `docs/reference/paste-based-output-dispatch.md` | Replace the "No active application routing" claim (`~line 263-267`) with opt-in `[[output.rules]]` routing; update `## Where the Code Lives` and `## Diagnostics` |
| `docs/reference/how-mavor-works.md` | Document `RoutingDispatcher` and `WindowInspector` beside `output.Dispatcher` (`~line 53`, `~line 434`) |
| `docs/user-guide.md` | Document opt-in `[[output.rules]]` overrides under `[output]` (`~line 70`) |
| `docs/design/active-application-output-routing.md` | Stamp `stage: BUILT` and mark Decision Ledger `Built` rows as `Yes` at landing |
| `docs/design/active-application-output-routing-plan.md` | Stamp `stage: BUILT` at landing |

## Reuse

- `output.ChordToWtypeArgs` and `normalizeKeyName` (`internal/output/paste.go:103-175`) already implement the exact modifier/key parsing (`shift`, `ctrl`/`control`, `alt`/`meta`, `altgr`, `super`/`logo`/`win`, `capslock`, function keys, single-key check). Move the parser core into `internal/config/chord.go` and keep `ChordToWtypeArgs` as a thin `-M`/`-k`/`-m` formatter over it.
- `config.Output` predicates (`PasteDelivered`, `LeavesTranscript`, `RestoresPrevious`, `ClearsSelections`, `CopyOnly` at `internal/config/config.go:188-222`) and `ValidateMode` (`internal/config/config.go:225-242`) are already called by `LoadFile` (`internal/config/config.go:688`), `selectOutput` (`cmd/mavor/main.go:405`), and `outputVerdict` (`cmd/mavor/doctor.go:608`). Adding rule validation inside `ValidateMode` enforces it uniformly across daemon startup and `mavor doctor`.
- `output.CleanText` (`internal/output/output.go:68`) defines the exact whitespace-normalization check used by every dispatcher. Call it first in `RoutingDispatcher.Emit` before invoking `WindowInspector`.
- `output.Mock` (`internal/output/output.go:119-139`) is already goroutine-safe and records emitted strings; reuse it inside `routing_test.go` and `test/integration/routing_test.go`.
- `selectOutput` (`cmd/mavor/main.go:404-436`) already returns `(output.Dispatcher, func() error, error)` and `runDaemon` (`cmd/mavor/main.go:178-184`) already defers `closeOutput()`. No daemon-loop or `internal/daemon/` changes are needed.
- `test/integration/harness.go` (`Start` at `:91`, `h.SwaySock` at `:55`, `h.swaymsg` at `:613`) and `test/integration/desktop_staging_test.go:33-53` (`test/gnome/client/consumer.c` compiled with `pkg-config --cflags --libs gtk4`) already launch real Wayland windows inside headless Sway and inspect them via Sway IPC. Reuse this pattern in `test/integration/routing_test.go`.

## Traps

- **Import cycle between `internal/config` and `internal/output`.** `internal/output` will import `internal/config` for `ResolveEffectiveOutput(base config.Output, rules []config.OutputRule, win WindowInfo)`, so `internal/config` cannot import `internal/output.ChordToWtypeArgs`. **Constraint:** place `ParsePasteChord` in `internal/config/chord.go` (stdlib-only) and have `output.ChordToWtypeArgs` call it.
- **Commenting out `[[output.rules]]` in `defaultConfigTemplate()` breaks `TestScaffoldedTemplateUsesNoUnknownKeys`.** `cmd/mavor/config_cmd_test.go:44-56` uncomments every `# key = val` line without uncommenting `# [[table]]` headers, which turns `# app_id = "kitty"` into an unknown key `output.app_id`. **Constraint:** do not add `# key = val` rule examples to `defaultConfigTemplate()` unless you also update that test's uncommenter; keep `defaultConfigTemplate()` untouched and document `[[output.rules]]` in `docs/user-guide.md`.
- **`output.Native` ignores `TypingDelayMS`.** Today `selectOutput` (`cmd/mavor/main.go:427-435`) tries `output.NewNative` before falling back to `output.Wayland` even when `TypingDelayMS != nil`. If a rule sets `mode = "type-only"` with `typing_delay_ms = 5`, constructing `Native` silently drops the delay. **Constraint:** in `buildSingleOutput`, construct `output.Wayland` directly when `cfg.TypingDelayMS != nil`, and try `output.NewNative` (falling back to `output.Wayland`) when `cfg.TypingDelayMS == nil`.
- **`FindFocusedWindow` vs. invalid JSON logging.** The design specifies `FindFocusedWindow(treeJSON []byte) (WindowInfo, bool)` (returning `false` when no node is focused or JSON is malformed), while the Failure Modes table requires `SwayInspector` to return an error (logged at `WARN`) on invalid JSON and treat a valid unfocused tree as no-match (logged at `DEBUG`). **Constraint:** validate JSON in `SwayInspector` (or via a shared internal `findFocusedWindow(treeJSON []byte) (WindowInfo, bool, error)` helper that `FindFocusedWindow` wraps) so malformed JSON returns an error from `FocusedWindow` while a valid tree with no focused node returns `(WindowInfo{}, nil)`.
- **`doctor.go` checks tools only against top-level `cfg.Output.Mode`.** `getMissingTools` (`cmd/mavor/doctor.go:285-320`), `checkWtype` (`:539-551`), `checkClipboard` (`:553-579`), and `checkOutput` (`:581-605`) inspect only `cfg.Output.Mode`. A config with top-level `mode = "copy-only"` and a rule overriding `mode = "paste-leave-transcript"` still needs `wtype` and `wl-paste`. **Constraint:** compute the effective tool requirements across `cfg.Output` plus every rule in `cfg.Output.Rules`.
- **`config.Default()` slice equality.** `TestScaffoldedTemplateParsesToTheCompiledDefaults` (`cmd/mavor/config_cmd_test.go:31`) compares with `reflect.DeepEqual(got, config.Default())`. Keep `Output.Rules` `nil` by default and tag it `toml:"rules,omitempty"` so configs without `[[output.rules]]` decode to `nil`, matching `config.Default()`.

## Tasks

### Task s1: Config schema (`[[output.rules]]`) and shared paste-chord validation

- **After:** none
- **Seat:** build
- **Waits on questions:** none
- **Criteria:**
  - **c1:** `config.ParsePasteChord` parses all chords currently accepted by `output.ChordToWtypeArgs` and rejects empty-key / multi-key chords; `output.ChordToWtypeArgs` delegates to it with identical output.
  - **c2:** `config.OutputRule` (`AppID`, `Class`, `Title`, `Mode`, `PasteChord`, `TypingDelayMS *int`) and `config.Output.Rules []OutputRule` decode from `[[output.rules]]` in TOML; configs without `[[output.rules]]` keep `Rules == nil` and pass `TestScaffoldedTemplateParsesToTheCompiledDefaults`.
  - **c3:** `config.Output.ValidateMode()` rejects every invalid rule shape with an error naming the 0-based rule index and offending field: all matchers empty, all overrides unset, unknown `mode`, unparseable `paste_chord`, `paste_chord` on a non-paste effective mode, `typing_delay_ms < 1`, `typing_delay_ms` on a non-typing effective mode, and any rule whose effective mode is not `copy-only` when `clipboard_backend = "x11"`.
  - **c4:** `config.Output.TypingDelivered()` returns true iff `Mode` is `type-only` or `type-leave-transcript`.
- **Settled (do not re-open):**
  - Ordered TOML array of tables `[[output.rules]]` under `[output]` with fields `app_id`, `class`, `title`, `mode`, `paste_chord`, `typing_delay_ms`.
  - Every rule requires at least one non-empty matcher (`app_id`, `class`, or `title`) and at least one override (`mode`, `paste_chord`, or `typing_delay_ms`).
  - `paste_chord` is rejected when the rule's effective mode is not paste-delivered; `typing_delay_ms` must be `>= 1` and is rejected when the rule's effective mode is not typing-delivered.
  - `clipboard_backend = "x11"` rejects any rule whose effective mode is not `copy-only`.
  - Legacy deleted keys (`driver`, `clipboard`, `restore_selection`) remain unknown and are not revived.
- **Preconditions:** clean worktree on `c6c1585`; stop and report on non-cosmetic drift.
- **Tests first:** add `TestOutputRulesLoadAndValidation` in `internal/config/config_test.go`:

```go
// internal/config/config_test.go (red test excerpt)
func TestOutputRulesLoadAndValidation(t *testing.T) {
	validTOML := `
[output]
mode = "paste-leave-transcript"
paste_chord = "shift+insert"

[[output.rules]]
app_id = "kitty"
title = "*nvim*"
mode = "copy-only"

[[output.rules]]
class = "Slack"
paste_chord = "ctrl+v"

[[output.rules]]
app_id = "remmina"
mode = "type-only"
typing_delay_ms = 5
`
	p := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(p, []byte(validTOML), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(p)
	if err != nil {
		t.Fatalf("valid rules failed: %v", err)
	}
	if len(cfg.Output.Rules) != 3 || cfg.Output.Rules[2].TypingDelayMS == nil || *cfg.Output.Rules[2].TypingDelayMS != 5 {
		t.Fatalf("unexpected rules: %+v", cfg.Output.Rules)
	}

	invalidCases := []struct {
		name string
		toml string
		want string
	}{
		{"no matcher", "[output]\n[[output.rules]]\npaste_chord = \"ctrl+v\"\n", "rules[0]"},
		{"no override", "[output]\n[[output.rules]]\napp_id = \"kitty\"\n", "rules[0]"},
		{"bad mode", "[output]\n[[output.rules]]\napp_id = \"kitty\"\nmode = \"bogus\"\n", "mode"},
		{"bad chord", "[output]\n[[output.rules]]\napp_id = \"kitty\"\npaste_chord = \"ctrl+shift\"\n", "paste_chord"},
		{"chord on copy-only", "[output]\n[[output.rules]]\napp_id = \"kitty\"\nmode = \"copy-only\"\npaste_chord = \"ctrl+v\"\n", "paste_chord"},
		{"delay zero", "[output]\n[[output.rules]]\napp_id = \"kitty\"\nmode = \"type-only\"\ntyping_delay_ms = 0\n", "typing_delay_ms"},
		{"delay on paste", "[output]\n[[output.rules]]\napp_id = \"kitty\"\ntyping_delay_ms = 5\n", "typing_delay_ms"},
		{"x11 non-copy rule", "[output]\nmode = \"copy-only\"\nclipboard_backend = \"x11\"\n[[output.rules]]\napp_id = \"kitty\"\nmode = \"type-only\"\n", "x11"},
	}
	for _, tc := range invalidCases {
		t.Run(tc.name, func(t *testing.T) {
			f := filepath.Join(t.TempDir(), "config.toml")
			if err := os.WriteFile(f, []byte(tc.toml), 0o600); err != nil {
				t.Fatal(err)
			}
			_, err := Load(f)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got err=%v, want containing %q", err, tc.want)
			}
		})
	}
}
```

  Run `go test ./internal/config -run TestOutputRulesLoadAndValidation` (red: `cfg.Output.Rules` undefined).
- **Change:**
  - `internal/config/chord.go` (new): move chord-splitting and `normalizeKeyName` from `internal/output/paste.go:103-175` into `ParsePasteChord(chord string) (mods []string, key string, err error)`. Empty/whitespace input defaults to `DefaultPasteChord` (preserving `ChordToWtypeArgs` behavior); caller checks `rule.PasteChord != ""` before validating an override.
  - `internal/output/paste.go`: update `ChordToWtypeArgs` (`~line 103`) to call `config.ParsePasteChord` and format `-M`/`-k`/`-m`; remove duplicate `normalizeKeyName`.
  - `internal/config/config.go`: add `OutputRule` struct and `Rules []OutputRule` (`toml:"rules,omitempty"`) on `Output` (`~line 185`); add `(o Output) TypingDelivered() bool` (`~line 223`); extend `ValidateMode()` (`~line 225`) to validate every rule against its resolved effective mode (`rule.Mode` if non-empty, else `o.Mode`, else `DefaultOutputMode`).
- **Gates:** `go test ./internal/config/... ./internal/output/... ./cmd/mavor -run 'TestOutputRules|TestChordToWtypeArgs|TestScaffoldedTemplate'`
- **Fences:** only `internal/config/chord.go`, `internal/config/config.go`, `internal/config/config_test.go`, `internal/output/paste.go` (tier-3).
- **Commit message:** `feat(config): add [[output.rules]] schema and shared paste-chord validation`
- **Report:** red test output, green gate output, and any tree drift.

### Task s2: Pure routing core (`WindowInfo`, `FindFocusedWindow`, `MatchGlob`, `ResolveEffectiveOutput`)

- **After:** s1
- **Seat:** build
- **Waits on questions:** none
- **Criteria:**
  - **c1:** `output.FindFocusedWindow(treeJSON []byte) (WindowInfo, bool)` iteratively traverses `nodes` and `floating_nodes`, returning the deepest `focused == true` node with `AppID`, `Class` (`window_properties.class`), `Title` (`name`, falling back to `window_properties.title`), and `Compositor: "sway"`, and returning `(_, false)` on unfocused trees or malformed JSON.
  - **c2:** `output.MatchGlob(pattern, value string) bool` matches case-insensitively across Unicode runes where `*` matches zero or more runes (including `/`) and `?` matches any single rune, with no regex syntax.
  - **c3:** `output.ResolveEffectiveOutput(base config.Output, rules []config.OutputRule, win WindowInfo) (EffectiveOutput, int)` evaluates rules in order (first match wins), requires every non-empty matcher field on a rule to match the corresponding non-empty field on `win`, merges non-empty overrides over `base`, and returns `-1` with `base` when no rule matches.
- **Settled (do not re-open):**
  - `FindFocusedWindow` uses iterative DFS (no recursion) over both `nodes` and `floating_nodes`; deepest `focused == true` node wins.
  - `Title` reads `name`, falling back to `window_properties.title` only when `name` is empty.
  - `MatchGlob` is case-insensitive Unicode-rune glob (`*` crosses `/`, `?` matches one rune, no regex); a rule with `app_id = "kitty"` never matches a window with empty `AppID`.
  - `ResolveEffectiveOutput` returns 0-based matched rule index, or `-1` when no rule matches.
- **Preconditions:** Task `s1` landed; `go test ./internal/config/... ./internal/output/...` green. Stop and report on non-cosmetic drift.
- **Tests first:** add `internal/output/routing_core_test.go`:

```go
// internal/output/routing_core_test.go (red test excerpt)
func TestRoutingCore(t *testing.T) {
	tree := []byte(`{
	  "name": "root", "focused": false,
	  "nodes": [{
	    "name": "ws1", "focused": false,
	    "floating_nodes": [{
	      "name": "", "focused": true,
	      "window_properties": {"class": "Slack", "title": "Slack | #eng"}
	    }]
	  }]
	}`)
	win, ok := FindFocusedWindow(tree)
	if !ok || win.Class != "Slack" || win.Title != "Slack | #eng" || win.AppID != "" || win.Compositor != "sway" {
		t.Fatalf("FindFocusedWindow = %+v, ok=%v", win, ok)
	}
	if !MatchGlob("*code/nvim*", "NVIM ~/Code/nvim/init.lua") || MatchGlob("kitty", "") {
		t.Fatalf("MatchGlob failed")
	}
	base := config.Default().Output
	rules := []config.OutputRule{
		{Class: "slack", Title: "*#eng*", PasteChord: "ctrl+v"},
		{Class: "slack", Mode: config.OutputModeCopyOnly},
	}
	eff, idx := ResolveEffectiveOutput(base, rules, win)
	if idx != 0 || eff.Mode != base.Mode || eff.PasteChord != "ctrl+v" {
		t.Fatalf("ResolveEffectiveOutput = %+v, idx=%d", eff, idx)
	}
}
```

  Run `go test ./internal/output -run TestRoutingCore` (red: undefined symbols).
- **Change:**
  - `internal/output/routing_core.go` (new, pure — zero I/O):
    - `WindowInfo{AppID, Class, Title, Compositor string}`
    - `EffectiveOutput{Mode, PasteChord, ClipboardBackend string; CopyCommand []string; TypingDelayMS *int}` with `(e EffectiveOutput) ConfigOutput() config.Output` helper
    - `findFocusedWindow(treeJSON []byte) (WindowInfo, bool, error)` (unexported helper distinguishing malformed JSON from valid unfocused tree for Task `s3`) and exported `FindFocusedWindow(treeJSON []byte) (WindowInfo, bool)`
    - `MatchGlob(pattern, value string) bool` (advice: rune-slice two-pointer wildcard algorithm on `[]rune(strings.ToLower(...))` — $O(nm)$ worst case, zero allocations beyond rune slices, immune to backtracking bombs)
    - `ResolveEffectiveOutput(base config.Output, rules []config.OutputRule, win WindowInfo) (EffectiveOutput, int)`
  - `internal/output/routing_core_test.go` (new): full table tests covering Wayland `app_id`, XWayland `window_properties.class`, floating containers, nested trees where parent and child both appear, unfocused tree, malformed JSON, Unicode/case/`/`/`?` globs, first-match-wins, partial inheritance, and empty rules.
- **Gates:** `go test ./internal/output/...`
- **Fences:** only `internal/output/routing_core.go` and `internal/output/routing_core_test.go` (tier-3).
- **Commit message:** `feat(output): add pure active-window tree parser, glob matcher, and rule resolver`
- **Report:** red test output, green gate output, and any tree drift.

### Task s3: `WindowInspector`, `SwayInspector`, and `RoutingDispatcher`

- **After:** s2
- **Seat:** build
- **Waits on questions:** none
- **Criteria:**
  - **c1:** `output.WindowInspector` exposes `FocusedWindow(ctx context.Context) (WindowInfo, error)`.
  - **c2:** `output.SwayInspector` speaks i3/Sway binary IPC (`"i3-ipc"` + `uint32(0)` LE + `uint32(4)` LE) directly over `$SWAYSOCK` (no `swaymsg` subprocess), enforces `DefaultInspectTimeout` (`50ms`) via `ctx` and `SetDeadline`, caps replies at `MaxSwayReplyBytes` (`4 MiB`), returns `ErrNoSwaySock` when `$SWAYSOCK` is unset, returns `(WindowInfo{}, nil)` on a valid unfocused tree, and returns an error on dial failure, timeout, truncated header/body, wrong magic/type, oversized reply, or invalid JSON.
  - **c3:** `output.NewRoutingDispatcher` pre-constructs and deduplicates concrete dispatchers for `base` and every rule up front, cleaning up already-built closers if any constructor fails; `Close()` closes every unique owned closer.
  - **c4:** `RoutingDispatcher.Emit` short-circuits on empty/whitespace `CleanText(text)` before calling `FocusedWindow`, falls back to top-level `[output]` with a `WARN` log on IPC failure or unset `$SWAYSOCK`, logs `DEBUG` on no-match, and logs `INFO` `output: routed by active window` with `rule_index`, `app_id`, `class`, `mode`, `paste_chord`, `inspect_ms` (never logging `title` at `INFO`, only at `DEBUG`).
- **Settled (do not re-open):**
  - Direct `$SWAYSOCK` binary IPC (`"i3-ipc"`, payload length `0`, type `4` `GET_TREE`); never fork `swaymsg`.
  - `DefaultInspectTimeout = 50 * time.Millisecond`; `MaxSwayReplyBytes = 4 << 20`.
  - Empty/whitespace transcript short-circuits before IPC inspection.
  - IPC failure, timeout, oversized reply, invalid JSON, or unset `$SWAYSOCK` never drops the transcript — dispatches via top-level `[output]` and logs `WARN`.
  - Matched-window `INFO` log omits window `title` (logged only at `DEBUG`).
- **Preconditions:** Task `s2` landed; `go test ./internal/output/...` green. Stop and report on non-cosmetic drift.
- **Tests first:** add `internal/output/inspector_sway_test.go` and `internal/output/routing_test.go`:

```go
// internal/output/inspector_sway_test.go (red test excerpt)
func TestSwayInspector_HappyPathAndLimits(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "sway.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		hdr := make([]byte, 14)
		_, _ = io.ReadFull(conn, hdr)
		payload := []byte(`{"nodes":[{"app_id":"kitty","name":"shell","focused":true}]}`)
		resp := make([]byte, 14+len(payload))
		copy(resp[0:6], "i3-ipc")
		binary.LittleEndian.PutUint32(resp[6:10], uint32(len(payload)))
		binary.LittleEndian.PutUint32(resp[10:14], 4)
		copy(resp[14:], payload)
		_, _ = conn.Write(resp)
	}()

	ins := NewSwayInspectorWithPath(sock)
	win, err := ins.FocusedWindow(context.Background())
	if err != nil || win.AppID != "kitty" || win.Title != "shell" {
		t.Fatalf("FocusedWindow = %+v, err=%v", win, err)
	}
}
```

  Run `go test ./internal/output -run 'TestSwayInspector|TestRoutingDispatcher'` (red: undefined symbols).
- **Change:**
  - `internal/output/inspector_sway.go` (new):
    - `WindowInspector` interface
    - `DefaultInspectTimeout = 50 * time.Millisecond`, `MaxSwayReplyBytes = 4 << 20`, `ErrNoSwaySock = errors.New("output: SWAYSOCK is unset")`
    - `SwayInspector` with `NewSwayInspector()` (reads `os.Getenv("SWAYSOCK")` on call so env changes in tests work) and `NewSwayInspectorWithPath(path string)` (for tests). Uses `net.Dialer{Timeout: ...}.DialContext(ctx, "unix", path)`, `conn.SetDeadline(deadline)`, reads 14-byte header, checks magic `"i3-ipc"`, payload length `<= MaxSwayReplyBytes`, and calls `findFocusedWindow`.
  - `internal/output/routing.go` (new):
    - `DispatcherBuilder func(cfg config.Output) (Dispatcher, func() error, error)`
    - `NewRoutingDispatcher(base config.Output, inspector WindowInspector, build DispatcherBuilder, logger *slog.Logger) (*RoutingDispatcher, error)` — pre-builds `defaultDisp` for `base` (with `Rules: nil`) and one dispatcher per unique `EffectiveOutput` key across `base.Rules`; closes already-built closers on any error.
    - `Emit(ctx context.Context, text string) error` — checks `CleanText(text) == ""` first; applies `DefaultInspectTimeout` sub-context; handles `errors.Is(err, ErrNoSwaySock)` (`WARN` `"output: active-window lookup unavailable; using default"`) vs other errors (`WARN` with `err`, `inspect_ms`); resolves via `ResolveEffectiveOutput`; logs `INFO` `"output: routed by active window"` (without `title`) + `DEBUG` with `title` on match, or `DEBUG` `"output: no active-window rule matched; using default"` on `-1`; dispatches through selected pre-constructed `Dispatcher`.
    - `Close() error` — idempotently closes every unique owned closer with `errors.Join`.
- **Gates:** `go test -race ./internal/output/...`
- **Fences:** only `internal/output/inspector_sway*.go` and `internal/output/routing*.go` (tier-3).
- **Commit message:** `feat(output): add SwayInspector and RoutingDispatcher`
- **Report:** red test output, green `-race` gate output, and any tree drift.

### Task s4: Daemon wiring, `mavor doctor` diagnostics, and headless Sway integration proof

- **After:** s3
- **Seat:** build
- **Waits on questions:** none
- **Criteria:**
  - **c1:** `selectOutput` in `cmd/mavor/main.go` returns the exact concrete dispatcher it returns today when `len(cfg.Rules) == 0` (no `RoutingDispatcher`, no `$SWAYSOCK` dial) and returns `*output.RoutingDispatcher` with its `Close` wired when `len(cfg.Rules) > 0`.
  - **c2:** `buildSingleOutput` selects `output.Wayland` when `cfg.TypingDelayMS != nil` so rule-level `typing_delay_ms` is honored on compositors supporting `zwp_virtual_keyboard_v1`.
  - **c3:** `mavor doctor` stays silent about routing when `len(cfg.Output.Rules) == 0`; when `len(cfg.Output.Rules) > 0`, it validates rules, expands required tools across all rules in `getMissingTools`/`checkWtype`/`checkClipboard`/`checkOutput`, and runs `"Active-window routing"` probing `$SWAYSOCK` (reporting focused `app_id`/`class` and matched rule index, or a passing warning when `$SWAYSOCK` is unset/unreachable).
  - **c4:** `test/integration/routing_test.go` passes under `just test-int` (or `go test -tags=integration ./test/integration -run TestActiveWindowOutputRoutingRealSway`), proving two distinct real Sway windows route to their respective rules and an empty workspace falls back to top-level `[output]`.
- **Settled (do not re-open):**
  - Zero `RoutingDispatcher` and zero `$SWAYSOCK` dial when `[[output.rules]]` is empty.
  - `mavor doctor` stays quiet about routing when no rules are configured, probes `$SWAYSOCK` when rules are present, and warns (without failing daemon startup semantics) when `$SWAYSOCK` is unset.
- **Preconditions:** Task `s3` landed; `go test ./cmd/mavor/... ./internal/output/...` green. Stop and report on non-cosmetic drift.
- **Tests first:** add `TestSelectOutputRouting` in `cmd/mavor/clipboard_test.go` and `TestRoutingVerdict` in `cmd/mavor/doctor_test.go`:

```go
// cmd/mavor/clipboard_test.go (red test excerpt)
func TestSelectOutputRouting(t *testing.T) {
	cfg := config.Default().Output
	d, _, err := selectOutput(cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := d.(*output.Paste); !ok {
		t.Fatalf("empty rules must return concrete *output.Paste, got %T", d)
	}

	cfg.Rules = []config.OutputRule{
		{AppID: "kitty", PasteChord: "ctrl+shift+v"},
		{AppID: "code", Mode: config.OutputModeCopyOnly},
	}
	d, closeFn, err := selectOutput(cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := d.(*output.RoutingDispatcher); !ok || closeFn == nil {
		t.Fatalf("configured rules must return *output.RoutingDispatcher with closer, got %T close=%v", d, closeFn != nil)
	}
	if err := closeFn(); err != nil {
		t.Fatal(err)
	}
}
```

  Run `go test ./cmd/mavor -run 'TestSelectOutputRouting|TestRoutingVerdict'` (red: `selectOutput` returns `*output.Paste` instead of `*output.RoutingDispatcher`, and `routingVerdict` undefined).
- **Change:**
  - `cmd/mavor/main.go`: extract `buildSingleOutput(cfg config.Output, logger *slog.Logger) (output.Dispatcher, func() error, error)` from `selectOutput` (`~line 404`); in `buildSingleOutput`, use `output.Wayland` directly when `cfg.TypingDelayMS != nil`; in `selectOutput`, validate via `cfg.ValidateMode()`, return `buildSingleOutput` directly when `len(cfg.Rules) == 0`, else return `output.NewRoutingDispatcher(cfg, output.NewSwayInspector(), func(c config.Output) (output.Dispatcher, func() error, error) { return buildSingleOutput(c, logger) }, logger)` with `rd.Close`.
  - `cmd/mavor/doctor.go`:
    - Add helper `effectiveOutputCapabilities(o config.Output) (needsWtype, needsWlCopy, needsWlPaste, needsX11 bool)` covering top-level `o` plus every rule's effective mode; use it in `getMissingTools` (`~line 285`), `checkWtype` (`~line 539`), `checkClipboard` (`~line 553`), and `checkOutput` (`~line 581`).
    - In `runDoctor()` (`~line 76`), load config and append `Check{"Active-window routing", checkOutputRouting}` immediately after `"Output dispatch"` **only when `len(cfg.Output.Rules) > 0`**.
    - Add `checkOutputRouting()` calling `output.NewSwayInspector().FocusedWindow` and delegating to pure `routingVerdict(cfg config.Output, win output.WindowInfo, err error) (bool, string)`.
  - `test/integration/routing_test.go` (new, `//go:build integration`): start headless Sway (`Start(t, Options{Width: 800, Height: 600})`), compile `test/gnome/client/consumer.c` once into `h.XDGRuntime`, launch two instances with titles `"mavor-route-alpha"` and `"mavor-route-beta"`, poll `h.swaymsg("-t", "get_tree")` until both map, set `SWAYSOCK=h.SwaySock`, build `output.NewRoutingDispatcher` with rules matching `"*route-alpha*"` (`paste_chord = "ctrl+shift+v"`) and `"*route-beta*"` (`mode = "copy-only"`) backed by `*output.Mock` instances per effective key, focus each window with `h.swaymsg` and verify `Emit` hits the expected mock, then switch to `"workspace 2"` (empty) and verify `Emit` hits the default mock.
- **Gates:** `just check` and `go test -tags=integration -v ./test/integration -run TestActiveWindowOutputRoutingRealSway`
- **Fences:** `cmd/mavor/main.go`, `cmd/mavor/clipboard_test.go`, `cmd/mavor/doctor.go`, `cmd/mavor/doctor_test.go`, `test/integration/routing_test.go`; do not touch `cmd/mavor/config_cmd.go`, `internal/daemon/`, or `docs/` (tier-3).
- **Commit message:** `feat(output): wire active-window routing into daemon, doctor, and Sway integration suite`
- **Report:** red test output, green `just check` and integration test output, and any tree drift.

### Task s5: Reference docs, user guide, and design ledger update

- **After:** s4
- **Seat:** docs
- **Waits on questions:** none
- **Criteria:**
  - **c1:** `docs/reference/paste-based-output-dispatch.md` replaces the now-false "No active application routing" statement (`~line 263-267`) with the opt-in `[[output.rules]]` contract, adds routing files to `## Where the Code Lives`, and documents `mavor doctor`'s conditional routing check.
  - **c2:** `docs/reference/how-mavor-works.md` documents `RoutingDispatcher` and `WindowInspector` beside `output.Dispatcher`.
  - **c3:** `docs/user-guide.md` documents opt-in `[[output.rules]]` with a concise example under `[output]`.
  - **c4:** `docs/design/active-application-output-routing.md` updates `stage: BUILT` and marks all Decision Ledger `Built` rows as `Yes`; `docs/design/active-application-output-routing-plan.md` updates `stage: BUILT`; `docs/roadmap.md` item 15 is updated or retired consistently.
- **Settled (do not re-open):** Universal dual-buffer `Shift+Insert` remains the unconditional default; `[[output.rules]]` is opt-in with zero built-in heuristics and zero IPC when unconfigured.
- **Preconditions:** Task `s4` landed and `just check` green.
- **Change:**
  - `docs/reference/paste-based-output-dispatch.md`: update `## Diagnostics` (`~line 235`), `## Where the Code Lives` (`~line 248`), and `## What Is Not Here` (`~line 263-267`).
  - `docs/reference/how-mavor-works.md`: update package map (`~line 53`) and `output.Dispatcher` row (`~line 434`).
  - `docs/user-guide.md`: add opt-in `[[output.rules]]` subsection under `[output]` (`~line 70`).
  - `docs/design/active-application-output-routing.md`: update frontmatter `stage: BUILT` and Decision Ledger `Built` column to `Yes`.
  - `docs/design/active-application-output-routing-plan.md`: update frontmatter `stage: BUILT`.
  - `docs/roadmap.md`: review item 15 (`~line 56`).
- **Gates:** `just check` and `just done`
- **Fences:** docs only (`docs/reference/paste-based-output-dispatch.md`, `docs/reference/how-mavor-works.md`, `docs/user-guide.md`, `docs/design/active-application-output-routing*.md`, `docs/roadmap.md`) (tier-3).
- **Commit message:** `docs(output): document opt-in [[output.rules]] active-window routing`
- **Report:** list of updated docs and `just done` output.

## Ships with

- **Unit tests:**
  - `internal/config/config_test.go`: valid `[[output.rules]]` decoding, empty rules staying `nil`, and rejection of every invalid shape (empty matcher, empty override, bad mode, bad chord, chord on non-paste mode, `typing_delay_ms < 1`, `typing_delay_ms` on non-typing mode, `x11` conflict).
  - `internal/output/routing_core_test.go`: `FindFocusedWindow` (Wayland `app_id`, XWayland `window_properties.class`, floating containers, nested trees, unfocused tree, malformed JSON), `MatchGlob` (case-insensitivity, Unicode, `*` across `/`, `?`, empty value), `ResolveEffectiveOutput` (first-match-wins, partial inheritance, empty rules).
  - `internal/output/inspector_sway_test.go`: `SwayInspector` over in-process fake Unix socket (happy path, unfocused tree, 50 ms timeout, >4 MiB cap, truncated header, invalid JSON, unset `$SWAYSOCK`).
  - `internal/output/routing_test.go`: `RoutingDispatcher` empty-text short-circuit, matched dispatch, fallback on no-match / IPC error / unset `$SWAYSOCK`, startup failure cleanup, `Close()` ownership, and `INFO` log omitting window `title`.
  - `cmd/mavor/clipboard_test.go` & `cmd/mavor/doctor_test.go`: `selectOutput` zero-overhead bypass vs `RoutingDispatcher` selection, `routingVerdict` outcomes, and rule-expanded tool requirements.
- **Integration test:** `test/integration/routing_test.go` (`just test-int`) — real headless Sway with two focused GTK4 windows + empty workspace proving live `$SWAYSOCK` IPC routing and default fallback.
- **Docs updated for now-false behavioral claims:** `docs/reference/paste-based-output-dispatch.md` (`~line 263-267` currently claims `mavor` never inspects `app_id`/window class), `docs/reference/how-mavor-works.md`, `docs/user-guide.md`, `docs/design/active-application-output-routing.md`.
- **Surfaces:** `config.toml` `[[output.rules]]`, `mavor config show` (automatically marshals `Rules` when non-empty via `omitempty`), `mavor doctor` conditional `"Active-window routing"` check, daemon `INFO`/`WARN`/`DEBUG` routing logs.
- **Cheap and the implementer's:** internal JSON struct names in `routing_core.go`, deduplication key struct in `routing.go`, and exact wording of `mavor doctor`'s `"Active-window routing"` line (as long as it includes `app_id`/`class` and matched rule index or `default`, and warns when `$SWAYSOCK` is unset).
- **Stop and ask:** if `WindowInspector` needs to support Hyprland or GNOME in v1 (deferred in [`OQ-ROUT2`](active-application-output-routing.md#decision-ledger) and Non-goals), or if built-in default rules/presets are requested (rejected in [`OQ-ROUT1`](active-application-output-routing.md#decision-ledger)).

## Don't

- Don't shell out to `swaymsg` in `SwayInspector` — D3 requires direct i3/Sway binary IPC over `$SWAYSOCK` with zero `PATH` dependency.
- Don't inspect `$SWAYSOCK` or wrap the dispatcher in `RoutingDispatcher` when `len(cfg.Output.Rules) == 0` — D1 requires zero latency and zero error surface for unconfigured users.
- Don't query the focused window at record-start — D2 and §Pure decision core require synchronous inspection inside serialized `Emit` so routing matches the window receiving the text.
- Don't add built-in routing presets, automatic modal-editor title switching, or `Escape`/`i` key synthesis — [`OQ-ROUT1`](active-application-output-routing.md#decision-ledger) forbids heuristics.
- Don't add Kitty remote-control socket transport (`kitty @ send-text`) — D3 and Non-goals exclude it.
- Don't log window `title` at `INFO` level — Failure Modes restricts `title` to `DEBUG` only.
