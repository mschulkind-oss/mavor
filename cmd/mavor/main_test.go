package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestVersionOutput(t *testing.T) {
	if err := runVersion(); err != nil {
		t.Fatalf("runVersion() error = %v", err)
	}
}

// Several clones of this repo install to the same ~/.local/bin/mavor, so the
// version line has to name the commit it was built from — otherwise there is
// no way to tell which tree produced the running binary.
func TestVersionStringIdentifiesTheBuild(t *testing.T) {
	Commit = "abc1234-dirty"
	BuildTime = "2026-08-31T12:00:00Z"
	t.Cleanup(func() { Commit, BuildTime = "unknown", "unknown" })

	got := versionString()
	for _, want := range []string{Version, Commit, BuildTime, BuildTags} {
		if !strings.Contains(got, want) {
			t.Errorf("versionString() = %q, missing %q", got, want)
		}
	}
}

func TestConfigCommands(t *testing.T) {
	tmpDir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", tmpDir)

	// 1. Config path
	if err := execCLIErr(t, "config", "path"); err != nil {
		t.Fatalf("mavor config path error = %v", err)
	}

	// 2. Config init
	if err := execCLIErr(t, "config", "init"); err != nil {
		t.Fatalf("mavor config init error = %v", err)
	}

	// Verify file was written
	cfgPath := filepath.Join(tmpDir, "mavor", "config.toml")
	if _, err := os.Stat(cfgPath); err != nil {
		t.Fatalf("config file was not created at %s: %v", cfgPath, err)
	}

	// 3. Config init duplicate without force fails
	if err := execCLIErr(t, "config", "init"); err == nil {
		t.Fatalf("expected error re-initializing without --force, got nil")
	}

	// 4. Config init with force succeeds
	if err := execCLIErr(t, "config", "init", "--force"); err != nil {
		t.Fatalf("mavor config init --force error = %v", err)
	}

	// 5. Config show
	if err := execCLIErr(t, "config", "show"); err != nil {
		t.Fatalf("mavor config show error = %v", err)
	}
}

// The scaffold is the only description of the preview most users will ever
// read, and it used to promise "real-time incremental typing while speaking" —
// a feature the daemon does not have: the preview paints the overlay and the
// text is typed once, when transcription finishes.
func TestScaffoldDoesNotPromiseIncrementalTyping(t *testing.T) {
	tmpDir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", tmpDir)
	if err := execCLIErr(t, "config", "init"); err != nil {
		t.Fatalf("mavor config init error = %v", err)
	}
	data, err := os.ReadFile(filepath.Join(tmpDir, "mavor", "config.toml"))
	if err != nil {
		t.Fatal(err)
	}
	scaffold := string(data)
	if strings.Contains(scaffold, "incremental typing") {
		t.Error("the scaffold promises incremental typing; the preview only paints the overlay")
	}
	if !strings.Contains(scaffold, "typed once") {
		t.Error("the scaffold does not tell the reader the text is typed once, when transcription finishes")
	}
	if !strings.Contains(scaffold, "The preview types nothing") {
		t.Error("the scaffold does not say outright that the preview never emits text")
	}
}

func TestServiceShow(t *testing.T) {
	if err := runServiceShow(); err != nil {
		t.Fatalf("runServiceShow() error = %v", err)
	}
}

func TestModelsList(t *testing.T) {
	tmpDir := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", tmpDir)

	// Empty list
	if err := execCLIErr(t, "models", "list"); err != nil {
		t.Fatalf("mavor models list error = %v", err)
	}

	// Create fake model files
	modelDir := filepath.Join(tmpDir, "mavor", "models")
	if err := os.MkdirAll(modelDir, 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(modelDir, "ggml-base.en.bin"), []byte("test"), 0o644)

	// List with model
	if err := execCLIErr(t, "models", "list"); err != nil {
		t.Fatalf("mavor models list with model error = %v", err)
	}
}

func TestDoctorRuns(t *testing.T) {
	// Doctor may return non-zero in test environment (e.g. no physical display), but should execute cleanly without panic
	_ = execCLIErr(t, "doctor")
}

func stubSetupTools(t *testing.T) {
	t.Helper()
	binDir := t.TempDir()
	for _, name := range []string{"parec", "wtype", "wl-copy", "wl-paste", "whisper-cli", "whisper-server"} {
		if err := os.WriteFile(filepath.Join(binDir, name), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", binDir)
}

func TestSetupCommand(t *testing.T) {
	tmpDir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", tmpDir)
	t.Setenv("XDG_CACHE_HOME", tmpDir)
	t.Setenv("XDG_DATA_HOME", tmpDir)
	// HOME as well as the XDG roots: setup's last step writes a systemd unit,
	// and a $HOME left pointing at the real one is how this test came to
	// overwrite a developer's own mavor.service. See
	// TestServiceInstallStaysInsideConfigHome.
	t.Setenv("HOME", tmpDir)
	stubSetupTools(t)

	modelDir := filepath.Join(tmpDir, "mavor", "models")
	if err := os.MkdirAll(modelDir, 0o755); err != nil {
		t.Fatal(err)
	}
	stubInstalledModels(t, modelDir)

	if err := execCLIErr(t, "setup"); err != nil {
		t.Fatalf("mavor setup error = %v", err)
	}

	cfgPath := filepath.Join(tmpDir, "mavor", "config.toml")
	if _, err := os.Stat(cfgPath); err != nil {
		t.Fatalf("config file was not created by setup at %s: %v", cfgPath, err)
	}
}

func TestLogsCommand(t *testing.T) {
	tmpDir := t.TempDir()
	logFile := filepath.Join(tmpDir, "daemon.log")
	_ = os.WriteFile(logFile, []byte("time=2026-08-16 level=INFO msg=\"daemon started\"\n"), 0o644)

	if err := execCLIErr(t, "logs", "--file", logFile, "-n10"); err != nil {
		t.Fatalf("mavor logs error = %v", err)
	}
}

func TestDoctorFixPreservesExistingConfig(t *testing.T) {
	tmpDir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", tmpDir)
	t.Setenv("XDG_CACHE_HOME", tmpDir)
	t.Setenv("XDG_DATA_HOME", tmpDir)
	t.Setenv("HOME", tmpDir)
	stubSetupTools(t)

	configDir := filepath.Join(tmpDir, "mavor")
	if err := os.MkdirAll(configDir, 0o755); err != nil {
		t.Fatal(err)
	}
	cfgPath := filepath.Join(configDir, "config.toml")
	customContent := "model = \"whisper-tiny.en\"\n"
	if err := os.WriteFile(cfgPath, []byte(customContent), 0o644); err != nil {
		t.Fatal(err)
	}

	modelDir := filepath.Join(tmpDir, "mavor", "models")
	if err := os.MkdirAll(modelDir, 0o755); err != nil {
		t.Fatal(err)
	}
	stubInstalledModels(t, modelDir)

	_ = execCLIErr(t, "doctor", "--fix")

	gotContent, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatalf("failed to read config: %v", err)
	}
	if string(gotContent) != customContent {
		t.Fatalf("doctor --fix overwrote existing config:\ngot:\n%s\nwant:\n%s", string(gotContent), customContent)
	}
}
