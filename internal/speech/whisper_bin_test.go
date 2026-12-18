package speech

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestResolveWhisperBinary(t *testing.T) {
	t.Run("PATH takes precedence", func(t *testing.T) {
		home := t.TempDir()
		t.Setenv("HOME", home)
		t.Setenv("XDG_DATA_HOME", filepath.Join(home, ".local", "share"))

		pathDir := t.TempDir()
		bin := filepath.Join(pathDir, "whisper-cli")
		if err := os.WriteFile(bin, []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		t.Setenv("PATH", pathDir)

		got, err := ResolveWhisperBinary("whisper-cli")
		if err != nil {
			t.Fatalf("ResolveWhisperBinary() error = %v", err)
		}
		if got != bin {
			t.Errorf("ResolveWhisperBinary() = %q, want %q", got, bin)
		}
	})

	t.Run("falls back to ~/.local/bin", func(t *testing.T) {
		home := t.TempDir()
		t.Setenv("HOME", home)
		t.Setenv("XDG_DATA_HOME", filepath.Join(home, ".local", "share"))
		t.Setenv("PATH", t.TempDir())

		localBin := filepath.Join(home, ".local", "bin", "whisper-server")
		if err := os.MkdirAll(filepath.Dir(localBin), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(localBin, []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}

		got, err := ResolveWhisperBinary("whisper-server")
		if err != nil {
			t.Fatalf("ResolveWhisperBinary() error = %v", err)
		}
		if got != localBin {
			t.Errorf("ResolveWhisperBinary() = %q, want %q", got, localBin)
		}
	})

	t.Run("falls back to XDG_DATA_HOME/mavor/whisper", func(t *testing.T) {
		home := t.TempDir()
		dataHome := filepath.Join(home, "xdg-data")
		t.Setenv("HOME", home)
		t.Setenv("XDG_DATA_HOME", dataHome)
		t.Setenv("PATH", t.TempDir())

		dataBin := filepath.Join(dataHome, "mavor", "whisper", "whisper-cli")
		if err := os.MkdirAll(filepath.Dir(dataBin), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(dataBin, []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}

		got, err := ResolveWhisperBinary("whisper-cli")
		if err != nil {
			t.Fatalf("ResolveWhisperBinary() error = %v", err)
		}
		if got != dataBin {
			t.Errorf("ResolveWhisperBinary() = %q, want %q", got, dataBin)
		}
	})

	t.Run("ignores non-executable files and returns ErrNotFound", func(t *testing.T) {
		home := t.TempDir()
		dataHome := filepath.Join(home, "xdg-data")
		t.Setenv("HOME", home)
		t.Setenv("XDG_DATA_HOME", dataHome)
		t.Setenv("PATH", t.TempDir())

		nonExec := filepath.Join(dataHome, "mavor", "whisper", "whisper-cli")
		if err := os.MkdirAll(filepath.Dir(nonExec), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(nonExec, []byte("not executable"), 0o644); err != nil {
			t.Fatal(err)
		}

		_, err := ResolveWhisperBinary("whisper-cli")
		if !errors.Is(err, exec.ErrNotFound) {
			t.Errorf("ResolveWhisperBinary() error = %v, want errors.Is(exec.ErrNotFound)", err)
		}
	})
}
