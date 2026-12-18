// Architecture and invariants: docs/reference/batch-word-timestamp-cli.md

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"github.com/spf13/cobra"

	"github.com/mschulkind-oss/mavor/internal/audio"
	"github.com/mschulkind-oss/mavor/internal/config"
	"github.com/mschulkind-oss/mavor/internal/models"
	"github.com/mschulkind-oss/mavor/internal/speech"
)

type transcribeDeps struct {
	loadConfig func(string) (config.Config, error)
	resolve    func(config.Config) (speech.Resolution, error)
	factory    func(config.Config, speech.Resolution, *slog.Logger, speech.FactoryOptions) (speech.Transcriber, error)
}

var defaultTranscribeDeps = transcribeDeps{
	loadConfig: config.Load,
	resolve:    speech.Resolve,
	factory:    speech.FactoryForWithOptions,
}

type transcribeJSONOutput struct {
	Text        string         `json:"text"`
	Model       string         `json:"model"`
	Runtime     string         `json:"runtime"`
	Placement   string         `json:"placement"`
	DurationSec float64        `json:"durationSec"`
	Words       *[]speech.Word `json:"words,omitempty"`
}

func newTranscribeCmd() *cobra.Command {
	return newTranscribeCmdWithDeps(defaultTranscribeDeps)
}

func newTranscribeCmdWithDeps(deps transcribeDeps) *cobra.Command {
	var (
		req      speech.TranscribeRequest
		chunking string
	)

	cmd := &cobra.Command{
		Use:   "transcribe <audio>",
		Short: "transcribe a WAV file headlessly without a running daemon",
		Long: "Transcribe a WAV file directly using mavor's configured or overridden speech\n" +
			"backend without starting or connecting to the daemon, Wayland, or PipeWire.",
		Example: "  mavor transcribe recording.wav\n" +
			"  mavor transcribe recording.wav --model parakeet-tdt-0.6b-v2 --json --word-timestamps\n" +
			"  mavor transcribe recording.wav --model whisper-base.en --prompt \"matt-craft, tillr\"",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if cmd.Flags().Changed("chunking") {
				req.Chunking = chunking
			}
			return runTranscribe(cmd, args[0], req, deps)
		},
	}

	cmd.Flags().StringVar(&req.Model, "model", "", "model name or sherpa directory (defaults to config model)")
	cmd.Flags().BoolVar(&req.JSON, "json", false, "emit one JSON object to stdout instead of plain text")
	cmd.Flags().BoolVar(&req.WordTimestamps, "word-timestamps", false, "include per-word timestamps and confidence in words[] (requires --json)")
	cmd.Flags().StringVar(&req.Prompt, "prompt", "", "override Whisper initial prompt for this run")
	cmd.Flags().StringVar(&req.Hotwords, "hotwords", "", "path to newline-delimited hotwords file for sherpa-onnx transducer models")
	cmd.Flags().StringVar(&req.ServerURL, "server-url", "", "override advanced.server URL for remote transcription")
	cmd.Flags().BoolVar(&req.NoGPU, "no-gpu", false, "force CPU execution")
	cmd.Flags().IntVar(&req.Threads, "threads", 0, "override CPU thread count (0 keeps config default)")
	cmd.Flags().StringVar(&chunking, "chunking", config.DefaultChunking, "long-audio segmentation mode: auto, vad, overlap, or off")

	return cmd
}

func runTranscribe(cmd *cobra.Command, audioPath string, req speech.TranscribeRequest, deps transcribeDeps) error {
	if audioPath == "-" {
		return &cliExitError{
			code: 1,
			err:  errors.New("transcribe: stdin ('-') is not supported; pass a path to a WAV file"),
		}
	}
	if req.WordTimestamps && !req.JSON {
		return &cliExitError{
			code: 1,
			err:  errors.New("transcribe: --word-timestamps requires --json"),
		}
	}
	if req.Threads < 0 {
		return &cliExitError{
			code: 1,
			err:  fmt.Errorf("transcribe: --threads must be >= 0, got %d", req.Threads),
		}
	}
	if req.Chunking != "" {
		switch req.Chunking {
		case "auto", "vad", "overlap", "off":
		default:
			return &cliExitError{
				code: 1,
				err:  fmt.Errorf("transcribe: invalid --chunking mode %q (must be auto, vad, overlap, or off)", req.Chunking),
			}
		}
	}

	cfg, err := deps.loadConfig("")
	if err != nil {
		return &cliExitError{code: exitConfig, err: err}
	}
	cfg, err = speech.ResolveTranscribeConfig(cfg, req)
	if err != nil {
		return &cliExitError{code: exitConfig, err: err}
	}

	info, err := audio.InspectWAV(audioPath)
	if err != nil {
		return &cliExitError{code: 1, err: err}
	}

	if req.Hotwords != "" {
		if _, err := os.ReadFile(req.Hotwords); err != nil {
			return &cliExitError{
				code: exitConfig,
				err:  fmt.Errorf("transcribe: read --hotwords %s: %w", req.Hotwords, err),
			}
		}
		cfg.Vocabulary.File = req.Hotwords
	}

	res, err := deps.resolve(cfg)
	if err != nil {
		return &cliExitError{code: exitConfig, err: err}
	}

	if req.WordTimestamps && (res.Runtime == models.RuntimeCrisp || res.Runtime == models.RuntimeLlama) {
		return &cliExitError{
			code: exitConfig,
			err: fmt.Errorf(
				"transcribe: --word-timestamps is not supported for %s (%s); supported runtimes are whisper.cpp and sherpa-onnx",
				cfg.Model, res.Runtime,
			),
		}
	}

	// Zero-length WAV: succeed immediately with empty text and words: [].
	if info.DataBytes == 0 {
		return writeTranscribeOutput(cmd.OutOrStdout(), req, cfg.Model, res, 0, speech.Result{
			Text:  "",
			Words: []speech.Word{},
		})
	}

	scratchDir, err := os.MkdirTemp("", "mavor-transcribe-*")
	if err != nil {
		return &cliExitError{
			code: 1,
			err:  fmt.Errorf("transcribe: create scratch directory: %w", err),
		}
	}
	defer os.RemoveAll(scratchDir)

	// Point Paths.Socket inside scratchDir so derived hotwords files never
	// collide with the daemon or concurrent `mavor transcribe` invocations.
	cfg.Paths.Socket = filepath.Join(scratchDir, "mavor.sock")

	logger := slog.New(slog.NewTextHandler(cmd.ErrOrStderr(), &slog.HandlerOptions{
		Level: slog.LevelWarn,
	}))

	t, err := deps.factory(cfg, res, logger, speech.FactoryOptions{
		PromptOverride: req.Prompt,
		ScratchDir:     scratchDir,
		Chunking:       cfg.Advanced.Chunking,
	})
	if err != nil {
		return &cliExitError{code: exitConfig, err: err}
	}
	if closer, ok := t.(io.Closer); ok {
		defer func() { _ = closer.Close() }()
	}

	parentCtx := cmd.Context()
	if parentCtx == nil {
		parentCtx = context.Background()
	}
	ctx, stop := signal.NotifyContext(parentCtx, os.Interrupt, syscall.SIGTERM)
	defer stop()

	var result speech.Result
	if req.WordTimestamps {
		wt, ok := t.(speech.WordTranscriber)
		if !ok {
			return &cliExitError{
				code: exitConfig,
				err: fmt.Errorf(
					"transcribe: --word-timestamps is not supported by %s (%s); supported runtimes are whisper.cpp and sherpa-onnx",
					cfg.Model, res.Runtime,
				),
			}
		}
		result, err = wt.TranscribeWords(ctx, audioPath)
		if err != nil {
			return &cliExitError{code: 1, err: err}
		}
	} else {
		text, err := t.Transcribe(ctx, audioPath)
		if err != nil {
			return &cliExitError{code: 1, err: err}
		}
		result.Text = text
	}

	result.Text = speech.StripNonSpeech(result.Text)
	if result.Words == nil {
		result.Words = []speech.Word{}
	}

	return writeTranscribeOutput(cmd.OutOrStdout(), req, cfg.Model, res, info.Duration.Seconds(), result)
}

func writeTranscribeOutput(w io.Writer, req speech.TranscribeRequest, model string, res speech.Resolution, durationSec float64, result speech.Result) error {
	if !req.JSON {
		_, err := fmt.Fprintln(w, result.Text)
		return err
	}

	payload := transcribeJSONOutput{
		Text:        result.Text,
		Model:       model,
		Runtime:     string(res.Runtime),
		Placement:   string(res.Placement),
		DurationSec: durationSec,
	}
	if req.WordTimestamps {
		words := result.Words
		if words == nil {
			words = []speech.Word{}
		}
		payload.Words = &words
	}

	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	return enc.Encode(payload)
}
