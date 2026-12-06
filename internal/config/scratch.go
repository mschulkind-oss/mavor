package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// MinScratchBytes is the minimum free space required before preferring a
// scratch directory for recordings and chunked WAVs (16 MiB ≈ >8 min of
// 16 kHz mono s16le audio).
const MinScratchBytes uint64 = 16 << 20

// statfsAvailFunc is overridable in tests to simulate full filesystems.
var statfsAvailFunc = statfsAvail

func statfsAvail(dir string) (uint64, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(dir, &st); err != nil {
		return 0, err
	}
	if st.Bsize <= 0 {
		return 0, nil
	}
	return st.Bavail * uint64(st.Bsize), nil
}

func xdgStateHome() string {
	if v := os.Getenv("XDG_STATE_HOME"); v != "" {
		return v
	}
	return filepath.Join(homeDir(), ".local", "state")
}

// FailedRecordingsDir returns the durable directory where recordings whose
// transcription failed are preserved for manual recovery.
func FailedRecordingsDir() string {
	return filepath.Join(xdgStateHome(), "mavor", "failed-recordings")
}

// ScratchCandidates returns the prioritized list of directories mavor uses for
// ephemeral recordings and temporary WAV chunks:
//  1. $XDG_RUNTIME_DIR/mavor/recordings (per-user tmpfs, isolated from /tmp)
//  2. $TMPDIR/mavor-recordings (classic temp dir)
//  3. $XDG_STATE_HOME/mavor/recordings (disk-backed fallback)
//  4. $XDG_CACHE_HOME/mavor/recordings (disk-backed fallback)
func ScratchCandidates() []string {
	var raw []string
	if v := os.Getenv("XDG_RUNTIME_DIR"); v != "" {
		raw = append(raw, filepath.Join(v, "mavor", "recordings"))
	}
	raw = append(raw,
		filepath.Join(os.TempDir(), "mavor-recordings"),
		filepath.Join(xdgStateHome(), "mavor", "recordings"),
		filepath.Join(xdgCacheHome(), "mavor", "recordings"),
	)
	seen := make(map[string]struct{}, len(raw))
	out := make([]string, 0, len(raw))
	for _, p := range raw {
		clean := filepath.Clean(p)
		if _, ok := seen[clean]; ok {
			continue
		}
		seen[clean] = struct{}{}
		out = append(out, clean)
	}
	return out
}

// SelectScratchDir picks the first writable directory from candidates (or
// ScratchCandidates() if none are passed) that has at least minBytes of free
// space. If every writable candidate has less than minBytes free, it falls
// back to the writable candidate with the most available space.
func SelectScratchDir(minBytes uint64, candidates ...string) (string, error) {
	if len(candidates) == 0 {
		candidates = ScratchCandidates()
	}
	var (
		bestDir   string
		bestAvail uint64
		hasBest   bool
		reasons   []string
	)
	for _, dir := range candidates {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			reasons = append(reasons, fmt.Sprintf("%s: %v", dir, err))
			continue
		}
		if err := probeWritable(dir); err != nil {
			reasons = append(reasons, fmt.Sprintf("%s: %v", dir, err))
			continue
		}
		avail, err := statfsAvailFunc(dir)
		if err != nil {
			// Writable probe succeeded; accept if statfs is unsupported.
			return dir, nil
		}
		if avail >= minBytes {
			return dir, nil
		}
		reasons = append(reasons, fmt.Sprintf("%s: only %d bytes free (need %d)", dir, avail, minBytes))
		if avail > 0 && (!hasBest || avail > bestAvail) {
			bestDir, bestAvail, hasBest = dir, avail, true
		}
	}
	if hasBest {
		return bestDir, nil
	}
	return "", fmt.Errorf("no writable scratch directory with free space (%s)", strings.Join(reasons, "; "))
}

// probeWritable verifies that dir can allocate both an inode and a 4 KiB block,
// catching read-only mounts, permission errors, and ENOSPC before launching
// parec or writing a WAV.
func probeWritable(dir string) error {
	f, err := os.CreateTemp(dir, ".mavor-probe-*")
	if err != nil {
		return err
	}
	name := f.Name()
	var buf [4096]byte
	_, writeErr := f.Write(buf[:])
	closeErr := f.Close()
	_ = os.Remove(name)
	if writeErr != nil {
		return writeErr
	}
	return closeErr
}
