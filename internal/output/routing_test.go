package output

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"

	"github.com/mschulkind-oss/mavor/internal/config"
)

type stubInspector struct {
	win   WindowInfo
	err   error
	calls int
}

func (s *stubInspector) FocusedWindow(context.Context) (WindowInfo, error) {
	s.calls++
	return s.win, s.err
}

type logRecord struct {
	level slog.Level
	msg   string
	attrs map[string]any
}

type captureHandler struct {
	mu      sync.Mutex
	records []logRecord
}

func (h *captureHandler) Enabled(context.Context, slog.Level) bool { return true }

func (h *captureHandler) Handle(_ context.Context, r slog.Record) error {
	attrs := make(map[string]any)
	r.Attrs(func(a slog.Attr) bool {
		attrs[a.Key] = a.Value.Any()
		return true
	})
	h.mu.Lock()
	h.records = append(h.records, logRecord{
		level: r.Level,
		msg:   r.Message,
		attrs: attrs,
	})
	h.mu.Unlock()
	return nil
}

func (h *captureHandler) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h *captureHandler) WithGroup(string) slog.Handler      { return h }

func (h *captureHandler) Records() []logRecord {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]logRecord, len(h.records))
	copy(out, h.records)
	return out
}

func TestRoutingDispatcher_DeduplicationStartupCleanupAndClose(t *testing.T) {
	base := config.Default().Output
	base.Rules = []config.OutputRule{
		{AppID: "kitty", Mode: config.OutputModeCopyOnly},
		{Class: "Slack", PasteChord: "ctrl+v"},
		{AppID: "foot", Mode: config.OutputModeCopyOnly}, // duplicate of rule 0
		{Class: "Code", PasteChord: "ctrl+v"},            // duplicate of rule 1
	}

	var built []config.Output
	var closed []string
	var mocks []*Mock

	rd, err := NewRoutingDispatcher(base, &stubInspector{}, func(cfg config.Output) (Dispatcher, func() error, error) {
		built = append(built, cfg)
		m := &Mock{}
		mocks = append(mocks, m)
		tag := cfg.Mode + ":" + cfg.PasteChord
		return m, func() error {
			closed = append(closed, tag)
			return nil
		}, nil
	}, nil)
	if err != nil {
		t.Fatalf("NewRoutingDispatcher failed: %v", err)
	}

	// Expected unique configs: base + copy-only + ctrl+v = 3
	if len(built) != 3 {
		t.Fatalf("built %d dispatchers, want 3 deduplicated dispatchers", len(built))
	}

	if err := rd.Close(); err != nil {
		t.Fatalf("Close failed: %v", err)
	}
	if len(closed) != 3 {
		t.Fatalf("closed %d closers, want 3", len(closed))
	}
	// Idempotent second Close should not close again.
	if err := rd.Close(); err != nil {
		t.Fatalf("second Close failed: %v", err)
	}
	if len(closed) != 3 {
		t.Fatalf("second Close triggered extra closes: %d", len(closed))
	}

	// Startup failure cleans up already-built closers.
	var partialClosed int
	boom := errors.New("builder failed")
	_, err = NewRoutingDispatcher(base, &stubInspector{}, func(cfg config.Output) (Dispatcher, func() error, error) {
		if cfg.PasteChord == "ctrl+v" {
			return nil, nil, boom
		}
		return &Mock{}, func() error {
			partialClosed++
			return nil
		}, nil
	}, nil)
	if !errors.Is(err, boom) {
		t.Fatalf("got err=%v, want %v", err, boom)
	}
	if partialClosed != 2 {
		t.Fatalf("cleaned up %d closers on startup failure, want 2 (base + rule 0)", partialClosed)
	}
}

func TestRoutingDispatcher_EmitAndLogging(t *testing.T) {
	base := config.Default().Output
	base.Rules = []config.OutputRule{
		{AppID: "kitty", Title: "*nvim*", Mode: config.OutputModeCopyOnly},
		{Class: "Slack", PasteChord: "ctrl+v"},
	}

	dispatchersByMode := make(map[string]*Mock)
	ins := &stubInspector{}
	handler := &captureHandler{}
	logger := slog.New(handler)

	rd, err := NewRoutingDispatcher(base, ins, func(cfg config.Output) (Dispatcher, func() error, error) {
		m := &Mock{}
		dispatchersByMode[cfg.Mode+"|"+cfg.PasteChord] = m
		return m, nil, nil
	}, logger)
	if err != nil {
		t.Fatalf("NewRoutingDispatcher failed: %v", err)
	}

	// 1. Empty/whitespace short-circuits before FocusedWindow.
	if err := rd.Emit(context.Background(), "   \n\t  "); err != nil {
		t.Fatalf("empty Emit failed: %v", err)
	}
	if ins.calls != 0 {
		t.Fatalf("inspector called %d times on whitespace, want 0", ins.calls)
	}

	// 2. Unset SWAYSOCK -> WARN + fallback to default.
	ins.err = ErrNoSwaySock
	if err := rd.Emit(context.Background(), "hello default"); err != nil {
		t.Fatalf("Emit on ErrNoSwaySock failed: %v", err)
	}
	defaultMock := dispatchersByMode[base.Mode+"|"+base.PasteChord]
	if got := defaultMock.Calls(); len(got) != 1 || got[0] != "hello default" {
		t.Fatalf("defaultMock calls = %v", got)
	}

	// 3. IPC error -> WARN + fallback to default.
	ins.err = errors.New("dial failed")
	if err := rd.Emit(context.Background(), "hello error"); err != nil {
		t.Fatalf("Emit on IPC error failed: %v", err)
	}
	if got := defaultMock.Calls(); len(got) != 2 || got[1] != "hello error" {
		t.Fatalf("defaultMock calls = %v", got)
	}

	// 4. No match -> DEBUG + fallback to default.
	ins.err = nil
	ins.win = WindowInfo{AppID: "firefox", Title: "Docs", Compositor: "sway"}
	if err := rd.Emit(context.Background(), "hello nomatch"); err != nil {
		t.Fatalf("Emit on no-match failed: %v", err)
	}
	if got := defaultMock.Calls(); len(got) != 3 || got[2] != "hello nomatch" {
		t.Fatalf("defaultMock calls = %v", got)
	}

	// 5. Rule match -> routed dispatcher + INFO log without title, DEBUG log with title.
	ins.win = WindowInfo{AppID: "kitty", Title: "secret-project nvim", Compositor: "sway"}
	if err := rd.Emit(context.Background(), "hello kitty"); err != nil {
		t.Fatalf("Emit on match failed: %v", err)
	}
	copyMock := dispatchersByMode[config.OutputModeCopyOnly+"|"+base.PasteChord]
	if got := copyMock.Calls(); len(got) != 1 || got[0] != "hello kitty" {
		t.Fatalf("copyMock calls = %v", got)
	}

	records := handler.Records()
	var warnCount, debugNoMatch, infoMatch, debugTitle int
	for _, rec := range records {
		switch {
		case rec.level == slog.LevelWarn:
			warnCount++
		case rec.level == slog.LevelDebug && strings.Contains(rec.msg, "no active-window rule matched"):
			debugNoMatch++
		case rec.level == slog.LevelInfo && rec.msg == "output: routed by active window":
			infoMatch++
			if _, hasTitle := rec.attrs["title"]; hasTitle {
				t.Fatalf("INFO log must not include title, got attrs: %v", rec.attrs)
			}
			for _, key := range []string{"rule_index", "app_id", "class", "mode", "paste_chord", "inspect_ms"} {
				if _, ok := rec.attrs[key]; !ok {
					t.Fatalf("INFO log missing attr %q: %v", key, rec.attrs)
				}
			}
		case rec.level == slog.LevelDebug && rec.attrs["title"] == "secret-project nvim":
			debugTitle++
		}
	}
	if warnCount != 2 || debugNoMatch != 1 || infoMatch != 1 || debugTitle != 1 {
		t.Fatalf("unexpected log counts: warn=%d debugNoMatch=%d infoMatch=%d debugTitle=%d", warnCount, debugNoMatch, infoMatch, debugTitle)
	}
}
