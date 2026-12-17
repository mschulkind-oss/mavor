package speech

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
)

func TestCrispServerCommand_Flags(t *testing.T) {
	cmd := CrispServerCommand(context.Background(), SupervisorConfig{
		BinaryPath:   "/usr/local/bin/crispasr",
		ModelPath:    "/models/crisp/cohere-transcribe-2.0/cohere-transcribe-2-q4_k.gguf",
		Threads:      6,
		NoGPU:        false,
		ServerSocket: "http://127.0.0.1:8123",
	})

	if cmd.Path != "/usr/local/bin/crispasr" {
		t.Errorf("Path = %q, want /usr/local/bin/crispasr", cmd.Path)
	}
	want := []string{
		"/usr/local/bin/crispasr",
		"--server",
		"-m", "/models/crisp/cohere-transcribe-2.0/cohere-transcribe-2-q4_k.gguf",
		"-t", "6",
		"--host", "127.0.0.1",
		"--port", "8123",
	}
	if !slices.Equal(cmd.Args, want) {
		t.Errorf("Args = %v, want %v", cmd.Args, want)
	}

	cmdNoGPU := CrispServerCommand(context.Background(), SupervisorConfig{
		BinaryPath:   "crispasr",
		ModelPath:    "/models/m.gguf",
		NoGPU:        true,
		ServerSocket: "127.0.0.1:9000",
	})
	if !slices.Contains(cmdNoGPU.Args, "--no-gpu") {
		t.Errorf("NoGPU=true did not include --no-gpu in %v", cmdNoGPU.Args)
	}
}

func TestCrispModelPath(t *testing.T) {
	dir := t.TempDir()
	modelDir := CrispModelDir(dir, "cohere-transcribe-2.0")
	if err := os.MkdirAll(modelDir, 0o755); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(modelDir, "cohere-transcribe-2-q4_k.gguf")
	if err := os.WriteFile(file, []byte("gguf"), 0o644); err != nil {
		t.Fatal(err)
	}

	got, err := CrispModelPath(dir, "cohere-transcribe-2.0")
	if err != nil {
		t.Fatalf("CrispModelPath failed: %v", err)
	}
	if got != file {
		t.Errorf("CrispModelPath = %q, want %q", got, file)
	}

	// Custom hand-placed model falls back to first .gguf in directory.
	customDir := CrispModelDir(dir, "custom-crisp")
	if err := os.MkdirAll(customDir, 0o755); err != nil {
		t.Fatal(err)
	}
	customFile := filepath.Join(customDir, "weights.gguf")
	if err := os.WriteFile(customFile, []byte("gguf"), 0o644); err != nil {
		t.Fatal(err)
	}
	gotCustom, err := CrispModelPath(dir, "custom-crisp")
	if err != nil {
		t.Fatalf("CrispModelPath custom failed: %v", err)
	}
	if gotCustom != customFile {
		t.Errorf("CrispModelPath custom = %q, want %q", gotCustom, customFile)
	}
}

func TestCrispServerInferenceRoundTrip(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/health":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"status":"ok","backend":"cohere"}`))
		case "/inference":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"text":    "Hello from Cohere Transcribe 2.",
				"backend": "cohere",
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	wav := filepath.Join(t.TempDir(), "test.wav")
	if err := os.WriteFile(wav, []byte("RIFF....WAVEfmt "), 0o644); err != nil {
		t.Fatal(err)
	}

	st := NewServerTranscriber(srv.URL)
	st.Model = "cohere-transcribe-2.0"
	got, err := st.Transcribe(context.Background(), wav)
	if err != nil {
		t.Fatalf("Transcribe failed: %v", err)
	}
	if got != "Hello from Cohere Transcribe 2." {
		t.Errorf("Transcribe = %q, want %q", got, "Hello from Cohere Transcribe 2.")
	}
}

func TestResolveCrispBinary(t *testing.T) {
	t.Run("prefers PATH when present", func(t *testing.T) {
		pathDir := t.TempDir()
		home := t.TempDir()
		t.Setenv("PATH", pathDir)
		t.Setenv("HOME", home)
		t.Setenv("XDG_DATA_HOME", filepath.Join(home, ".local", "share"))

		bin := filepath.Join(pathDir, "crispasr")
		if err := os.WriteFile(bin, []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}

		got, err := ResolveCrispBinary()
		if err != nil {
			t.Fatalf("ResolveCrispBinary() error = %v", err)
		}
		if got != bin {
			t.Errorf("ResolveCrispBinary() = %q, want %q", got, bin)
		}
	})

	t.Run("falls back to ~/.local/bin/crispasr", func(t *testing.T) {
		home := t.TempDir()
		t.Setenv("PATH", t.TempDir())
		t.Setenv("HOME", home)
		t.Setenv("XDG_DATA_HOME", filepath.Join(home, ".local", "share"))

		localBin := filepath.Join(home, ".local", "bin", "crispasr")
		if err := os.MkdirAll(filepath.Dir(localBin), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(localBin, []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}

		got, err := ResolveCrispBinary()
		if err != nil {
			t.Fatalf("ResolveCrispBinary() error = %v", err)
		}
		if got != localBin {
			t.Errorf("ResolveCrispBinary() = %q, want %q", got, localBin)
		}
	})

	t.Run("falls back to XDG_DATA_HOME/mavor/crispasr/crispasr", func(t *testing.T) {
		home := t.TempDir()
		dataHome := t.TempDir()
		t.Setenv("PATH", t.TempDir())
		t.Setenv("HOME", home)
		t.Setenv("XDG_DATA_HOME", dataHome)

		dataBin := filepath.Join(dataHome, "mavor", "crispasr", "crispasr")
		if err := os.MkdirAll(filepath.Dir(dataBin), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(dataBin, []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}

		got, err := ResolveCrispBinary()
		if err != nil {
			t.Fatalf("ResolveCrispBinary() error = %v", err)
		}
		if got != dataBin {
			t.Errorf("ResolveCrispBinary() = %q, want %q", got, dataBin)
		}
	})

	t.Run("ignores non-executable file and returns ErrNotFound", func(t *testing.T) {
		home := t.TempDir()
		t.Setenv("PATH", t.TempDir())
		t.Setenv("HOME", home)
		t.Setenv("XDG_DATA_HOME", filepath.Join(home, ".local", "share"))

		localBin := filepath.Join(home, ".local", "bin", "crispasr")
		if err := os.MkdirAll(filepath.Dir(localBin), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(localBin, []byte("not-exec"), 0o644); err != nil {
			t.Fatal(err)
		}

		_, err := ResolveCrispBinary()
		if !errors.Is(err, exec.ErrNotFound) {
			t.Errorf("ResolveCrispBinary() error = %v, want errors.Is(exec.ErrNotFound)", err)
		}
	})
}
