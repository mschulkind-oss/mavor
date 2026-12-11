package main

import (
	"github.com/spf13/cobra"

	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"

	"github.com/mschulkind-oss/mavor/internal/config"
	toml "github.com/pelletier/go-toml/v2"
)

// defaultConfigTemplate renders the file `mavor config init` scaffolds.
//
// It is generated from config.Default() rather than written out a second
// time. The two used to be separate literals and drifted — a user who ran
// `config init` got a different mode, a different ducking setting and a
// different top margin from a user who did not — which is the bug this
// generator exists to make impossible. A test parses the output and asserts
// it is exactly config.Default().
//
// Every value it prints therefore comes from d. The commented-out lines are
// documentation, not settings: deleting one changes nothing, because the
// value beside it is already the default.
func defaultConfigTemplate() string {
	d := config.Default()
	return fmt.Sprintf(`# ~/.config/mavor/config.toml
#
# Every value has a working default; delete a line to get it back.
# Run `+"`mavor doctor`"+` after editing — it checks each setting against this
# machine and reports what the daemon will actually do with it.

# The model that produces your text. `+"`mavor models list`"+` shows every choice
# with its size, speed and accuracy, and marks what is installed.
model = %q

[preview]
# Text in the overlay while you speak. The final text always comes from
# `+"`model`"+`, typed once when you release the key. The preview types nothing.
enabled = %t

# Where the preview text comes from.
#   "auto"       — read `+"`model`"+` directly if it decodes as you speak;
#                  otherwise run a small streaming model alongside it;
#                  otherwise fall back to "phrases"
#   "phrases"    — no second model: re-transcribe with `+"`model`"+` at each
#                  pause. Cheaper, slower, and prone to filling silence
#                  with words you did not say
#   <model name> — run that model alongside as the preview source
source = %q

# "phrases" only: how long a pause ends a phrase, and how much speech a
# phrase needs before a pause can end it.
# pause_ms = %d
# min_phrase_ms = %d

[ducking]
# Lower other audio while recording.
enabled = %t
volume = %-25q# "0%%" mutes; "25%%" merely lowers
# apps = ["spotify", "firefox"]   # only these; the default is every stream
# sink = ""                       # a specific output, not the default one

# Mute a network device over OSC while recording. Separate from the volume
# ducking above because it reaches somewhere pactl cannot: a mixer like a
# Behringer XR18 is a box on the network with its own monitor mix, so what
# plays through it never touches PipeWire. Either, both, or neither.
[ducking.osc]
enabled = %t
# address     = "192.168.1.6"          # the device's IP. Required; make it static
# port        = %-6d               # X Air's OSC port; an X32 or M32 uses 10023
# paths       = ["/ch/15/mix/on"]      # the parameters to mute. A linked
#                                      # stereo pair moves together, so one
#                                      # path mutes both — list both anyway
#                                      # and it still works if you unlink them.
# muted_value = %-6d               # what to write to them; 1 restores on an X Air
# timeout_ms  = %-6d               # how long to wait for the device to report
#                                      # what they were. A path that does not
#                                      # answer is left alone rather than guessed at.

[vocabulary]
# Words the model gets wrong: names, jargon, commands. whisper models take
# these as a prompt; transducer models (parakeet, zipformer) boost them
# while decoding. Other models cannot use them and `+"`mavor doctor`"+` says so.
# words = ["mavor", "wlroots", "Schulkind"]
# file  = "~/.config/mavor/vocabulary.txt"   # one phrase per line
# boost = %s   # transducers only. 1.5 to 3.0 is the useful range; higher
#               # makes these words appear where they were not said.

[logging]
# Debug-level detail: overlay surface sizes and repaint timings, preview
# chunk cadence and text growth, how long each stage of a dictation took,
# and a reading of the machine around each dictation — host load, the
# GPU's utilization and memory, and where the model's weights sit. Noisy
# — the preview alone logs on a 30 ms tick — so it is off until something
# is wrong. `+"`mavor daemon -v`"+` does the same for one run.
# Output goes wherever paths.log points.
verbose = %t

[output]
# What happens to a finished transcript, and to what was on the clipboard
# before it. One key, six outcomes:
#   "paste-leave-transcript" (default) — paste it in; the transcript stays
#                        on the clipboard, replacing what was there, so a
#                        paste that landed wrong is one Ctrl+V from recovery
#   "paste-restore-previous" — paste it in; your previous clipboard and
#                        primary selections are put back afterward. Timed:
#                        a slow application can still read the old text
#   "paste-clear"        — paste it in; both selections are then cleared.
#                        Timed like restore, but a slow application pastes
#                        nothing rather than the previous text
#   "type-only"          — type keystrokes; the clipboard is never touched
#   "type-leave-transcript" — type keystrokes; the transcript also stays on
#                        the clipboard, replacing what was there
#   "copy-only"          — no typing or pasting; the transcript is copied
#                        and you paste it manually
mode = %q

# Copy-only backend: "wayland" (wl-copy, default) or "x11" (xclip/XWayland).
# x11 requires mode="copy-only", DISPLAY and X11 authorization.
clipboard_backend = %q

# Keystroke chord synthesized to trigger a paste in the paste modes.
# paste_chord = %q
# copy_command = []  # paste-modes helper override; ignored by copy-only.

# Pause wtype leaves between keystrokes, in whole milliseconds. Unset is
# the FASTEST setting — measured at 4.14 ms/char with no delay, 5.17 with
# "-d 1", 9.21 with "-d 5" — because wtype's own default sleep is zero and
# this can only add to it. Set it only to slow typing down for an app that
# drops synthetic keystrokes when they arrive too fast.
# typing_delay_ms = 1

[overlay]
top_margin = %d   # px below the top of the usable area, under your bar

# The live preview is one line showing the tail of what you have said, capped
# to this fraction of the screen width. Without a cap a long dictation grows
# the overlay past the screen edge, and every resize re-centres it, so it
# walks sideways while you speak.
preview_width = %v

# Advanced choices. Override automatic settings only if `+"`mavor doctor`"+` gives you a reason to.
[advanced]
# final_mode = %q # "auto" (default: "segments" for offline models,
#                        # "streaming" for native streaming models),
#                        # "after-stop", "streaming", or "segments".
# silence_filter = %t # opt into final-recording rejection by energy/preview
#                        # evidence; does not change preview pauses or chunking.
# placement = %q     # "auto", or "subprocess" for whisper models
# server = "http://…"    # send audio to a whisper server you run instead
# threads = %-12d # default: this machine's physical core count
# gpu = %q           # "auto" or "off". whisper only — sherpa models
#                        # run on the CPU whatever this says.
# cpu_fallback = %t # disabled by default; set true to allow one CPU retry
#                        # after a local GPU server failure (may be very slow).
# chunking = %q      # "auto", "vad", "overlap", or "off". whisper only —
#                        # segments audio >28s to avoid 30s window truncation.

[paths]
# models = %q
# log    = %q
# socket = %q
`,
		d.Model,
		d.Preview.Enabled,
		d.Preview.Source,
		d.Preview.PauseMS,
		d.Preview.MinPhraseMS,
		d.Ducking.Enabled,
		d.Ducking.Volume,
		d.Ducking.OSC.Enabled,
		d.Ducking.OSC.Port,
		d.Ducking.OSC.MutedValue,
		d.Ducking.OSC.TimeoutMS,
		strconv.FormatFloat(float64(d.Vocabulary.Boost), 'f', -1, 32),
		d.Logging.Verbose,
		d.Output.Mode,
		d.Output.ClipboardBackend,
		d.Output.PasteChord,
		d.Overlay.TopMargin,
		d.Overlay.PreviewWidth,
		d.Advanced.FinalMode,
		d.Advanced.SilenceFilter,
		d.Advanced.Placement,
		d.Advanced.Threads,
		d.Advanced.GPU,
		d.Advanced.CPUFallback,
		d.Advanced.Chunking,
		d.Paths.Models,
		d.Paths.Log,
		d.Paths.Socket,
	)
}

func newConfigCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "config",
		Short: "initialize or inspect ~/.config/mavor/config.toml",
		Args:  cobra.NoArgs,
		// Bare `mavor config` prints the resolved configuration, which is what
		// it did before subcommands existed and what people have in their notes.
		RunE: func(_ *cobra.Command, _ []string) error { return runConfigShow() },
	}

	var force bool
	initCmd := &cobra.Command{
		Use:   "init",
		Short: "create the default configuration file",
		Args:  cobra.NoArgs,
		RunE:  func(_ *cobra.Command, _ []string) error { return runConfigInit(force) },
	}
	initCmd.Flags().BoolVarP(&force, "force", "f", false, "overwrite an existing configuration file")

	cmd.AddCommand(
		initCmd,
		&cobra.Command{
			Use:   "show",
			Short: "print the current resolved configuration",
			Args:  cobra.NoArgs,
			RunE:  func(_ *cobra.Command, _ []string) error { return runConfigShow() },
		},
		&cobra.Command{
			Use:   "path",
			Short: "print the path to the configuration file",
			Args:  cobra.NoArgs,
			RunE: func(_ *cobra.Command, _ []string) error {
				fmt.Println(config.Path())
				return nil
			},
		},
	)
	return cmd
}

func runConfigInit(force bool) error {
	p := config.Path()
	if _, err := os.Stat(p); err == nil && !force {
		return fmt.Errorf("configuration file already exists at %s (use --force to overwrite)", p)
	}
	dir := filepath.Dir(p)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create config directory %s: %w", dir, err)
	}
	if err := os.WriteFile(p, []byte(defaultConfigTemplate()), 0o644); err != nil {
		return fmt.Errorf("write config %s: %w", p, err)
	}
	fmt.Printf("✅ Initialized configuration at %s\n", p)
	return nil
}

func runConfigShow() error {
	p := config.Path()
	cfg, err := config.Load(p)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("read config %s: %w", p, err)
	}
	b, err := toml.Marshal(cfg)
	if err != nil {
		return fmt.Errorf("marshal config: %w", err)
	}
	fmt.Printf("# Config file: %s\n", p)
	if _, err := os.Stat(p); os.IsNotExist(err) {
		fmt.Printf("# (file does not exist on disk — using built-in defaults)\n\n")
	} else {
		fmt.Printf("\n")
	}
	fmt.Print(string(b))
	return nil
}
