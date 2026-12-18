// Package config loads the daemon's TOML configuration from
// $XDG_CONFIG_HOME/mavor/config.toml. A missing file is not an error — the
// daemon falls back to Default() so first-run users get sane behavior
// without having to write a config file.
//
// The schema is one top-level key, `model`, plus six tables. It is described
// in full, with the reasoning, in docs/design/configuration-surface.md §8;
// the scaffolded `mavor config init` file is generated from Default() so the
// two cannot disagree.
package config

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"

	"github.com/mschulkind-oss/mavor/internal/models"

	toml "github.com/pelletier/go-toml/v2"
)

// Default values that more than one place needs to state. Every one of them
// is also the value Default() carries; these constants exist so a clamp and
// the default cannot drift apart.
const (
	DefaultModel       = "whisper-base.en"
	DefaultPauseMS     = 450
	DefaultMinPhraseMS = 600
	DefaultTopMargin   = 8
	// DefaultTypingDelayMS is unused: the default is to pass no -d at all,
	// which is measurably the fastest wtype goes. Kept as the documented
	// value to write when an application needs typing slowed down.
	DefaultTypingDelayMS = 1
	// DefaultPreviewWidth caps the preview at half the screen.
	DefaultPreviewWidth = 0.5
	DefaultDuckVolume   = "0%"

	// DefaultOSCPort and DefaultOSCTimeoutMS mirror the constants in
	// internal/audio, which is where they are explained. Restated rather than
	// imported: internal/config imports nothing of mavor's, so that a config
	// file can be read without pulling in the audio stack.
	DefaultOSCPort      = 10024
	DefaultOSCTimeoutMS = 200
	DefaultBoost        = 1.5

	DefaultOutputMode = OutputModePasteLeaveTranscript
	DefaultPasteChord = "shift+insert"

	DefaultChunking = "auto"
)

// Config is the whole configuration. Field order follows the scaffolded file.
type Config struct {
	// Model is a catalog name, e.g. "whisper-base.en" or "parakeet-tdt-0.6b",
	// as `mavor models list` prints them. It is not a filename: a whisper
	// model keeps the name upstream serves it under, and
	// speech.WhisperModelPath maps between the two.
	//
	// The model decides the runtime — whisper models run on whisper.cpp,
	// everything else on ONNX Runtime through sherpa-onnx — which is why
	// there is no engine key. See internal/models.RuntimeFor.
	Model string `toml:"model"`

	Preview    Preview    `toml:"preview"`
	Ducking    Ducking    `toml:"ducking"`
	Vocabulary Vocabulary `toml:"vocabulary"`
	Logging    Logging    `toml:"logging"`
	Output     Output     `toml:"output"`
	Overlay    Overlay    `toml:"overlay"`
	Advanced   Advanced   `toml:"advanced"`
	Paths      Paths      `toml:"paths"`
}

// Logging configures how much the daemon says about what it is doing. Where
// it says it is Paths.Log, which stays with the other filesystem locations.
type Logging struct {
	// Verbose drops the daemon to debug level, which turns on the
	// per-frame and per-chunk detail the quiet levels leave out: overlay
	// surface sizes and repaint timings, preview chunk cadence and text
	// growth, how long each stage of a dictation took, and — around every
	// dictation, plus once every ten seconds — a reading of the machine it
	// ran on: host load and available memory, the GPU's utilization, clock
	// and memory counters, and where the main model's own weights sit. That
	// last part is what a slow dictation is diagnosed from; see the `perf:
	// machine` lines.
	//
	// Off by default because it is genuinely noisy — the preview alone logs
	// on a 30 ms tick. Turn it on when something is wrong and you want the
	// next occurrence explained rather than reproduced. `mavor daemon -v`
	// does the same for one run; the flag wins when both are set.
	Verbose bool `toml:"verbose"`
}

// The six output modes. Each names one outcome for a finished transcript:
// how it is delivered, and what is on the selections afterward. The names
// state their object — which text is left, restored, or cleared — because
// the bare word "clipboard" named a policy about the clipboard without
// saying which text it acted on, and silently changed meaning when the
// paste driver made the copy the transport. See
// docs/design/output-modes.md.
const (
	// OutputModePasteLeaveTranscript pastes and leaves the transcript on
	// CLIPBOARD for re-pasting. This is the default: it performs no second
	// timed write, so a late reader still gets the transcript.
	OutputModePasteLeaveTranscript = "paste-leave-transcript"
	// OutputModePasteRestorePrevious pastes and writes the previous
	// CLIPBOARD and PRIMARY contents back afterward. Timed, and therefore
	// imperfect: a reader slower than the lease gets the previous text.
	OutputModePasteRestorePrevious = "paste-restore-previous"
	// OutputModePasteClear pastes and clears both selections afterward.
	// Timed like restore, but it fails toward nothing rather than toward
	// the previous text.
	OutputModePasteClear = "paste-clear"
	// OutputModeTypeOnly types keystrokes and never touches the clipboard.
	OutputModeTypeOnly = "type-only"
	// OutputModeTypeLeaveTranscript types keystrokes and leaves the
	// transcript on CLIPBOARD afterward.
	OutputModeTypeLeaveTranscript = "type-leave-transcript"
	// OutputModeCopyOnly copies the transcript to CLIPBOARD and delivers
	// nothing; the user pastes manually.
	OutputModeCopyOnly = "copy-only"
)

// OutputModes lists every valid mode, in scaffold order.
var OutputModes = []string{
	OutputModePasteLeaveTranscript,
	OutputModePasteRestorePrevious,
	OutputModePasteClear,
	OutputModeTypeOnly,
	OutputModeTypeLeaveTranscript,
	OutputModeCopyOnly,
}

// Output configures what mavor does with a finished transcript.
type Output struct {
	// Mode is one of the six output modes above. It is the only key that
	// decides the transcript's fate; the remaining keys tune how a mode is
	// carried out.
	Mode string `toml:"mode"`

	// ClipboardBackend selects wayland (default) or x11 for copy-only
	// output. x11 is explicit and invalid for the delivery modes.
	ClipboardBackend string `toml:"clipboard_backend"`

	// PasteChord is the keystroke chord synthesized to trigger a paste in
	// the paste modes. Defaults to "shift+insert".
	PasteChord string `toml:"paste_chord"`

	// CopyCommand overrides the paste modes' copy utility. Ignored by
	// copy-only. Empty means default dual-buffer wl-copy logic.
	CopyCommand []string `toml:"copy_command"`

	// TypingDelayMS is the pause wtype leaves between keystrokes, in
	// milliseconds. UNSET by default, and that is the fast setting.
	//
	// It is a pointer so that "unset" and "zero" are different requests:
	// zero is a deliberate ask for no delay, and there would be no way to
	// express it otherwise. Typing is per-character and is usually the long
	// pole on a long dictation — the `emit_chars_per_sec` figure at the end
	// of each cycle is what says whether changing this helped.
	//
	// There is no value here that types FASTER than leaving it unset.
	// Measured against a real compositor (test/integration, 400 characters):
	//
	//	default (no -d)   4.14 ms/char
	//	-d 1              5.17 ms/char
	//	-d 5              9.21 ms/char
	//
	// wtype's own default sleep is zero, so -d can only add. The ~4 ms floor
	// is wtype's per-keystroke protocol cost, not a delay, and no setting
	// reaches it. wtype also rejects both `-d 0` and a fractional value with
	// "Invalid sleep time", so there is nothing available between "unset" and
	// one whole millisecond.
	//
	// It exists to be raised, not lowered: an application that drops
	// synthetic keystrokes drops more of them the faster they arrive, and
	// this is the knob that slows typing down for one.
	TypingDelayMS *int `toml:"typing_delay_ms"`

	// Rules is an optional ordered list of per-application output overrides.
	// First matching rule wins; nil by default.
	Rules []OutputRule `toml:"rules,omitempty"`
}

// OutputRule overrides output delivery settings when the focused window matches
// all non-empty matchers.
type OutputRule struct {
	AppID         string `toml:"app_id,omitempty"`
	Class         string `toml:"class,omitempty"`
	Title         string `toml:"title,omitempty"`
	Mode          string `toml:"mode,omitempty"`
	PasteChord    string `toml:"paste_chord,omitempty"`
	TypingDelayMS *int   `toml:"typing_delay_ms,omitempty"`
}

// PasteDelivered reports whether the mode delivers by paste chord.
func (o Output) PasteDelivered() bool {
	switch o.Mode {
	case OutputModePasteLeaveTranscript, OutputModePasteRestorePrevious, OutputModePasteClear:
		return true
	}
	return false
}

// TypingDelivered reports whether the mode delivers by typing keystrokes.
func (o Output) TypingDelivered() bool {
	switch o.Mode {
	case OutputModeTypeOnly, OutputModeTypeLeaveTranscript:
		return true
	}
	return false
}

// LeavesTranscript reports whether the transcript remains on CLIPBOARD
// after dispatch.
func (o Output) LeavesTranscript() bool {
	switch o.Mode {
	case OutputModePasteLeaveTranscript, OutputModeTypeLeaveTranscript, OutputModeCopyOnly:
		return true
	}
	return false
}

// RestoresPrevious reports whether the mode writes the previous selections
// back after dispatch.
func (o Output) RestoresPrevious() bool {
	return o.Mode == OutputModePasteRestorePrevious
}

// ClearsSelections reports whether the mode clears both selections after
// dispatch.
func (o Output) ClearsSelections() bool {
	return o.Mode == OutputModePasteClear
}

// CopyOnly reports whether the mode delivers nothing and leaves the
// transcript for manual pasting.
func (o Output) CopyOnly() bool {
	return o.Mode == OutputModeCopyOnly
}

func isValidOutputMode(mode string) bool {
	switch mode {
	case OutputModePasteLeaveTranscript, OutputModePasteRestorePrevious, OutputModePasteClear,
		OutputModeTypeOnly, OutputModeTypeLeaveTranscript, OutputModeCopyOnly:
		return true
	}
	return false
}

// ValidateMode rejects misspellings rather than silently enabling injection.
func (o Output) ValidateMode() error {
	if o.Mode != "" && !isValidOutputMode(o.Mode) {
		return fmt.Errorf("config: unknown output.mode %q (want %s)", o.Mode, strings.Join(OutputModes, ", "))
	}
	switch o.ClipboardBackend {
	case "", "wayland":
	case "x11":
		if !o.CopyOnly() {
			return fmt.Errorf("config: output.clipboard_backend x11 requires output.mode copy-only")
		}
	default:
		return fmt.Errorf("config: unknown output.clipboard_backend %q (want wayland or x11)", o.ClipboardBackend)
	}

	baseMode := o.Mode
	if baseMode == "" {
		baseMode = DefaultOutputMode
	}
	for i, r := range o.Rules {
		if r.AppID == "" && r.Class == "" && r.Title == "" {
			return fmt.Errorf("config: output.rules[%d] must set at least one matcher (app_id, class, or title)", i)
		}
		if r.Mode == "" && r.PasteChord == "" && r.TypingDelayMS == nil {
			return fmt.Errorf("config: output.rules[%d] must set at least one override (mode, paste_chord, or typing_delay_ms)", i)
		}
		if r.Mode != "" && !isValidOutputMode(r.Mode) {
			return fmt.Errorf("config: unknown output.rules[%d].mode %q (want %s)", i, r.Mode, strings.Join(OutputModes, ", "))
		}
		effectiveMode := r.Mode
		if effectiveMode == "" {
			effectiveMode = baseMode
		}
		effective := Output{Mode: effectiveMode}
		if o.ClipboardBackend == "x11" && !effective.CopyOnly() {
			return fmt.Errorf("config: output.rules[%d].mode %q is invalid with output.clipboard_backend x11 (must be copy-only)", i, effectiveMode)
		}
		if r.PasteChord != "" {
			if !effective.PasteDelivered() {
				return fmt.Errorf("config: output.rules[%d].paste_chord requires a paste-delivered effective mode (got %q)", i, effectiveMode)
			}
			if strings.TrimSpace(r.PasteChord) == "" {
				return fmt.Errorf("config: output.rules[%d].paste_chord must not be empty", i)
			}
			if _, _, err := ParsePasteChord(r.PasteChord); err != nil {
				return fmt.Errorf("config: invalid output.rules[%d].paste_chord: %w", i, err)
			}
		}
		if r.TypingDelayMS != nil {
			if *r.TypingDelayMS < 1 {
				return fmt.Errorf("config: output.rules[%d].typing_delay_ms must be >= 1 (got %d)", i, *r.TypingDelayMS)
			}
			if !effective.TypingDelivered() {
				return fmt.Errorf("config: output.rules[%d].typing_delay_ms requires a typing-delivered effective mode (got %q)", i, effectiveMode)
			}
		}
	}
	return nil
}

// Preview configures the text shown in the overlay while you speak. It is
// never typed: the final transcript always comes from Model, produced once,
// when you release the key.
type Preview struct {
	// Enabled turns the live preview on. With it off the overlay shows only
	// that mavor is recording.
	Enabled bool `toml:"enabled"`

	// Source is where the preview text comes from: "auto", "phrases", or the
	// name of a model to run alongside Model as the preview source.
	Source string `toml:"source"`

	// PauseMS is how long a pause ends a phrase, in milliseconds. "phrases"
	// only.
	PauseMS int `toml:"pause_ms"`

	// MinPhraseMS is how much speech a phrase needs before a pause can end
	// it, in milliseconds. "phrases" only.
	MinPhraseMS int `toml:"min_phrase_ms"`
}

// Ducking lowers other audio while mavor is recording.
type Ducking struct {
	Enabled bool `toml:"enabled"`

	// Volume is what other audio is set to: a percentage ("0%", "25%") or a
	// fraction ("0", "0.25"). "0%" mutes.
	Volume string `toml:"volume"`

	// Apps names the application or media streams to duck. Empty means every
	// stream, which is the default.
	Apps []string `toml:"apps"`

	// Sink is a specific output to act on instead of the default one.
	Sink string `toml:"sink"`

	// OSC mutes a network device over OSC. Independent of Enabled above,
	// which governs only the sound server.
	OSC OSCDucking `toml:"osc"`
}

// OSCDucking mutes parameters on a network audio device over OSC — Open
// Sound Control, a UDP message format of an address string and typed
// arguments — while mavor is recording.
//
// It sits beside the sound-server ducking rather than under its `enabled`
// key, because the two reach different places and each governs its own: a
// mixer like a Behringer XR18 is a box on the network with its own monitor
// mix, so what plays through it never passes through PipeWire and `pactl`
// cannot turn it down. Either, both or neither.
//
// Nothing here is mixer-specific. Paths and MutedValue are whatever the
// device uses; the X Air family happens to spell a channel's mute switch
// `/ch/NN/mix/on` with 1 for on and 0 for muted.
type OSCDucking struct {
	Enabled bool `toml:"enabled"`

	// Address is the device's IP or hostname. Required when enabled; give the
	// device a static address, since the daemon has no way to find one that
	// moved.
	Address string `toml:"address"`

	// Port is the device's OSC port. 10024 for the X Air family (XR12, XR16,
	// XR18); an X32 or M32 uses 10023.
	Port int `toml:"port"`

	// Paths are the OSC addresses to mute, e.g. ["/ch/15/mix/on"].
	Paths []string `toml:"paths"`

	// MutedValue is the integer written to each path to mute it. 0 on an
	// X Air, where `mix/on` means exactly what it says.
	MutedValue int32 `toml:"muted_value"`

	// TimeoutMS is how long to wait for the device to report what the paths
	// are currently set to. It is paid on the way into recording, so it is
	// short by default; a path that does not answer in time is left alone.
	TimeoutMS int `toml:"timeout_ms"`
}

// Vocabulary is the words the model gets wrong: names, jargon, commands.
// How it reaches a model depends on the model — a prompt for whisper, a
// hotwords file for a transducer, nothing at all for the rest — which is why
// the table is stated in runtime-neutral terms.
type Vocabulary struct {
	Words []string `toml:"words"`

	// File is a path to a file with one phrase per line, unioned with Words.
	File string `toml:"file"`

	// Boost is the per-token score added while decoding whenever a
	// hypothesis extends a listed phrase. Transducer models only. 1.5 to 3.0
	// is the useful range.
	Boost float32 `toml:"boost"`
}

// Overlay configures the on-screen HUD.
type Overlay struct {
	// PreviewWidth caps the live preview strip as a fraction of the screen
	// width, in (0,1]. The preview shows the tail of what you have said so
	// far on one line; without a cap a long dictation grows the overlay
	// past the edge of the screen, and every resize re-centres it, so it
	// walks sideways while you speak.
	//
	// 0.5 by default. Values outside (0,1] are clamped to it. On a
	// compositor that advertises no wl_output the screen width is unknown
	// and the cap falls back to a fixed budget.
	PreviewWidth float64 `toml:"preview_width"`

	// TopMargin is the gap (px) between the overlay and the top of the
	// usable area — which is below Waybar, not the screen edge.
	//
	// The overlay is a layer-shell surface that never sets an exclusive zone,
	// so the compositor places it inside the space other surfaces have
	// reserved. Waybar's height is read from Waybar's own exclusive zone by
	// the compositor; mavor never learns it and does not need to. A bar of any
	// height, or no bar at all, is handled without changing this value.
	TopMargin int `toml:"top_margin"`
}

// Advanced holds the settings mavor picks for you. A key belongs here only if
// mavor cannot compute the right value — see the design's principle P1.
type Advanced struct {
	// FinalMode selects an opt-in authoritative incremental prototype.
	FinalMode string `toml:"final_mode"`
	// SilenceFilter opts into rejecting final recordings that fail the energy
	// check and have no recognized preview words. It does not affect preview
	// phrase pauses, long-audio chunking, or transcript annotation stripping.
	SilenceFilter bool `toml:"silence_filter"`

	// Placement is where the model's runtime executes: "auto", or
	// "subprocess" to spawn a fresh whisper-cli per utterance. The other
	// placements are derived from the model and cannot be asked for. See
	// internal/models.Select.
	Placement string `toml:"placement"`

	// Server is the URL of a whisper server you run yourself. Setting it
	// makes Placement irrelevant: audio goes to that URL.
	Server string `toml:"server"`

	// Threads is the number of CPU threads inference may use. It defaults to
	// this machine's physical core count, where the measured thread-scaling
	// curve flattens.
	Threads int `toml:"threads"`

	// GPU is "auto" or "off", and applies to whisper models only.
	// whisper.cpp uses whatever GPU backend its build loaded, for the whole
	// model or not at all, and the only control it offers is -ng/--no-gpu,
	// which "off" maps to. There is no layer count to set.
	//
	// sherpa models run on the CPU whatever this says, because the ONNX
	// Runtime vendored by the Go binding is a CPU-only build. `mavor doctor`
	// reports which backend actually loaded, which is the only reliable
	// answer.
	GPU string `toml:"gpu"`

	// CPUFallback opts into one CPU recovery attempt after a GPU-enabled local
	// server startup or inference/transport failure. Off by default: slow CPU
	// inference can be unusable. It does not disable explicit GPU="off" operation.
	CPUFallback bool `toml:"cpu_fallback"`

	// Chunking controls audio segmentation for models with a hard processing
	// window (such as whisper's 30-second context window). Audio longer than
	// 28s is segmented to avoid truncation and dropped speech at boundaries.
	// Options: "auto" (or "hybrid"), "vad", "overlap", or "off".
	Chunking string `toml:"chunking"`
}

// Paths is where mavor keeps its files.
type Paths struct {
	// Models is the model cache directory.
	Models string `toml:"models"`
	// Log is the daemon log destination.
	Log string `toml:"log"`
	// Socket is the daemon's IPC socket path.
	Socket string `toml:"socket"`
}

// Default is the configuration a machine with no config file runs. It is the
// single source of the defaults: `mavor config init` scaffolds its file from
// this value rather than from a second literal, which is what stopped the two
// drifting apart.
func Default() Config {
	return Config{
		Model: DefaultModel,
		Preview: Preview{
			Enabled:     true,
			Source:      "auto",
			PauseMS:     DefaultPauseMS,
			MinPhraseMS: DefaultMinPhraseMS,
		},
		Ducking: Ducking{
			Enabled: false,
			Volume:  DefaultDuckVolume,
			OSC: OSCDucking{
				Enabled:   false,
				Port:      DefaultOSCPort,
				TimeoutMS: DefaultOSCTimeoutMS,
			},
		},

		Vocabulary: Vocabulary{
			Boost: DefaultBoost,
		},
		Logging: Logging{
			// Off: debug level logs on every preview tick and every
			// overlay repaint.
			Verbose: false,
		},
		Output: Output{
			Mode:             DefaultOutputMode,
			ClipboardBackend: "wayland",
			PasteChord:       DefaultPasteChord,
			// nil: pass no -d, which is the fastest wtype types. See the
			// measurements on Output.TypingDelayMS.
			TypingDelayMS: nil,
		},
		Overlay: Overlay{
			TopMargin:    DefaultTopMargin,
			PreviewWidth: DefaultPreviewWidth,
		},
		Advanced: Advanced{
			FinalMode:     string(models.FinalAuto),
			SilenceFilter: false,
			Placement:     "auto",
			Threads:       PhysicalCores(),
			GPU:           "auto",
			CPUFallback:   false,
			Chunking:      DefaultChunking,
		},
		Paths: Paths{
			Models: defaultModelDir(),
			Log:    defaultLogFile(),
			Socket: defaultSocket(),
		},
	}
}

// Resolve fills in every value a config file left empty or out of range. It is
// idempotent, and running it on a Config that came from Default() changes
// nothing — which is what makes the scaffolded-template test meaningful.
//
// The clamps here are the §10.1 table of the design: a degenerate value takes
// the default rather than being rejected, because none of them is worth
// refusing to start over.
func (c *Config) Resolve() {
	if c.Model == "" {
		c.Model = DefaultModel
	}

	if c.Preview.Source == "" {
		c.Preview.Source = "auto"
	}
	if c.Preview.PauseMS <= 0 {
		c.Preview.PauseMS = DefaultPauseMS
	}
	if c.Preview.MinPhraseMS <= 0 {
		c.Preview.MinPhraseMS = DefaultMinPhraseMS
	}

	if c.Ducking.Volume == "" {
		c.Ducking.Volume = DefaultDuckVolume
	}
	if len(c.Ducking.Apps) == 0 {
		c.Ducking.Apps = nil
	}

	if c.Ducking.OSC.Port <= 0 {
		c.Ducking.OSC.Port = DefaultOSCPort
	}
	if c.Ducking.OSC.TimeoutMS <= 0 {
		c.Ducking.OSC.TimeoutMS = DefaultOSCTimeoutMS
	}
	if len(c.Ducking.OSC.Paths) == 0 {
		c.Ducking.OSC.Paths = nil
	}

	if len(c.Vocabulary.Words) == 0 {
		c.Vocabulary.Words = nil
	}
	if c.Vocabulary.Boost <= 0 {
		c.Vocabulary.Boost = DefaultBoost
	}

	// A fraction outside (0,1] is meaningless rather than merely extreme —
	// zero would hide the preview and 2.0 would ask for twice the screen —
	// so both fall back to the default rather than being honoured.
	if c.Overlay.PreviewWidth <= 0 || c.Overlay.PreviewWidth > 1 {
		c.Overlay.PreviewWidth = DefaultPreviewWidth
	}
	if c.Overlay.TopMargin < 0 {
		c.Overlay.TopMargin = 0
	}

	if c.Output.Mode == "" {
		c.Output.Mode = DefaultOutputMode
	}
	if c.Output.ClipboardBackend == "" {
		c.Output.ClipboardBackend = "wayland"
	}
	if c.Output.PasteChord == "" {
		c.Output.PasteChord = DefaultPasteChord
	}
	if len(c.Output.CopyCommand) == 0 {
		c.Output.CopyCommand = nil
	}

	if c.Advanced.FinalMode == "" {
		c.Advanced.FinalMode = string(models.FinalAuto)
	}
	if c.Advanced.Placement == "" {
		c.Advanced.Placement = "auto"
	}
	if c.Advanced.GPU == "" {
		c.Advanced.GPU = "auto"
	}
	if c.Advanced.Chunking == "" {
		c.Advanced.Chunking = DefaultChunking
	}
	if c.Advanced.Threads <= 0 {
		c.Advanced.Threads = PhysicalCores()
	}

	if c.Paths.Models == "" {
		c.Paths.Models = defaultModelDir()
	}
	if c.Paths.Log == "" {
		c.Paths.Log = defaultLogFile()
	}
	if c.Paths.Socket == "" {
		c.Paths.Socket = defaultSocket()
	}
}

// GPUOff reports whether the configuration forbids GPU use. Anything other
// than "off" — including the empty value a Config literal starts with — means
// "auto", so a caller that never ran Resolve still gets the default.
func (c Config) GPUOff() bool {
	return strings.EqualFold(strings.TrimSpace(c.Advanced.GPU), "off")
}

// Path returns the canonical config file location. Honors XDG_CONFIG_HOME.
func Path() string {
	return filepath.Join(xdgConfigHome(), "mavor", "config.toml")
}

// ConfigHome is the directory user configuration is written under:
// $XDG_CONFIG_HOME when it is set, and ~/.config otherwise.
//
// Exported because Path is not the only file mavor writes there — `mavor
// service install` writes a systemd unit under the same root — and every such
// writer has to agree on where that root is. A writer that reaches for $HOME
// directly instead lands outside whatever config home the caller set, which
// is how a unit test once rewrote a developer's real mavor.service.
func ConfigHome() string {
	return xdgConfigHome()
}

// ExpandPath expands environment variables and converts a leading ~ to the user's home directory.
func ExpandPath(p string) string {
	if p == "" {
		return p
	}
	p = os.ExpandEnv(p)
	if p == "~" {
		return homeDir()
	}
	if strings.HasPrefix(p, "~/") {
		return filepath.Join(homeDir(), p[2:])
	}
	return p
}

// File is what Load learned about a config file besides the values in it. The
// extra facts exist for `mavor doctor`, which reports as an error what the
// daemon only warns about.
type File struct {
	Config

	// Path is the file that was read, whether or not it exists.
	Path string

	// Exists reports whether there was a file at all. A missing file is not
	// an error: every default applies.
	Exists bool

	// UnknownKeys are dotted key paths present in the file that the schema
	// does not have. They are warned about and otherwise ignored — the
	// schema was rewritten without compatibility aliases, so an old file's
	// keys land here.
	UnknownKeys []string

	// KnownKeys counts the keys in the file that the schema does have.
	KnownKeys int
}

// SchemaLooksStale reports a file whose every key is unknown, which is what a
// config written against the pre-rewrite schema looks like. `mavor doctor`
// says so plainly and points at `mavor config init --force`, because such a
// file silently contributes nothing.
func (f File) SchemaLooksStale() bool {
	return f.Exists && f.KnownKeys == 0 && len(f.UnknownKeys) > 0
}

// LoadFile reads path and reports what it found. If path is empty, Path() is
// used. A missing file is treated as "no overrides" and Default() is returned
// without error; an unknown key is recorded rather than refused.
func LoadFile(path string) (File, error) {
	if path == "" {
		path = Path()
	}
	out := File{Config: Default(), Path: path}

	body, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			out.Config.Resolve()
			return out, nil
		}
		return out, fmt.Errorf("config: read %s: %w", path, err)
	}
	out.Exists = true

	dec := toml.NewDecoder(strings.NewReader(string(body)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&out.Config); err != nil {
		var strict *toml.StrictMissingError
		if !errors.As(err, &strict) {
			return out, fmt.Errorf("config: parse %s: %s", path, describeDecodeError(err))
		}
		for _, e := range strict.Errors {
			out.UnknownKeys = append(out.UnknownKeys, strings.Join(e.Key(), "."))
		}
		sort.Strings(out.UnknownKeys)
	}
	out.KnownKeys = countKnownKeys(body, out.UnknownKeys)

	out.Config.Paths.Models = ExpandPath(out.Config.Paths.Models)
	out.Config.Paths.Log = ExpandPath(out.Config.Paths.Log)
	out.Config.Paths.Socket = ExpandPath(out.Config.Paths.Socket)
	out.Config.Vocabulary.File = ExpandPath(out.Config.Vocabulary.File)
	out.Config.Resolve()
	if _, err := models.ParseFinalMode(out.Config.Advanced.FinalMode); err != nil {
		return out, fmt.Errorf("config: advanced.final_mode: %w", err)
	}
	if err := out.Config.Output.ValidateMode(); err != nil {
		return out, err
	}
	return out, nil
}

// Load reads a config file and returns just the values. It is what every
// command that only wants the settings calls.
//
// It says nothing about an unknown key. Warning is the caller's to do, once,
// somewhere a person will read it: the daemon logs the warnings at start (see
// File.LogWarnings) and `mavor doctor` reports them as an error. A `Load`
// that warned would repeat itself for every check doctor runs and for every
// `mavor status`.
func Load(path string) (Config, error) {
	f, err := LoadFile(path)
	return f.Config, err
}

// LogWarnings writes one warning per key the schema does not have, and one
// more for a file that is entirely stale. The daemon calls it at start, after
// its logger exists, because a key that is silently ignored is the failure
// mode this schema rewrite is most likely to produce.
func (f File) LogWarnings(logger *slog.Logger) {
	if logger == nil {
		logger = slog.Default()
	}
	for _, k := range f.UnknownKeys {
		logger.Warn("config: unknown key, ignored", "key", k, "file", f.Path)
	}
	if f.SchemaLooksStale() {
		logger.Warn("config: no key in this file is part of the current schema — it predates the rewrite; `mavor config init --force` scaffolds the new one",
			"file", f.Path)
	}
}

// countKnownKeys counts the leaf keys in a TOML document that the schema
// recognizes: every leaf, minus the ones reported unknown and the ones nested
// inside an unknown table. It exists so `doctor` can tell a file with one
// stale key from a file that is entirely stale.
func countKnownKeys(body []byte, unknown []string) int {
	var doc map[string]any
	if err := toml.Unmarshal(body, &doc); err != nil {
		return 0
	}
	bad := make(map[string]bool, len(unknown))
	for _, u := range unknown {
		bad[u] = true
	}
	known := 0
	for _, leaf := range leafKeys(doc, "") {
		if isUnknownKey(leaf, bad) {
			continue
		}
		known++
	}
	return known
}

func isUnknownKey(leaf string, bad map[string]bool) bool {
	for prefix := leaf; prefix != ""; {
		if bad[prefix] {
			return true
		}
		i := strings.LastIndex(prefix, ".")
		if i < 0 {
			break
		}
		prefix = prefix[:i]
	}
	return false
}

// leafKeys flattens a decoded TOML document to dotted paths, one per value
// that is not itself a table. Sub-tables are traversed; arrays are leaves,
// because that is how the schema treats them.
func leafKeys(doc map[string]any, prefix string) []string {
	var out []string
	for k, v := range doc {
		path := k
		if prefix != "" {
			path = prefix + "." + k
		}
		if sub, ok := v.(map[string]any); ok {
			out = append(out, leafKeys(sub, path)...)
			continue
		}
		out = append(out, path)
	}
	return out
}

// PhysicalCores reports how many physical CPU cores this machine has, which
// is where the measured thread-scaling curve flattens: on a 6-core/12-thread
// machine, 6 threads was best or within noise for every model and 8 bought
// nothing.
//
// Linux publishes the topology under /sys, one core_id per logical CPU, so
// counting the distinct values counts the cores behind the hyperthreads. A
// kernel that does not publish it — or any other OS — falls back to the
// logical count, which is never zero.
func PhysicalCores() int {
	if n := countCoreIDs(); n > 0 {
		return n
	}
	if n := runtime.NumCPU(); n > 0 {
		return n
	}
	return 1
}

// cpuTopologyRoot is /sys/devices/system/cpu, as a variable so a test can
// point it at a directory it built.
var cpuTopologyRoot = "/sys/devices/system/cpu"

func countCoreIDs() int {
	matches, err := filepath.Glob(filepath.Join(cpuTopologyRoot, "cpu[0-9]*", "topology", "core_id"))
	if err != nil {
		return 0
	}
	seen := map[string]bool{}
	for _, m := range matches {
		body, err := os.ReadFile(m)
		if err != nil {
			continue
		}
		seen[strings.TrimSpace(string(body))] = true
	}
	return len(seen)
}

// XDGDataHome returns the canonical data directory, honoring XDG_DATA_HOME.
func XDGDataHome() string {
	return xdgDataHome()
}

func xdgConfigHome() string {
	if v := os.Getenv("XDG_CONFIG_HOME"); v != "" {
		return v
	}
	return filepath.Join(homeDir(), ".config")
}

func xdgDataHome() string {
	if v := os.Getenv("XDG_DATA_HOME"); v != "" {
		return v
	}
	return filepath.Join(homeDir(), ".local", "share")
}

func xdgCacheHome() string {
	if v := os.Getenv("XDG_CACHE_HOME"); v != "" {
		return v
	}
	return filepath.Join(homeDir(), ".cache")
}

func xdgRuntimeDir() string {
	if v := os.Getenv("XDG_RUNTIME_DIR"); v != "" {
		return v
	}
	// Falls back to /tmp/mavor-<uid> so multi-user systems don't collide.
	return filepath.Join("/tmp", "mavor-"+strconv.Itoa(os.Getuid()))
}

// XDGCacheHome returns the canonical cache directory, honoring XDG_CACHE_HOME.
func XDGCacheHome() string {
	return xdgCacheHome()
}

// DefaultModelDir returns the default model cache directory (~/.cache/mavor/models).
func DefaultModelDir() string {
	return defaultModelDir()
}

// DefaultSocket returns the default daemon IPC socket path ($XDG_RUNTIME_DIR/mavor.sock).
func DefaultSocket() string {
	return defaultSocket()
}

func homeDir() string {
	if h, err := os.UserHomeDir(); err == nil {
		return h
	}
	return "/"
}

func defaultModelDir() string {
	return filepath.Join(xdgCacheHome(), "mavor", "models")
}

func defaultSocket() string {
	return filepath.Join(xdgRuntimeDir(), "mavor.sock")
}

func defaultLogFile() string {
	stateHome := os.Getenv("XDG_STATE_HOME")
	if stateHome == "" {
		stateHome = filepath.Join(homeDir(), ".local", "state")
	}
	return filepath.Join(stateHome, "mavor", "daemon.log")
}

// describeDecodeError turns go-toml's message into one a person can act on.
//
// Its own wording names the Go struct field — "cannot decode TOML float into
// struct field config.Output.TypingDelayMS of type int" — which says nothing
// about which line of config.toml to change, and this is a fatal error, so it
// is the last thing a user sees before the daemon exits. go-toml knows the key
// and the position; it just does not lead with them.
func describeDecodeError(err error) string {
	var de *toml.DecodeError
	if !errors.As(err, &de) {
		return err.Error()
	}

	key := strings.Join(de.Key(), ".")
	row, _ := de.Position()
	where := key
	if where == "" {
		where = fmt.Sprintf("line %d", row)
	} else if row > 0 {
		where = fmt.Sprintf("%s (line %d)", key, row)
	}

	msg := fmt.Sprintf("%s: %s", where, err.Error())
	if hint := typeHintFor(key, err.Error()); hint != "" {
		msg += "\n  " + hint
	}
	// The excerpt carries the offending line with a caret under it, which is
	// worth more than any prose about types.
	if s := de.String(); s != "" {
		msg += "\n" + s
	}
	return msg
}

// typeHintFor says what the key actually wants, for the mistakes whose right
// answer is not obvious from the type name alone.
func typeHintFor(key, msg string) string {
	if !strings.Contains(msg, "cannot decode") {
		return ""
	}
	switch key {
	case "output.typing_delay_ms":
		// 0.5 is the natural thing to try for "a bit faster", and wtype
		// rejects a fractional delay itself with "Invalid sleep time".
		return "typing_delay_ms is a whole number of milliseconds — write 1, not 0.5. " +
			"wtype cannot type faster than one millisecond per key."
	case "overlay.preview_width":
		return "preview_width is a fraction of the screen between 0 and 1 — write 0.5, not 50."
	}
	return ""
}
