package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPathsJSONHonorsXDGEnvAndHasZeroSideEffects(t *testing.T) {
	base := t.TempDir()
	cfgHome := filepath.Join(base, "cfg")
	cacheHome := filepath.Join(base, "cache")
	stateHome := filepath.Join(base, "state")
	runtimeDir := filepath.Join(base, "run")

	t.Setenv("HOME", filepath.Join(base, "home"))
	t.Setenv("XDG_CONFIG_HOME", cfgHome)
	t.Setenv("XDG_CACHE_HOME", cacheHome)
	t.Setenv("XDG_STATE_HOME", stateHome)
	t.Setenv("XDG_RUNTIME_DIR", runtimeDir)

	out, err := execCLI(t, "paths", "--json")
	if err != nil {
		t.Fatalf("mavor paths --json: %v\n%s", err, out)
	}

	var got pathsReport
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("unmarshal paths --json: %v\nout:\n%s", err, out)
	}

	want := pathsReport{
		Config:     filepath.Join(cfgHome, "mavor", "config.toml"),
		Cache:      filepath.Join(cacheHome, "mavor"),
		BenchCache: filepath.Join(cacheHome, "mavor-bench"),
		Models:     filepath.Join(cacheHome, "mavor", "models"),
		State:      filepath.Join(stateHome, "mavor"),
		History:    filepath.Join(stateHome, "mavor", "history.jsonl"),
		Log:        filepath.Join(stateHome, "mavor", "daemon.log"),
		Socket:     filepath.Join(runtimeDir, "mavor.sock"),
	}
	if got != want {
		t.Errorf("paths --json = %+v\nwant: %+v", got, want)
	}

	// Read-only verb must not create any directories or files.
	entries, err := os.ReadDir(base)
	if err != nil {
		t.Fatalf("ReadDir(%s): %v", base, err)
	}
	if len(entries) != 0 {
		t.Errorf("mavor paths --json created unexpected entries in %s: %v", base, entries)
	}
}

func TestPathsJSONReflectsConfigOverrides(t *testing.T) {
	base := t.TempDir()
	cfgHome := filepath.Join(base, "cfg")
	cacheHome := filepath.Join(base, "cache")
	stateHome := filepath.Join(base, "state")
	runtimeDir := filepath.Join(base, "run")

	t.Setenv("XDG_CONFIG_HOME", cfgHome)
	t.Setenv("XDG_CACHE_HOME", cacheHome)
	t.Setenv("XDG_STATE_HOME", stateHome)
	t.Setenv("XDG_RUNTIME_DIR", runtimeDir)

	cfgFile := filepath.Join(cfgHome, "mavor", "config.toml")
	if err := os.MkdirAll(filepath.Dir(cfgFile), 0o755); err != nil {
		t.Fatal(err)
	}
	cfgBody := `
[paths]
models = "/custom/models"
log = "/custom/mavor.log"
socket = "/custom/mavor.sock"
`
	if err := os.WriteFile(cfgFile, []byte(cfgBody), 0o644); err != nil {
		t.Fatal(err)
	}

	out, err := execCLI(t, "paths", "--json")
	if err != nil {
		t.Fatalf("mavor paths --json: %v", err)
	}

	var got pathsReport
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if got.Models != "/custom/models" {
		t.Errorf("Models = %q, want /custom/models", got.Models)
	}
	if got.Log != "/custom/mavor.log" {
		t.Errorf("Log = %q, want /custom/mavor.log", got.Log)
	}
	if got.Socket != "/custom/mavor.sock" {
		t.Errorf("Socket = %q, want /custom/mavor.sock", got.Socket)
	}
}

func TestPathsHumanOutput(t *testing.T) {
	base := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(base, "cfg"))
	t.Setenv("XDG_CACHE_HOME", filepath.Join(base, "cache"))
	t.Setenv("XDG_STATE_HOME", filepath.Join(base, "state"))
	t.Setenv("XDG_RUNTIME_DIR", filepath.Join(base, "run"))

	out, err := execCLI(t, "paths")
	if err != nil {
		t.Fatalf("mavor paths: %v", err)
	}
	for _, want := range []string{"config:", "cache:", "bench_cache:", "models:", "log:", "socket:"} {
		if !strings.Contains(out, want) {
			t.Errorf("mavor paths output missing %q:\n%s", want, out)
		}
	}
}
