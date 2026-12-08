package speech

import (
	"context"
	"fmt"
	"os/exec"
)

// CrispServerCommand constructs the exec.Cmd to start `crispasr --server` for
// a GGUF/GGML speech model. CrispASR serves OpenAI/whisper.cpp-compatible
// POST /inference and GET /health endpoints natively.
func CrispServerCommand(ctx context.Context, cfg SupervisorConfig) *exec.Cmd {
	binary := cfg.BinaryPath
	if binary == "" {
		if path, err := exec.LookPath("crispasr"); err == nil {
			binary = path
		} else {
			binary = "crispasr"
		}
	}

	args := []string{"--server"}
	if cfg.ModelPath != "" {
		args = append(args, "-m", cfg.ModelPath)
	}
	if cfg.Threads > 0 {
		args = append(args, "-t", fmt.Sprint(cfg.Threads))
	}
	if cfg.NoGPU {
		args = append(args, "--no-gpu")
	}

	host, port := hostPort(cfg.ServerSocket)
	if host != "" {
		args = append(args, "--host", host)
	}
	if port != "" {
		args = append(args, "--port", port)
	}

	return exec.CommandContext(ctx, binary, args...)
}
