// Architecture and invariants: docs/reference/packaging-and-distribution.md
package speech

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"

	"github.com/mschulkind-oss/mavor/internal/config"
)

// ResolveWhisperBinary locates a whisper.cpp executable (such as "whisper-cli"
// or "whisper-server"), checking $PATH first and then mavor's user-local
// installation locations (~/.local/bin/<name> and
// $XDG_DATA_HOME/mavor/whisper/<name>).
func ResolveWhisperBinary(name string) (string, error) {
	if path, err := exec.LookPath(name); err == nil {
		return path, nil
	}

	var candidates []string
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		candidates = append(candidates, filepath.Join(home, ".local", "bin", name))
	}
	candidates = append(candidates, filepath.Join(config.XDGDataHome(), "mavor", "whisper", name))

	for _, c := range candidates {
		if isExecutableFile(c) {
			return c, nil
		}
	}
	return "", fmt.Errorf("%s not found in PATH or ~/.local/bin: %w", name, exec.ErrNotFound)
}

func resolveWhisperOrDefault(name string) string {
	if path, err := ResolveWhisperBinary(name); err == nil {
		return path
	}
	return name
}
