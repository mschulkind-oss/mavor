package speech

import (
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"strings"

	"github.com/mschulkind-oss/mavor/internal/config"
	"github.com/mschulkind-oss/mavor/internal/models"
)

// Resolution is what the daemon will actually load: the model, the runtime
// that owns it, where that runtime runs, and the path the model occupies on
// this machine. It is derived once, at daemon start, and is what `mavor
// doctor` reports and what Factory builds from.
type Resolution struct {
	models.Selection

	// ModelPath is the whisper GGML file (or llama.cpp primary GGUF weights),
	// set when inference happens on this machine.
	ModelPath string

	// MMProjPath is the companion multimodal audio projector GGUF path, set
	// when Runtime is llama.cpp and inference happens on this machine.
	MMProjPath string

	// LlamaProtocol selects the llama-server endpoint ("chat" or "realtime").
	LlamaProtocol string

	// ModelDir is the sherpa model directory, set when Runtime is
	// sherpa-onnx.
	ModelDir string
}

// Resolve turns a configuration into the model, runtime and placement the
// daemon will use, and fails if the model named cannot be found.
//
// A model that cannot be found is fatal rather than a fallback to something
// else: a user who writes a model name gets that model or an error. `mavor
// setup` leaves the current config fully runnable, so reaching this error
// means the config changed after setup — which is what the message says.
func Resolve(cfg config.Config) (Resolution, error) {
	parsed, err := models.ParseFinalMode(cfg.Advanced.FinalMode)
	if err != nil {
		return Resolution{}, err
	}
	mode, err := models.ResolveFinalMode(cfg.Model, parsed)
	if err != nil {
		return Resolution{}, err
	}
	sel, err := models.Select(cfg.Model, cfg.Advanced.Placement, cfg.Advanced.Server)
	if err != nil {
		return Resolution{}, fmt.Errorf("speech: %w", err)
	}
	res := Resolution{Selection: AdjustForEnvironment(sel)}

	switch sel.Runtime {
	case models.RuntimeWhisper:
		res.ModelPath = WhisperModelPath(cfg.Paths.Models, cfg.Model)
		if sel.Placement == models.PlacementRemote {
			// The model lives wherever the server runs; there is nothing
			// here to check.
			return res, nil
		}
		if _, err := os.Stat(res.ModelPath); err != nil {
			return Resolution{}, fmt.Errorf(
				"speech: model %q not found at %s — run `mavor models pull %s`, or `mavor setup` to install everything this config names: %w",
				cfg.Model, res.ModelPath, cfg.Model, err)
		}
	case models.RuntimeLlama:
		if spec, ok := models.Lookup(cfg.Model); ok {
			res.LlamaProtocol = spec.LlamaProtocol
		}
		if res.LlamaProtocol == "" {
			res.LlamaProtocol = "chat"
		}
		if sel.Placement == models.PlacementRemote {
			return res, nil
		}
		mp, mmproj, err := LlamaModelPaths(cfg.Paths.Models, cfg.Model)
		if err != nil {
			return Resolution{}, fmt.Errorf(
				"speech: model %q not found under %s — run `mavor models pull %s`, or `mavor setup` to install everything this config names: %w",
				cfg.Model, LlamaModelDir(cfg.Paths.Models, cfg.Model), cfg.Model, err)
		}
		res.ModelPath = mp
		res.MMProjPath = mmproj
	case models.RuntimeCrisp:
		if sel.Placement == models.PlacementRemote {
			return res, nil
		}
		mp, err := CrispModelPath(cfg.Paths.Models, cfg.Model)
		if err != nil {
			return Resolution{}, fmt.Errorf(
				"speech: model %q not found under %s — run `mavor models pull %s`, or `mavor setup` to install everything this config names: %w",
				cfg.Model, CrispModelDir(cfg.Paths.Models, cfg.Model), cfg.Model, err)
		}
		res.ModelPath = mp
	default:
		dir, err := ResolveSherpaModelDir(cfg)
		if err != nil {
			return Resolution{}, missingSherpaModel(cfg, err)
		}
		res.ModelDir = dir
		if mode != models.FinalAfterStop {
			info, e := DetectSherpaModel(dir, cfg.Model)
			if e != nil {
				return Resolution{}, e
			}
			if parsed != models.FinalAuto && (mode == models.FinalStreaming) != info.Streaming {
				return Resolution{}, fmt.Errorf("speech: final mode %s conflicts with loaded model layout", mode)
			}
		}
	}
	return res, nil
}

// serverBinaryNames are the names a whisper.cpp server ships under. The
// supervisor looks for them in this order, and so does the check below, so a
// placement is never chosen on the basis of a binary the supervisor would not
// find.
var serverBinaryNames = []string{"whisper-server", "whisper-cpp-server"}

// AdjustForEnvironment downgrades a placement this machine cannot actually
// provide.
//
// The only case is a whisper model resolved to local-server on a machine with
// no whisper-server binary: some distributions package the CLI without it.
// Placement is derived rather than requested there — a user can only write
// "auto" or "subprocess" — so falling back to the subprocess costs a warm
// model and nothing else, which beats refusing to start over a choice the user
// never made. A placement the user *did* name is left alone to fail loudly.
//
// It is exported because `mavor doctor` reports the same adjusted placement the
// daemon will use; reporting the underived one would tell the user something
// untrue.
func AdjustForEnvironment(sel models.Selection) models.Selection {
	if sel.Runtime != models.RuntimeWhisper || sel.Placement != models.PlacementLocalServer {
		return sel
	}
	for _, name := range serverBinaryNames {
		if _, err := exec.LookPath(name); err == nil {
			return sel
		}
	}
	sel.Placement = models.PlacementSubprocess
	sel.Warnings = append(sel.Warnings, fmt.Sprintf(
		"no %s on PATH, so the model reloads for every utterance instead of staying warm — install whisper.cpp's server, or set advanced.placement = \"subprocess\" to make this explicit",
		strings.Join(serverBinaryNames, " or ")))
	return sel
}

// missingSherpaModel builds the error for a model that resolved to no
// directory. A name the catalog does not carry is almost always a typo or a
// name from the pre-rename schema, so the message names the entries closest
// to what was written rather than only reporting the miss.
func missingSherpaModel(cfg config.Config, cause error) error {
	if _, known := models.Lookup(cfg.Model); known {
		return fmt.Errorf(
			"speech: model %q is in the catalog but not installed — run `mavor models pull %s`, or `mavor setup` to install everything this config names: %w",
			cfg.Model, cfg.Model, cause)
	}
	near := models.Nearest(cfg.Model, 3)
	if len(near) == 0 {
		return fmt.Errorf(
			"speech: model %q is not in the catalog and no directory of that name exists under %s — `mavor models list` shows every name that resolves: %w",
			cfg.Model, cfg.Paths.Models, cause)
	}
	quoted := make([]string, len(near))
	for i, n := range near {
		quoted[i] = fmt.Sprintf("%q", n)
	}
	return fmt.Errorf(
		"speech: model %q is not in the catalog and no directory of that name exists under %s — did you mean %s?: %w",
		cfg.Model, cfg.Paths.Models, strings.Join(quoted, " or "), cause)
}

// Factory instantiates a Transcriber for the configured model. Which
// transcriber that is follows from the model, not from a key: the catalog
// says which runtime owns the model, and the runtime plus `[advanced]` says
// where it runs.
func Factory(cfg config.Config, logger *slog.Logger) (Transcriber, error) {
	if logger == nil {
		logger = slog.Default()
	}

	res, err := Resolve(cfg)
	if err != nil {
		return nil, err
	}
	return FactoryFor(cfg, res, logger)
}

// FactoryOptions configures per-invocation overrides for FactoryForWithOptions.
type FactoryOptions struct {
	PromptOverride string
	ScratchDir     string
	Chunking       string
}

// FactoryFor builds the transcriber for an already-resolved model, so a
// caller that has resolved the configuration for its own reasons — to log it,
// or to report it in `doctor` — does not resolve it twice.
func FactoryFor(cfg config.Config, res Resolution, logger *slog.Logger) (Transcriber, error) {
	return FactoryForWithOptions(cfg, res, logger, FactoryOptions{})
}

// FactoryForWithOptions builds the transcriber for an already-resolved model
// with optional per-invocation prompt, scratch directory, and chunking
// overrides, leaving FactoryFor unchanged for daemon callers.
func FactoryForWithOptions(cfg config.Config, res Resolution, logger *slog.Logger, opts FactoryOptions) (Transcriber, error) {
	if logger == nil {
		logger = slog.Default()
	}

	chunking := cfg.Advanced.Chunking
	if opts.Chunking != "" {
		chunking = opts.Chunking
	}

	// The vocabulary reaches a whisper model as an initial prompt, and it is
	// rendered once here rather than per utterance: the truncation warning it
	// can raise is a fact about the configuration, and a user should hear it
	// at start rather than on every dictation. A sherpa model takes a
	// different road entirely — see resolveDecoding.
	var prompt string
	switch res.Runtime {
	case models.RuntimeWhisper:
		if opts.PromptOverride != "" {
			prompt = CapPromptString(opts.PromptOverride, logger)
		} else {
			prompt = WhisperPrompt(LoadVocabulary(cfg, logger), logger)
		}
	case models.RuntimeLlama:
		if res.LlamaProtocol != "realtime" {
			if opts.PromptOverride != "" {
				prompt = opts.PromptOverride
			} else {
				prompt = LlamaPrompt(LoadVocabulary(cfg, logger))
			}
		}
	}

	if res.Runtime == models.RuntimeLlama {
		if res.Runtime == models.RuntimeCrisp {
			switch res.Placement {
			case models.PlacementRemote:
				st := NewServerTranscriber(res.Server)
				st.Model = cfg.Model
				st.Logger = logger
				return wrapChunkingWithScratch(st, chunking, opts.ScratchDir, logger), nil

			case models.PlacementLocalServer:
				st := NewServerTranscriber("")
				st.Model = cfg.Model
				st.Logger = logger
				st.Supervisor = NewSupervisor(SupervisorConfig{
					ModelPath:        res.ModelPath,
					Threads:          cfg.Advanced.Threads,
					NoGPU:            cfg.GPUOff(),
					AllowCPUFallback: cfg.Advanced.CPUFallback,
					HealthPath:       "/health",
					CommandFunc:      CrispServerCommand,
					Logger:           logger,
				})
				return wrapChunkingWithScratch(st, chunking, opts.ScratchDir, logger), nil
			}
		}

		switch res.Placement {
		case models.PlacementRemote:
			lt := NewLlamaTranscriber(res.Server)
			lt.Model = cfg.Model
			lt.Prompt = prompt
			lt.Protocol = res.LlamaProtocol
			lt.Logger = logger
			return wrapChunkingWithScratch(lt, chunking, opts.ScratchDir, logger), nil

		case models.PlacementLocalServer:
			lt := NewLlamaTranscriber("")
			lt.Model = cfg.Model
			lt.Prompt = prompt
			lt.Protocol = res.LlamaProtocol
			lt.Logger = logger
			lt.Supervisor = NewSupervisor(SupervisorConfig{
				ModelPath:        res.ModelPath,
				MMProjPath:       res.MMProjPath,
				Threads:          cfg.Advanced.Threads,
				NoGPU:            cfg.GPUOff(),
				AllowCPUFallback: cfg.Advanced.CPUFallback,
				HealthPath:       "/health",
				CommandFunc:      LlamaServerCommand,
				Logger:           logger,
			})
			return wrapChunkingWithScratch(lt, chunking, opts.ScratchDir, logger), nil
		}
	}

	if res.Runtime == models.RuntimeCrisp {
		switch res.Placement {
		case models.PlacementRemote:
			st := NewServerTranscriber(res.Server)
			st.Model = cfg.Model
			st.Logger = logger
			return wrapChunkingWithScratch(st, chunking, opts.ScratchDir, logger), nil

		case models.PlacementLocalServer:
			st := NewServerTranscriber("")
			st.Model = cfg.Model
			st.Logger = logger
			spec, known := models.Lookup(cfg.Model)
			streaming := known && spec.Streaming
			var wsPort int
			if streaming {
				wsPort = pickFreePortPair()
			}
			st.Supervisor = NewSupervisor(SupervisorConfig{
				ModelPath:        res.ModelPath,
				Threads:          cfg.Advanced.Threads,
				WSPort:           wsPort,
				NoGPU:            cfg.GPUOff(),
				AllowCPUFallback: cfg.Advanced.CPUFallback,
				HealthPath:       "/health",
				CommandFunc:      CrispServerCommand,
				Logger:           logger,
			})
			if streaming {
				return wrapChunkingWithScratch(&CrispStreamTranscriber{
					ServerTranscriber: st,
					wsPort:            wsPort,
				}, chunking, opts.ScratchDir, logger), nil
			}
			return wrapChunkingWithScratch(st, chunking, opts.ScratchDir, logger), nil
		}
	}

	switch res.Placement {
	case models.PlacementSubprocess:
		cli := NewWhisperCli(res.ModelPath)
		cli.Threads = cfg.Advanced.Threads
		cli.NoGPU = cfg.GPUOff()
		cli.Prompt = prompt
		cli.ScratchDir = opts.ScratchDir
		cli.Logger = logger
		return wrapChunkingWithScratch(cli, chunking, opts.ScratchDir, logger), nil

	case models.PlacementRemote:
		st := NewServerTranscriber(res.Server)
		st.Model = cfg.Model
		st.Prompt = prompt
		st.Logger = logger
		return wrapChunkingWithScratch(st, chunking, opts.ScratchDir, logger), nil

	case models.PlacementLocalServer:
		// There is no endpoint to configure: mavor starts the child and the
		// supervisor picks a free loopback port for it, which the transcriber
		// reads back through Supervisor.Endpoint.
		st := NewServerTranscriber("")
		st.Model = cfg.Model
		st.Prompt = prompt
		st.Logger = logger
		st.Supervisor = NewSupervisor(SupervisorConfig{
			ModelPath:        res.ModelPath,
			Threads:          cfg.Advanced.Threads,
			NoGPU:            cfg.GPUOff(),
			AllowCPUFallback: cfg.Advanced.CPUFallback,
			// The child gets the prompt as a flag as well as in each
			// request, so a whisper.cpp build that ignores the form field
			// still applies it.
			Prompt: prompt,
			Logger: logger,
		})
		return wrapChunkingWithScratch(st, chunking, opts.ScratchDir, logger), nil

	default:
		t, err := newSherpaTranscriber(cfg, logger)
		if err != nil {
			return nil, err
		}
		if st, ok := t.(*SherpaTranscriber); ok && chunking != "" {
			st.Chunking = chunking
		}
		return t, nil
	}
}

func wrapChunkingWithScratch(wrapped Transcriber, mode, scratchDir string, logger *slog.Logger) Transcriber {
	t := WrapChunking(wrapped, mode, logger)
	if scratchDir != "" {
		switch ct := t.(type) {
		case *ChunkingTranscriber:
			ct.ScratchDir = scratchDir
		case *chunkingStreamTranscriber:
			ct.ScratchDir = scratchDir
		}
	}
	return t
}
