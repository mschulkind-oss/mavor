package speech

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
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
