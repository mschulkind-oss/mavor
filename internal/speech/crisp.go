package speech

import (
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
)

// CrispServerCommand constructs the exec.Cmd to start `crispasr --server` for
// a GGUF/GGML speech model. CrispASR serves OpenAI/whisper.cpp-compatible
// POST /inference and GET /health endpoints natively, and when WSPort > 0,
// starts the /v1/realtime WebSocket server on WSPort+1.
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
	if cfg.WSPort > 0 {
		args = append(args, "--ws-port", fmt.Sprint(cfg.WSPort))
	}

	cmd := exec.CommandContext(ctx, binary, args...)
	if cfg.WSPort > 0 {
		cmd.Env = append(os.Environ(), "CRISPASR_NEMOTRON_MAX_TURN_SECONDS=180")
	}
	return cmd
}

// pickFreePortPair finds an unused adjacent TCP port pair (p, p+1) on
// loopback so CrispASR's raw --ws-port (p) and /v1/realtime server (p+1)
// do not collide with other listeners.
func pickFreePortPair() int {
	for range 16 {
		l1, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			return 0
		}
		p := l1.Addr().(*net.TCPAddr).Port
		l2, err2 := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", p+1))
		_ = l1.Close()
		if err2 != nil {
			continue
		}
		_ = l2.Close()
		return p
	}
	return 0
}
