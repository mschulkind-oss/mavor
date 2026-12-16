package output

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSafeTmpDirOverridesFullOrStaleTMPDIR(t *testing.T) {
	runDir := t.TempDir()
	outDir := t.TempDir()
	staleTmp := filepath.Join(outDir, "stale-tmp")
	t.Setenv("XDG_RUNTIME_DIR", runDir)
	t.Setenv("TMPDIR", staleTmp)

	wantDir := filepath.Join(runDir, "mavor", "recordings")

	t.Run("RealLauncher.Run", func(t *testing.T) {
		out, err := (RealLauncher{}).Run(context.Background(), nil, "sh", "-c", `printf %s "$TMPDIR"`)
		if err != nil {
			t.Fatalf("RealLauncher.Run: %v", err)
		}
		if got := string(out); got != wantDir {
			t.Errorf("TMPDIR = %q, want %q", got, wantDir)
		}
	})

	t.Run("DefaultRunner", func(t *testing.T) {
		outFile := filepath.Join(outDir, "tmpdir.txt")
		err := DefaultRunner(context.Background(), "sh", []string{"-c", `printf %s "$TMPDIR" > "$1"`, "sh", outFile}, nil)
		if err != nil {
			t.Fatalf("DefaultRunner: %v", err)
		}
		got, err := os.ReadFile(outFile)
		if err != nil {
			t.Fatalf("ReadFile: %v", err)
		}
		if strings.TrimSpace(string(got)) != wantDir {
			t.Errorf("TMPDIR = %q, want %q", string(got), wantDir)
		}
	})

	t.Run("RealLauncher.Start", func(t *testing.T) {
		outFile := filepath.Join(outDir, "tmpdir-start.txt")
		cmd, err := (RealLauncher{}).Start(context.Background(), nil, "sh", "-c", `printf %s "$TMPDIR" > "$1"`, "sh", outFile)
		if err != nil {
			t.Fatalf("RealLauncher.Start: %v", err)
		}
		if err := cmd.Wait(); err != nil {
			t.Fatalf("Wait: %v", err)
		}
		got, err := os.ReadFile(outFile)
		if err != nil {
			t.Fatalf("ReadFile: %v", err)
		}
		if strings.TrimSpace(string(got)) != wantDir {
			t.Errorf("TMPDIR = %q, want %q", string(got), wantDir)
		}
	})
}
