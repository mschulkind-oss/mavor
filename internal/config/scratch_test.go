package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestScratchCandidatesOrderAndDedup(t *testing.T) {
	runDir := t.TempDir()
	stateDir := t.TempDir()
	cacheDir := t.TempDir()
	t.Setenv("XDG_RUNTIME_DIR", runDir)
	t.Setenv("XDG_STATE_HOME", stateDir)
	t.Setenv("XDG_CACHE_HOME", cacheDir)

	got := ScratchCandidates()
	if len(got) < 4 {
		t.Fatalf("ScratchCandidates() = %v, want at least 4 entries", got)
	}
	if got[0] != filepath.Join(runDir, "mavor", "recordings") {
		t.Errorf("got[0] = %q, want XDG_RUNTIME_DIR first", got[0])
	}
	if got[1] != filepath.Join(os.TempDir(), "mavor-recordings") {
		t.Errorf("got[1] = %q, want os.TempDir() second", got[1])
	}
	if got[2] != filepath.Join(stateDir, "mavor", "recordings") {
		t.Errorf("got[2] = %q, want XDG_STATE_HOME third", got[2])
	}
	if got[3] != filepath.Join(cacheDir, "mavor", "recordings") {
		t.Errorf("got[3] = %q, want XDG_CACHE_HOME fourth", got[3])
	}
}

func TestSelectScratchDirFallsBackWhenPrimaryFull(t *testing.T) {
	primary := filepath.Join(t.TempDir(), "primary")
	fallback := filepath.Join(t.TempDir(), "fallback")

	orig := statfsAvailFunc
	t.Cleanup(func() { statfsAvailFunc = orig })
	statfsAvailFunc = func(dir string) (uint64, error) {
		if dir == primary {
			return 0, nil
		}
		return 64 << 20, nil
	}

	got, err := SelectScratchDir(MinScratchBytes, primary, fallback)
	if err != nil {
		t.Fatalf("SelectScratchDir() unexpected error: %v", err)
	}
	if got != fallback {
		t.Fatalf("SelectScratchDir() = %q, want %q", got, fallback)
	}
}

func TestSelectScratchDirFallsBackWhenPrimaryUnwritable(t *testing.T) {
	root := t.TempDir()
	// A regular file where a directory is expected blocks MkdirAll reliably
	// even when tests run as root inside a container.
	blocker := filepath.Join(root, "blocked")
	if err := os.WriteFile(blocker, []byte("not a dir"), 0o644); err != nil {
		t.Fatal(err)
	}
	primary := filepath.Join(blocker, "recordings")
	fallback := filepath.Join(root, "fallback")

	got, err := SelectScratchDir(MinScratchBytes, primary, fallback)
	if err != nil {
		t.Fatalf("SelectScratchDir() unexpected error: %v", err)
	}
	if got != fallback {
		t.Fatalf("SelectScratchDir() = %q, want %q", got, fallback)
	}
}

func TestSelectScratchDirBestEffortBelowMin(t *testing.T) {
	small := filepath.Join(t.TempDir(), "small")
	bigger := filepath.Join(t.TempDir(), "bigger")

	orig := statfsAvailFunc
	t.Cleanup(func() { statfsAvailFunc = orig })
	statfsAvailFunc = func(dir string) (uint64, error) {
		if dir == small {
			return 1 << 20, nil
		}
		return 8 << 20, nil
	}

	got, err := SelectScratchDir(MinScratchBytes, small, bigger)
	if err != nil {
		t.Fatalf("SelectScratchDir() unexpected error: %v", err)
	}
	if got != bigger {
		t.Fatalf("SelectScratchDir() = %q, want %q (largest writable)", got, bigger)
	}
}

func TestSelectScratchDirErrorsWhenAllFullOrUnwritable(t *testing.T) {
	d1 := filepath.Join(t.TempDir(), "d1")
	d2 := filepath.Join(t.TempDir(), "d2")

	orig := statfsAvailFunc
	t.Cleanup(func() { statfsAvailFunc = orig })
	statfsAvailFunc = func(string) (uint64, error) {
		return 0, nil
	}

	_, err := SelectScratchDir(MinScratchBytes, d1, d2)
	if err == nil {
		t.Fatal("SelectScratchDir() succeeded when all candidates reported 0 bytes free")
	}
	if !strings.Contains(err.Error(), "no writable scratch directory") {
		t.Errorf("unexpected error message: %v", err)
	}
}

func TestFailedRecordingsDirHonorsXDGStateHome(t *testing.T) {
	stateDir := t.TempDir()
	t.Setenv("XDG_STATE_HOME", stateDir)

	want := filepath.Join(stateDir, "mavor", "failed-recordings")
	if got := FailedRecordingsDir(); got != want {
		t.Errorf("FailedRecordingsDir() = %q, want %q", got, want)
	}
}
