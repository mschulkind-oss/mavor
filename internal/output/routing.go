package output

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/mschulkind-oss/mavor/internal/config"
)

// DispatcherBuilder constructs a concrete Dispatcher and optional closer for
// an effective output configuration.
type DispatcherBuilder func(cfg config.Output) (Dispatcher, func() error, error)

type outputKey struct {
	mode             string
	pasteChord       string
	clipboardBackend string
	copyCommand      string
	hasTypingDelay   bool
	typingDelayMS    int
}

func makeOutputKey(eff EffectiveOutput) outputKey {
	k := outputKey{
		mode:             eff.Mode,
		pasteChord:       eff.PasteChord,
		clipboardBackend: eff.ClipboardBackend,
		copyCommand:      fmt.Sprintf("%q", eff.CopyCommand),
	}
	if eff.TypingDelayMS != nil {
		k.hasTypingDelay = true
		k.typingDelayMS = *eff.TypingDelayMS
	}
	return k
}

func effectiveFromConfig(base config.Output) EffectiveOutput {
	return EffectiveOutput{
		Mode:             base.Mode,
		PasteChord:       base.PasteChord,
		ClipboardBackend: base.ClipboardBackend,
		CopyCommand:      base.CopyCommand,
		TypingDelayMS:    base.TypingDelayMS,
	}
}

func applyRuleOverrides(eff EffectiveOutput, rule config.OutputRule) EffectiveOutput {
	if rule.Mode != "" {
		eff.Mode = rule.Mode
	}
	if rule.PasteChord != "" {
		eff.PasteChord = rule.PasteChord
	}
	if rule.TypingDelayMS != nil {
		eff.TypingDelayMS = rule.TypingDelayMS
	}
	return eff
}

// RoutingDispatcher routes each emission to a pre-constructed Dispatcher
// matching the focused window's active-window rule, falling back to the
// top-level [output] dispatcher when no rule matches or inspection fails.
type RoutingDispatcher struct {
	base        config.Output
	inspector   WindowInspector
	logger      *slog.Logger
	defaultDisp Dispatcher
	dispatchers map[outputKey]Dispatcher

	closeMu sync.Mutex
	closed  bool
	closers []func() error
}

// NewRoutingDispatcher pre-constructs and deduplicates concrete dispatchers for
// base and every rule in base.Rules. If any constructor fails, already-built
// closers are closed before returning the error.
func NewRoutingDispatcher(base config.Output, inspector WindowInspector, build DispatcherBuilder, logger *slog.Logger) (*RoutingDispatcher, error) {
	if build == nil {
		return nil, errors.New("output: dispatcher builder is nil")
	}
	if inspector == nil {
		inspector = NewSwayInspector()
	}
	if logger == nil {
		logger = slog.Default()
	}

	dispatchers := make(map[outputKey]Dispatcher)
	var closers []func() error
	cleanup := func() {
		for _, c := range closers {
			if c != nil {
				_ = c()
			}
		}
	}

	defaultEff := effectiveFromConfig(base)
	defaultDisp, defaultCloser, err := build(defaultEff.ConfigOutput())
	if err != nil {
		return nil, err
	}
	dispatchers[makeOutputKey(defaultEff)] = defaultDisp
	if defaultCloser != nil {
		closers = append(closers, defaultCloser)
	}

	for _, rule := range base.Rules {
		ruleEff := applyRuleOverrides(defaultEff, rule)
		key := makeOutputKey(ruleEff)
		if _, exists := dispatchers[key]; exists {
			continue
		}
		disp, c, err := build(ruleEff.ConfigOutput())
		if err != nil {
			cleanup()
			return nil, err
		}
		dispatchers[key] = disp
		if c != nil {
			closers = append(closers, c)
		}
	}

	return &RoutingDispatcher{
		base:        base,
		inspector:   inspector,
		logger:      logger,
		defaultDisp: defaultDisp,
		dispatchers: dispatchers,
		closers:     closers,
	}, nil
}

// Emit inspects the currently focused window and dispatches text through the
// matching rule's pre-constructed Dispatcher, or the top-level default.
func (r *RoutingDispatcher) Emit(ctx context.Context, text string) error {
	if CleanText(text) == "" {
		return nil
	}

	inspectCtx, cancel := context.WithTimeout(ctx, DefaultInspectTimeout)
	start := time.Now()
	win, err := r.inspector.FocusedWindow(inspectCtx)
	inspectMS := time.Since(start).Milliseconds()
	cancel()

	if err != nil {
		if errors.Is(err, ErrNoSwaySock) {
			r.logger.Warn("output: active-window lookup unavailable; using default", "err", err, "inspect_ms", inspectMS)
		} else {
			r.logger.Warn("output: active-window lookup failed; using default", "err", err, "inspect_ms", inspectMS)
		}
		return r.defaultDisp.Emit(ctx, text)
	}

	eff, idx := ResolveEffectiveOutput(r.base, r.base.Rules, win)
	if idx < 0 {
		r.logger.Debug("output: no active-window rule matched; using default",
			"app_id", win.AppID,
			"class", win.Class,
			"title", win.Title,
			"inspect_ms", inspectMS,
		)
		return r.defaultDisp.Emit(ctx, text)
	}

	r.logger.Info("output: routed by active window",
		"rule_index", idx,
		"app_id", win.AppID,
		"class", win.Class,
		"mode", eff.Mode,
		"paste_chord", eff.PasteChord,
		"inspect_ms", inspectMS,
	)
	r.logger.Debug("output: active-window match details",
		"rule_index", idx,
		"title", win.Title,
	)

	disp := r.dispatchers[makeOutputKey(eff)]
	if disp == nil {
		disp = r.defaultDisp
	}
	return disp.Emit(ctx, text)
}

// Close idempotently closes every unique owned closer.
func (r *RoutingDispatcher) Close() error {
	r.closeMu.Lock()
	if r.closed {
		r.closeMu.Unlock()
		return nil
	}
	r.closed = true
	closers := r.closers
	r.closers = nil
	r.closeMu.Unlock()

	var errs []error
	for _, c := range closers {
		if c != nil {
			if err := c(); err != nil {
				errs = append(errs, err)
			}
		}
	}
	return errors.Join(errs...)
}
