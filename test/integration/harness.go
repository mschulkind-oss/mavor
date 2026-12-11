//go:build integration || e2e

package integration

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/png"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mschulkind-oss/mavor/internal/audio"
	"github.com/mschulkind-oss/mavor/internal/ipc"
	"github.com/mschulkind-oss/mavor/internal/speech"
)

// Geometry shared by every harness-backed test: the virtual output size,
// the overlay's top margin, and the waybar height it must clear. Declared
// here rather than in a test file because the harness itself writes the
// margin into the daemon config, and the harness builds under both the
// integration and e2e tags.
const (
	testWidth  = 1920
	testHeight = 1080
	// Deliberately not the daemon default (8): a margin larger than the test
	// waybar makes the assertion discriminating. If the overlay were placed
	// from the screen edge rather than below waybar's exclusive zone, this
	// value would put it exactly on waybar's bottom edge and the gap check
	// would fail.
	testTopMargin = 32
	// testPreviewWidth matches config.DefaultPreviewWidth: the harness should
	// exercise the overlay the way a default install runs it.
	testPreviewWidth = 0.5
	testWaybarHeight = 32
)

// Harness drives a headless Sway compositor for tests. Spawn one per test;
// it owns a private XDG_RUNTIME_DIR, a session dbus, and a wlroots headless
// output. Stop() is registered with t.Cleanup so individual tests don't
// need to remember to tear it down.
type Harness struct {
	t           *testing.T
	XDGRuntime  string
	WaylandDisp string
	DBusAddr    string
	SwaySock    string
	AudioSource string // e.g. "mavor-test-foo.monitor"; "" if AudioSink not requested
	ShimDir     string // PATH-prepended dir holding fake whisper-cli, if any
	sinkModule  string

	// ExtraConfig is appended to the config.toml RunDaemon writes, for tests
	// of settings the harness has no opinion about. Set it before RunDaemon.
	// Whole TOML tables, since the base config has already opened several.
	ExtraConfig string

	dbus     *exec.Cmd
	sway     *exec.Cmd
	waybar   *exec.Cmd
	stopOnce sync.Once
	mu       sync.Mutex
}

type Options struct {
	// Width, Height for the virtual output. Defaults to 1920x1080.
	Width, Height int
	// LaunchWaybar starts waybar in the compositor with a minimal config.
	LaunchWaybar bool
	// AudioSink, if non-empty, asks the harness to load a module-null-sink
	// with this name on the host pipewire and route the daemon's parec at
	// its monitor. Cleanup unloads the module on test exit. Use a name
	// unique per test (e.g. "mavor-test-<TestName>") so parallel tests do not
	// step on each other.
	AudioSink string
	// FakeTranscript, if non-empty, shims whisper-cli with a script that
	// writes this text as the transcription sidecar. The real whisper-cli
	// stays untouched on disk; only PATH is altered for the daemon child.
	FakeTranscript string
}

// Start brings up the harness. Returns once the wayland socket is accepting
// connections (the daemon can be started immediately afterward).
func Start(t *testing.T, opts Options) *Harness {
	t.Helper()
	xdg := t.TempDir()
	if err := os.Chmod(xdg, 0o700); err != nil {
		t.Fatal(err)
	}
	return start(t, opts, xdg)
}

// StartWithBar brings up a compositor with waybar on it, which is what the
// overlay tests want: the overlay anchors below the bar's exclusive zone
// rather than at the screen edge, so without a bar the top-margin assertions
// have nothing to clear and would pass on a broken placement.
//
// These tests shared one process-wide compositor until the overlay stopped
// being a GTK client. GTK could be initialized only once per process and its
// main loop could not outlive the compositor, so one application and one
// compositor per process was the only combination that worked. The overlay is
// a hand-written Wayland client now: it opens a connection per overlay, and
// since it rebuilds after a compositor restart it outlives one on purpose.
// Neither constraint survives, so each test gets its own compositor and the
// isolation that comes with it.
func StartWithBar(t *testing.T) *Harness {
	t.Helper()
	return Start(t, Options{Width: testWidth, Height: testHeight, LaunchWaybar: true})
}

// start brings up the compositor in the given runtime directory. Split out of
// Start so a caller can own a runtime directory it created itself.
func start(t *testing.T, opts Options, xdg string) *Harness {
	t.Helper()
	if opts.Width == 0 {
		opts.Width = 1920
	}
	if opts.Height == 0 {
		opts.Height = 1080
	}

	h := &Harness{t: t, XDGRuntime: xdg}
	// Register before fallible startup. LIFO teardown keeps logs attached until
	// children are reaped, then detaches late logger writes before TempDir removal.
	t.Cleanup(h.detach)
	t.Cleanup(h.Stop)

	h.startDBus()
	h.startSway(opts)
	h.waitForWayland()
	h.configureOutput(opts.Width, opts.Height)
	if opts.LaunchWaybar {
		h.startWaybar()
	}
	if opts.AudioSink != "" {
		h.loadNullSink(opts.AudioSink)
	} else {
		h.installParecShim()
	}
	if opts.FakeTranscript != "" {
		h.installWhisperShim(opts.FakeTranscript)
	}
	return h
}

func (h *Harness) startDBus() {
	conf, err := findDBusSessionConf()
	if err != nil {
		h.t.Fatal(err)
	}
	cmd := exec.Command("dbus-daemon", "--config-file="+conf, "--print-address", "--nofork")
	cmd.Env = append(os.Environ(), "XDG_RUNTIME_DIR="+h.XDGRuntime)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		h.t.Fatal(err)
	}
	cmd.Stderr = testLogger{prefix: "dbus", h: h}
	if err := cmd.Start(); err != nil {
		h.t.Fatalf("dbus-daemon: %v", err)
	}
	h.dbus = cmd
	addrCh := make(chan string, 1)
	go func() {
		buf := make([]byte, 4096)
		n, _ := stdout.Read(buf)
		addrCh <- strings.TrimSpace(string(buf[:n]))
	}()
	select {
	case addr := <-addrCh:
		if addr == "" {
			h.t.Fatal("dbus-daemon produced no address")
		}
		h.DBusAddr = addr
	case <-time.After(2 * time.Second):
		_ = cmd.Process.Kill()
		h.t.Fatal("dbus-daemon did not print address within 2s")
	}
}

func (h *Harness) startSway(opts Options) {
	confPath := filepath.Join(h.XDGRuntime, "sway.conf")
	// The backdrop is set HERE, in the config sway reads at startup, rather
	// than by swaymsg afterwards. Issued as a command it needs swaybg to be
	// running and reachable, and when that quietly does not happen the
	// desktop keeps sway's own default of #3F3F3F — dark enough to look
	// deliberate, bright enough that every "is anything drawn" assertion in
	// this package counts the whole screen. In the config it is sway's job.
	body := fmt.Sprintf("output HEADLESS-1 mode %dx%d\n", opts.Width, opts.Height)
	body += "output HEADLESS-1 bg #000000 solid_color\n"
	if err := os.WriteFile(confPath, []byte(body), 0o644); err != nil {
		h.t.Fatal(err)
	}
	cmd := exec.Command("sway", "--config", confPath)
	cmd.Env = append(os.Environ(),
		"XDG_RUNTIME_DIR="+h.XDGRuntime,
		"DBUS_SESSION_BUS_ADDRESS="+h.DBusAddr,
		"WLR_BACKENDS=headless",
		"WLR_LIBINPUT_NO_DEVICES=1",
		"WLR_RENDERER=pixman",
		"WLR_HEADLESS_OUTPUTS=1",
	)
	cmd.Stdout = testLogger{prefix: "sway", h: h}
	cmd.Stderr = testLogger{prefix: "sway", h: h}
	if err := cmd.Start(); err != nil {
		h.t.Fatalf("sway: %v", err)
	}
	h.sway = cmd
}

// RestartCompositor kills sway and brings a new one up on the SAME Wayland
// socket name, which is what a compositor crash and restart looks like to a
// client whose WAYLAND_DISPLAY was fixed when it was spawned.
//
// The stale socket and lock file are removed first. wlroots takes the lowest
// free wayland-N, so leaving them behind gets the replacement wayland-2 and
// the daemon under test would be reconnecting to a name nobody is listening
// on — a passing test that proved the opposite of what it claimed. The name
// is asserted rather than assumed for the same reason.
//
// Waybar is killed and not replaced: the tests that restart a compositor are
// about the overlay's own connection, and a bar that came back at a different
// time would only add a variable.
func (h *Harness) RestartCompositor(opts Options) {
	h.t.Helper()
	was := h.WaylandDisp

	for _, p := range []*exec.Cmd{h.waybar, h.sway} {
		if p != nil && p.Process != nil {
			_ = p.Process.Kill()
			_, _ = p.Process.Wait()
		}
	}
	h.waybar = nil

	entries, _ := os.ReadDir(h.XDGRuntime)
	for _, e := range entries {
		n := e.Name()
		if strings.HasPrefix(n, "wayland-") || strings.HasPrefix(n, "sway-ipc.") {
			_ = os.Remove(filepath.Join(h.XDGRuntime, n))
		}
	}

	h.startSway(opts)
	h.waitForWayland()
	if h.WaylandDisp != was {
		h.t.Fatalf("restarted compositor took socket %q, not %q: a client holding the old name "+
			"would be reconnecting to nothing and the test would prove nothing",
			h.WaylandDisp, was)
	}
	h.configureOutput(opts.Width, opts.Height)
}

func (h *Harness) waitForWayland() {
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		entries, _ := os.ReadDir(h.XDGRuntime)
		for _, e := range entries {
			if strings.HasPrefix(e.Name(), "wayland-") && !strings.HasSuffix(e.Name(), ".lock") {
				h.WaylandDisp = e.Name()
				goto found
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	h.t.Fatal("wayland socket never appeared")
found:
	// Sway writes its IPC socket alongside the Wayland one. Wait briefly for
	// it so swaymsg calls succeed, then probe get_outputs until HEADLESS-1 is
	// registered — Sway creates the socket before its event loop and headless
	// output are ready, so an immediate swaymsg after globbing can fail.
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		matches, _ := filepath.Glob(filepath.Join(h.XDGRuntime, "sway-ipc.*.sock"))
		if len(matches) > 0 {
			h.SwaySock = matches[0]
			readyCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			err := waitSwayIPCReady(readyCtx, 50*time.Millisecond, func(ctx context.Context) ([]byte, error) {
				probeCtx, probeCancel := context.WithTimeout(ctx, 2*time.Second)
				defer probeCancel()
				return h.desktopCommand(probeCtx, "swaymsg", "-t", "get_outputs")
			})
			cancel()
			if err != nil {
				h.t.Fatalf("swaymsg -t get_outputs readiness: %v", err)
			}
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	h.t.Fatal("sway IPC socket never appeared")
}

func formatCmdErr(out []byte, err error) string {
	var parts []string
	if s := strings.TrimSpace(string(out)); s != "" {
		parts = append(parts, s)
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		if s := strings.TrimSpace(string(exitErr.Stderr)); s != "" {
			parts = append(parts, s)
		}
	}
	return strings.Join(parts, "; ")
}

func waitSwayIPCReady(ctx context.Context, interval time.Duration, probe func(context.Context) ([]byte, error)) error {
	var last error
	for {
		out, err := probe(ctx)
		if err == nil {
			if strings.Contains(string(out), `"HEADLESS-1"`) {
				return nil
			}
			last = errors.New("HEADLESS-1 output not yet listed")
		} else if detail := formatCmdErr(out, err); detail != "" {
			last = fmt.Errorf("%w (%s)", err, detail)
		} else {
			last = err
		}
		timer := time.NewTimer(interval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return fmt.Errorf("%w (last probe: %v)", ctx.Err(), last)
		case <-timer.C:
		}
	}
}

func (h *Harness) configureOutput(w, hpx int) {
	// Tell sway the output's mode again now that the compositor is up. The
	// inline `output HEADLESS-1 ...` directive applies when the output is
	// first discovered; for headless backends we sometimes need to re-issue.
	h.swaymsg(fmt.Sprintf("output HEADLESS-1 mode %dx%d", w, hpx))

	// Pin the backdrop to black.
	//
	// Every screenshot assertion here works by counting lit pixels against
	// the desktop behind them, and sway's DEFAULT backdrop is a light grey.
	// On a machine where it happens to be black the tests pass; on GitHub's
	// runner the same screenshot came back with 2,012,676 of 2,073,600 pixels
	// "lit" and every one of those assertions was meaningless.
	//
	// Fixing the background is better than teaching each test to subtract
	// one: it makes the two environments produce the same pixels, which is
	// the only reason to trust a screenshot taken in either.
	// Re-issued for the same reason the mode is: a headless output is
	// sometimes reconfigured after the compositor comes up. Harmless when the
	// config already took.
	h.swaymsg("output HEADLESS-1 bg #000000 solid_color")
	h.requireDarkBackdrop()
}

// requireDarkBackdrop proves the backdrop really is dark before any test
// counts pixels against it.
//
// Without this the failure is silent and awful: a light desktop makes every
// screenshot assertion pass or fail on the wallpaper rather than on the
// overlay, and the test names still claim to be about the overlay. Better to
// refuse to run than to report a green suite that checked nothing.
func (h *Harness) requireDarkBackdrop() {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := waitDarkBackdrop(ctx, 50*time.Millisecond, func() ([]byte, error) {
		return h.desktopCommand(ctx, "grim", "-o", "HEADLESS-1", "-")
	}); err != nil {
		h.t.Fatalf("integration: backdrop readiness: %v", err)
	}
}

func darkBackdrop(img image.Image) error {
	// Bottom-left is clear: the HUD and optional bar are top-anchored.
	b := img.Bounds()
	r, g, bl, _ := img.At(b.Min.X+2, b.Max.Y-2).RGBA()
	if r>>8 > 40 || g>>8 > 40 || bl>>8 > 40 {
		return fmt.Errorf("desktop backdrop is (%d,%d,%d), not dark; every screenshot assertion counts lit pixels against it. Is swaybg installed?", r>>8, g>>8, bl>>8)
	}
	return nil
}

func waitDarkBackdrop(ctx context.Context, interval time.Duration, capture func() ([]byte, error)) error {
	var last error
	for {
		raw, err := capture()
		if err == nil {
			var img image.Image
			img, err = png.Decode(bytes.NewReader(raw))
			if err == nil {
				err = darkBackdrop(img)
			}
		}
		if err == nil {
			return nil
		}
		last = err
		timer := time.NewTimer(interval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return fmt.Errorf("%w (last frame: %v)", ctx.Err(), last)
		case <-timer.C:
		}
	}
}

// Context bounds desktop IPC/capture, including inherited output pipes.
func (h *Harness) desktopCommand(ctx context.Context, name string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.WaitDelay = 100 * time.Millisecond
	cmd.Env = append(os.Environ(), h.Env()...)
	cmd.Env = append(cmd.Env, "SWAYSOCK="+h.SwaySock)
	return cmd.Output()
}

func (h *Harness) startWaybar() {
	confDir := filepath.Join(h.XDGRuntime, "waybar")
	if err := os.MkdirAll(confDir, 0o755); err != nil {
		h.t.Fatal(err)
	}
	// Minimal waybar: top-anchored bar, one text module so it has visible
	// content for screenshot-based assertions.
	conf := `{"layer":"top","position":"top","height":32,"modules-left":["custom/label"],
  "custom/label":{"format":"WAYBAR-TEST","exec":"echo WAYBAR-TEST"}}`
	style := `* { background: #222; color: #fff; font: 14px sans-serif; padding: 0 8px; }`
	if err := os.WriteFile(filepath.Join(confDir, "config"), []byte(conf), 0o644); err != nil {
		h.t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(confDir, "style.css"), []byte(style), 0o644); err != nil {
		h.t.Fatal(err)
	}
	cmd := exec.Command("waybar", "-c", filepath.Join(confDir, "config"),
		"-s", filepath.Join(confDir, "style.css"))
	cmd.Env = append(os.Environ(),
		"XDG_RUNTIME_DIR="+h.XDGRuntime,
		"WAYLAND_DISPLAY="+h.WaylandDisp,
		"DBUS_SESSION_BUS_ADDRESS="+h.DBusAddr,
	)
	cmd.Stdout = testLogger{prefix: "waybar", h: h}
	cmd.Stderr = testLogger{prefix: "waybar", h: h}
	if err := cmd.Start(); err != nil {
		h.t.Fatalf("waybar: %v", err)
	}
	h.waybar = cmd
	// Give waybar a moment to register on the layer.
	time.Sleep(300 * time.Millisecond)
}

// adopt points the harness's logging and failure reporting at the test that
// is running now. The shared compositor outlives any single test, and calling
// Fatal on a finished test panics.
func (h *Harness) adopt(t *testing.T) {
	h.mu.Lock()
	h.t = t
	h.mu.Unlock()
}

// detach releases the harness from any test. Subprocess output after this
// point goes to stderr rather than panicking a finished test.
func (h *Harness) detach() { h.adopt(nil) }

// test returns the test currently owning the harness.
func (h *Harness) test() *testing.T {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.t
}

// Stop tears down the compositor and supporting processes. Safe to call more
// than once.
func (h *Harness) Stop() {
	h.stopOnce.Do(func() {
		// Unload the host pipewire null-sink BEFORE killing dbus/sway so
		// pactl can still reach the host daemon.
		if h.sinkModule != "" {
			cmd := exec.Command("pactl", "unload-module", h.sinkModule)
			_ = cmd.Run()
		}
		for _, p := range []*exec.Cmd{h.waybar, h.sway, h.dbus} {
			if p != nil && p.Process != nil {
				_ = p.Process.Kill()
			}
		}
		for _, p := range []*exec.Cmd{h.waybar, h.sway, h.dbus} {
			if p != nil {
				_, _ = p.Process.Wait()
			}
		}
	})
}

func (h *Harness) loadNullSink(name string) {
	// A reachable PulseAudio/PipeWire server is an environment prerequisite,
	// not something this repo controls. Containers routinely have none, and a
	// hard failure there reads like a code regression — skip instead, loudly.
	if out, err := exec.Command("pactl", "info").CombinedOutput(); err != nil {
		h.t.Skipf("no reachable PulseAudio/PipeWire server, skipping audio test: %v (%s)",
			err, strings.TrimSpace(string(out)))
	}

	cmd := exec.Command("pactl", "load-module", "module-null-sink",
		"sink_name="+name,
		"sink_properties=device.description="+name,
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		h.t.Fatalf("pactl load-module: %v (%s)", err, out)
	}
	h.sinkModule = strings.TrimSpace(string(out))
	h.AudioSource = name + ".monitor"
	// pipewire publishes the new node asynchronously; wait briefly for the
	// monitor source to appear so parec can target it.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		listCmd := exec.Command("pactl", "list", "short", "sources")
		if listOut, err := listCmd.Output(); err == nil && strings.Contains(string(listOut), h.AudioSource) {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	h.t.Skipf("audio source %s did not appear; the audio server is not usable here", h.AudioSource)
}

// installWhisperShim drops a fake whisper-cli into a PATH-prepended dir so
// the daemon's transcribe step is deterministic without bypassing the real
// speech.WhisperCli code path. The script writes the configured transcript to
// the sidecar file the daemon expects (-otxt).
func (h *Harness) installWhisperShim(transcript string) {
	dir := filepath.Join(h.XDGRuntime, "shims")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		h.t.Fatal(err)
	}
	script := `#!/bin/sh
# Fake whisper-cli for integration tests. Mimics ` + "`" + `whisper-cli -otxt` + "`" + `:
# expects to find the WAV path after a -f flag and writes <wav>.txt next to it.
wav=
while [ "$#" -gt 0 ]; do
  if [ "$1" = "-f" ]; then wav="$2"; shift 2; continue; fi
  shift
done
[ -z "$wav" ] && { echo "fake whisper-cli: missing -f" >&2; exit 1; }
printf '%s\n' ` + shellQuote(transcript) + ` > "${wav}.txt"
`
	dest := filepath.Join(dir, "whisper-cli")
	if err := os.WriteFile(dest, []byte(script), 0o755); err != nil {
		h.t.Fatal(err)
	}
	h.ShimDir = dir
}

// installParecShim drops a fake parec into the PATH-prepended shim dir for
// tests that do not request a real AudioSink. It writes a valid 100ms silent
// 16kHz mono s16le WAV to the output path and stays alive until SIGINT/SIGTERM
// so the daemon stays in recording state without a PulseAudio/PipeWire server.
func (h *Harness) installParecShim() {
	dir := filepath.Join(h.XDGRuntime, "shims")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		h.t.Fatal(err)
	}
	silenceWav := filepath.Join(dir, "silence.wav")
	if err := audio.WriteWAV(silenceWav, make([]int16, 1600), 16000); err != nil {
		h.t.Fatal(err)
	}
	script := `#!/bin/sh
# Fake parec for integration tests that do not request a real AudioSink.
out=
for arg in "$@"; do
  case "$arg" in
    -*) ;;
    *) out="$arg" ;;
  esac
done
[ -z "$out" ] && { echo "fake parec: missing output path" >&2; exit 1; }
child=
trap '[ -n "$child" ] && kill "$child" 2>/dev/null; exit 0' INT TERM
cp ` + shellQuote(silenceWav) + ` "$out"
while :; do
  sleep 1 &
  child=$!
  wait "$child"
done
`
	dest := filepath.Join(dir, "parec")
	if err := os.WriteFile(dest, []byte(script), 0o755); err != nil {
		h.t.Fatal(err)
	}
	h.ShimDir = dir
}

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// Env returns the env-var slice to pass to a subprocess that should talk to
// this harness's compositor (the daemon).
func (h *Harness) Env() []string {
	return []string{
		"XDG_RUNTIME_DIR=" + h.XDGRuntime,
		"WAYLAND_DISPLAY=" + h.WaylandDisp,
		"DBUS_SESSION_BUS_ADDRESS=" + h.DBusAddr,
		"GDK_BACKEND=wayland",
	}
}

// swaymsg sends a single IPC command and returns the response body.
func (h *Harness) swaymsg(args ...string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := h.desktopCommand(ctx, "swaymsg", args...)
	if err != nil {
		h.t.Fatalf("swaymsg %v: %v (%s)", args, err, formatCmdErr(out, err))
	}
	return string(out)
}

// Grim takes a screenshot of HEADLESS-1 and returns the PNG bytes.
func (h *Harness) Grim() []byte {
	return h.grim("HEADLESS-1")
}

func (h *Harness) grim(output string) []byte {
	cmd := exec.Command("grim", "-o", output, "-")
	cmd.Env = append(os.Environ(), "XDG_RUNTIME_DIR="+h.XDGRuntime, "WAYLAND_DISPLAY="+h.WaylandDisp)
	out, err := cmd.Output()
	if err != nil {
		h.t.Fatalf("grim: %v", err)
	}
	return out
}

// WlPaste returns the current clipboard contents.
func (h *Harness) WlPaste() string {
	cmd := exec.Command("wl-paste", "--no-newline")
	cmd.Env = append(os.Environ(), "XDG_RUNTIME_DIR="+h.XDGRuntime, "WAYLAND_DISPLAY="+h.WaylandDisp)
	out, err := cmd.Output()
	if err != nil {
		h.t.Fatalf("wl-paste: %v", err)
	}
	return string(out)
}

// RunDaemon spawns the mavor binary as a child of the harness and returns the
// daemon's socket path plus a teardown closure. modelName is a whisper
// catalog name (e.g. "whisper-tiny.en"); the stub file is written to the path
// speech.WhisperModelPath gives for it, which is upstream's. If a real
// model file isn't already at the expected path, a stub and empty-transcript
// whisper-cli shim are installed so lifecycle tests do not depend on silence
// filtering to avoid inference. An explicitly configured transcript shim is
// preserved; tests that need real transcription must arrange for a real model.
func (h *Harness) RunDaemon(ctx context.Context, binary, modelName string, extraEnv ...string) (socket string, stop func()) {
	socket = filepath.Join(h.XDGRuntime, "mavor.sock")
	modelDir := filepath.Join(h.XDGRuntime, "cache", "mavor", "models")
	modelPath := speech.WhisperModelPath(modelDir, modelName)
	if err := os.MkdirAll(modelDir, 0o755); err != nil {
		h.t.Fatal(err)
	}
	if _, err := os.Stat(modelPath); err != nil {
		if err := os.WriteFile(modelPath, []byte("stub"), 0o644); err != nil {
			h.t.Fatal(err)
		}
		if h.ShimDir == "" {
			h.installWhisperShim("")
		} else if _, err := os.Stat(filepath.Join(h.ShimDir, "whisper-cli")); err != nil {
			h.installWhisperShim("")
		}
	}

	cfgDir := filepath.Join(h.XDGRuntime, "config", "mavor")
	if err := os.MkdirAll(cfgDir, 0o755); err != nil {
		h.t.Fatal(err)
	}
	// placement = "subprocess" because the harness shims whisper-cli, not
	// whisper-server: the default placement for a whisper model is a warm
	// supervised server, and there is no fake one to supervise.
	cfg := fmt.Sprintf("model = %q\n\n[overlay]\ntop_margin = %d\n\n[advanced]\nplacement = \"subprocess\"\n\n[paths]\nmodels = %q\nsocket = %q\n",
		modelName, testTopMargin, modelDir, socket)
	if h.ExtraConfig != "" {
		cfg += "\n" + h.ExtraConfig + "\n"
	}
	if err := os.WriteFile(filepath.Join(cfgDir, "config.toml"), []byte(cfg), 0o644); err != nil {
		h.t.Fatal(err)
	}

	cmd := exec.CommandContext(ctx, binary, "daemon", "-v")
	env := append([]string{}, h.Env()...)
	env = append(env,
		"XDG_CACHE_HOME="+filepath.Join(h.XDGRuntime, "cache"),
		"XDG_CONFIG_HOME="+filepath.Join(h.XDGRuntime, "config"),
	)
	if h.AudioSource != "" {
		env = append(env, "PULSE_SOURCE="+h.AudioSource)
	}
	env = append(env, extraEnv...)
	base := os.Environ()
	if h.ShimDir != "" {
		// Prepend the shim dir so the daemon picks up the fake whisper-cli
		// without disturbing the rest of the inherited PATH.
		for i, kv := range base {
			if strings.HasPrefix(kv, "PATH=") {
				base[i] = "PATH=" + h.ShimDir + ":" + kv[len("PATH="):]
				break
			}
		}
	}
	cmd.Env = append(base, env...)
	cmd.Stdout = testLogger{prefix: "mavor", h: h}
	cmd.Stderr = testLogger{prefix: "mavor", h: h}
	if err := cmd.Start(); err != nil {
		h.t.Fatalf("mavor daemon: %v", err)
	}
	var stopOnce sync.Once
	stop = func() {
		stopOnce.Do(func() {
			_ = cmd.Process.Signal(os.Interrupt)
			// Wait also joins stdout/stderr forwarding before TempDir cleanup.
			_ = cmd.Wait()
		})
	}
	h.t.Cleanup(stop)
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(socket); err == nil {
			return socket, stop
		}
		time.Sleep(20 * time.Millisecond)
	}
	h.t.Fatalf("daemon socket %s never appeared", socket)
	return socket, stop
}

// ShowOverlay toggles the daemon into recording, which is what puts the
// overlay on screen, and waits for the state to land before returning.
func (h *Harness) ShowOverlay(socket string) {
	h.t.Helper()
	if _, err := ipc.Send(socket, ipc.Request{Action: "toggle"}, 2*time.Second); err != nil {
		h.t.Fatalf("toggle: %v", err)
	}
	h.WaitForState(socket, "recording")
}

// HideOverlay returns the daemon to idle.
func (h *Harness) HideOverlay(socket string) {
	h.t.Helper()
	if _, err := ipc.Send(socket, ipc.Request{Action: "stop"}, 2*time.Second); err != nil {
		h.t.Fatalf("stop: %v", err)
	}
	h.WaitForState(socket, "idle")
}

// DaemonState reports the daemon's current FSM state, or an error if it is not
// answering. Tests that pull the compositor out from under the daemon use it
// to separate "the overlay stopped drawing" from "the daemon died", which look
// identical in a screenshot.
func (h *Harness) DaemonState(socket string) (string, error) {
	r, err := ipc.Send(socket, ipc.Request{Action: "status"}, 2*time.Second)
	if err != nil {
		return "", err
	}
	return r.State, nil
}

// WaitForState blocks until the daemon reports want, and fails the test if it
// never does.
func (h *Harness) WaitForState(socket, want string) {
	h.t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	var last string
	for time.Now().Before(deadline) {
		got, err := h.DaemonState(socket)
		if err == nil {
			if got == want {
				return
			}
			last = got
		}
		time.Sleep(20 * time.Millisecond)
	}
	h.t.Fatalf("daemon never reached %q (last seen %q)", want, last)
}

func findDBusSessionConf() (string, error) {
	// The nix store path is fastest here; the FHS locations are what a CI
	// runner and most distributions have.
	//
	// /usr/share/dbus-1/session.conf is where Debian and Ubuntu keep it —
	// /etc/dbus-1 holds only drop-ins there, so searching /etc alone finds
	// nothing and the whole suite fails before the compositor starts. That is
	// exactly how this first ran on GitHub.
	candidates := []string{
		"/etc/dbus-1/session.conf",
		"/usr/share/dbus-1/session.conf",
	}
	// Globbing /nix/store/*-dbus-*/share/dbus-1/session.conf
	if matches, _ := filepath.Glob("/nix/store/*-dbus-*/share/dbus-1/session.conf"); len(matches) > 0 {
		candidates = append([]string{matches[0]}, candidates...)
	}
	for _, c := range candidates {
		if b, err := os.ReadFile(c); err == nil && strings.Contains(string(b), "<listen>") {
			return c, nil
		}
	}
	return "", errors.New("integration: no usable dbus session.conf with <listen> found")
}

// testLogger pipes a subprocess stdout/stderr into testing.T.Log so output is
// captured per test and emitted on failure.
//
// It resolves the test on every write rather than capturing one, because the
// shared compositor outlives any single test: its sway and waybar keep writing
// after the test that started them has finished, and Logf on a completed test
// panics. Once no test owns the harness, output goes to stderr instead.
type testLogger struct {
	prefix string
	h      *Harness
}

func (l testLogger) Write(p []byte) (int, error) {
	t := l.h.test()
	for _, line := range strings.Split(strings.TrimRight(string(p), "\n"), "\n") {
		if t == nil {
			fmt.Fprintf(os.Stderr, "[%s] %s\n", l.prefix, line)
			continue
		}
		t.Logf("[%s] %s", l.prefix, line)
	}
	return len(p), nil
}

var _ io.Writer = testLogger{}

// sanitize turns a test name into a string usable as a PipeWire node name.
func sanitize(s string) string {
	return strings.NewReplacer("/", "-", " ", "-", ":", "-").Replace(s)
}

// pipeAudio plays a short generated tone INTO the null sink so parec
// (capturing from <sink>.monitor) records non-empty data. Uses paplay over
// the PulseAudio protocol — pw-cat would need the PipeWire native socket
// which is not always exposed inside a container.
func pipeAudio(t *testing.T, h *Harness, sinkName string) {
	t.Helper()
	wavPath := h.XDGRuntime + "/inject.wav"
	gen := exec.Command("ffmpeg", "-nostats", "-loglevel", "error", "-y",
		"-f", "lavfi", "-i", "sine=frequency=440:duration=0.5",
		"-ar", "48000", "-ac", "2", "-f", "wav", wavPath,
	)
	if out, err := gen.CombinedOutput(); err != nil {
		t.Fatalf("ffmpeg synth: %v (%s)", err, out)
	}
	play := exec.Command("paplay", "--device="+sinkName, wavPath)
	if out, err := play.CombinedOutput(); err != nil {
		t.Fatalf("paplay: %v (%s)", err, out)
	}
}
