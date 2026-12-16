package output

import (
	"os"
	"os/exec"
	"strings"

	"github.com/mschulkind-oss/mavor/internal/config"
)

// minClipboardTmpBytes is the free-space threshold for clipboard helper temp
// files (wl-copy buffers stdin into $TMPDIR before serving it over Wayland).
const minClipboardTmpBytes uint64 = 64 << 10

// selectSafeTmpDir picks a writable scratch directory outside a potentially
// full /tmp (preferring $XDG_RUNTIME_DIR/mavor/recordings).
var selectSafeTmpDir = func() (string, error) {
	return config.SelectScratchDir(minClipboardTmpBytes)
}

// applySafeTmpDir points TMPDIR at mavor's verified scratch directory so
// external clipboard helpers such as wl-copy do not fail with ENOSPC when /tmp
// is full.
func applySafeTmpDir(cmd *exec.Cmd) {
	dir, err := selectSafeTmpDir()
	if err != nil || dir == "" {
		return
	}
	base := cmd.Env
	if base == nil {
		base = os.Environ()
	}
	cmd.Env = setEnvVar(base, "TMPDIR", dir)
}

func setEnvVar(env []string, key, value string) []string {
	prefix := key + "="
	out := make([]string, 0, len(env)+1)
	replaced := false
	for _, kv := range env {
		if strings.HasPrefix(kv, prefix) {
			if !replaced {
				out = append(out, prefix+value)
				replaced = true
			}
			continue
		}
		out = append(out, kv)
	}
	if !replaced {
		out = append(out, prefix+value)
	}
	return out
}
