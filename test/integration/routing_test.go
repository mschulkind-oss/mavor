//go:build integration

package integration

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/mavor/internal/config"
	"github.com/mschulkind-oss/mavor/internal/output"
)

func TestActiveWindowOutputRoutingRealSway(t *testing.T) {
	h := Start(t, Options{Width: 800, Height: 600})

	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	flags, err := exec.Command("pkg-config", "--cflags", "--libs", "gtk4").Output()
	if err != nil {
		t.Fatalf("GTK4 prerequisite: %v", err)
	}
	binary := filepath.Join(h.XDGRuntime, "routing-window")
	args := append([]string{filepath.Join(root, "test/gnome/client/consumer.c"), "-o", binary}, strings.Fields(string(flags))...)
	if out, err := exec.Command("cc", args...).CombinedOutput(); err != nil {
		t.Fatalf("build GTK4 window: %v: %s", err, out)
	}

	const (
		titleAlpha = "mavor-route-alpha"
		titleBeta  = "mavor-route-beta"
	)

	var children []*stagingProcess
	launchWindow := func(title string) {
		env := append(os.Environ(), h.Env()...)
		env = append(env, "GTK_A11Y=none", "GSK_RENDERER=cairo")
		cmd, stop, err := launchStagingProcess(env, testLogger{prefix: title, h: h}, binary, title)
		if err != nil {
			t.Fatalf("launch %s: %v", title, err)
		}
		t.Cleanup(stop)
		children = append(children, cmd)
	}

	launchWindow(titleAlpha)
	launchWindow(titleBeta)

	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		for _, child := range children {
			if err := child.alive(); err != nil {
				t.Fatalf("window exited early: %v", err)
			}
		}
		var tree map[string]any
		if err := json.Unmarshal([]byte(h.swaymsg("-t", "get_tree")), &tree); err != nil {
			t.Fatal(err)
		}
		seenAlpha, seenBeta := false, false
		var visit func(map[string]any)
		visit = func(n map[string]any) {
			switch n["name"] {
			case titleAlpha:
				seenAlpha = true
			case titleBeta:
				seenBeta = true
			}
			for _, key := range []string{"nodes", "floating_nodes"} {
				children, _ := n[key].([]any)
				for _, child := range children {
					visit(child.(map[string]any))
				}
			}
		}
		visit(tree)
		if seenAlpha && seenBeta {
			break
		}
		if time.Now().Add(50 * time.Millisecond).After(deadline) {
			t.Fatalf("timed out waiting for windows to map (alpha=%v beta=%v)", seenAlpha, seenBeta)
		}
		time.Sleep(50 * time.Millisecond)
	}

	t.Setenv("SWAYSOCK", h.SwaySock)

	cfg := config.Default().Output
	cfg.Rules = []config.OutputRule{
		{Title: "*route-alpha*", PasteChord: "ctrl+shift+v"},
		{Title: "*route-beta*", Mode: config.OutputModeCopyOnly},
	}

	defaultMock := &output.Mock{}
	alphaMock := &output.Mock{}
	betaMock := &output.Mock{}

	rd, err := output.NewRoutingDispatcher(cfg, output.NewSwayInspector(), func(c config.Output) (output.Dispatcher, func() error, error) {
		switch {
		case c.Mode == config.OutputModeCopyOnly:
			return betaMock, nil, nil
		case c.PasteChord == "ctrl+shift+v":
			return alphaMock, nil, nil
		default:
			return defaultMock, nil, nil
		}
	}, slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := rd.Close(); err != nil {
			t.Errorf("Close() error: %v", err)
		}
	}()

	ctx := context.Background()

	h.swaymsg(fmt.Sprintf(`[title="^%s$"] focus`, titleAlpha))
	if err := rd.Emit(ctx, "hello alpha"); err != nil {
		t.Fatalf("Emit(alpha): %v", err)
	}

	h.swaymsg(fmt.Sprintf(`[title="^%s$"] focus`, titleBeta))
	if err := rd.Emit(ctx, "hello beta"); err != nil {
		t.Fatalf("Emit(beta): %v", err)
	}

	h.swaymsg("workspace 2")
	if err := rd.Emit(ctx, "hello default"); err != nil {
		t.Fatalf("Emit(default): %v", err)
	}

	if got := alphaMock.Calls(); len(got) != 1 || got[0] != "hello alpha" {
		t.Fatalf("alphaMock.Calls() = %v, want [hello alpha]", got)
	}
	if got := betaMock.Calls(); len(got) != 1 || got[0] != "hello beta" {
		t.Fatalf("betaMock.Calls() = %v, want [hello beta]", got)
	}
	if got := defaultMock.Calls(); len(got) != 1 || got[0] != "hello default" {
		t.Fatalf("defaultMock.Calls() = %v, want [hello default]", got)
	}
}
