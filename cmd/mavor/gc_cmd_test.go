package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func createAgedEntry(t *testing.T, dir, name string, size int, modTime time.Time, asDir bool) string {
	t.Helper()
	p := filepath.Join(dir, name)
	data := bytes.Repeat([]byte("a"), size)
	if asDir {
		if err := os.MkdirAll(p, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(p, "blob.bin"), data, 0o644); err != nil {
			t.Fatal(err)
		}
	} else {
		if err := os.WriteFile(p, data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chtimes(p, modTime, modTime); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestGCMissingDirIsNoop(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "does-not-exist")
	out, err := execCLI(t, "gc", "--dir", missing, "--json")
	if err != nil {
		t.Fatalf("mavor gc on missing dir: %v\n%s", err, out)
	}
	var rep gcReport
	if err := json.Unmarshal([]byte(out), &rep); err != nil {
		t.Fatalf("unmarshal gc report: %v", err)
	}
	if len(rep.Directories) != 1 || rep.Directories[0].Exists {
		t.Errorf("expected Exists=false for %s, got %+v", missing, rep.Directories)
	}
	if rep.FreedBytes != 0 || rep.KeptCount != 0 {
		t.Errorf("expected 0 freed/kept, got freed=%d kept=%d", rep.FreedBytes, rep.KeptCount)
	}
}

func TestGCDefaultsToBenchCacheDir(t *testing.T) {
	cacheHome := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", cacheHome)

	benchDir := filepath.Join(cacheHome, "mavor-bench")
	if err := os.MkdirAll(benchDir, 0o755); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-45 * 24 * time.Hour)
	oldEntry := createAgedEntry(t, benchDir, "old-run", 128, old, true)
	newEntry := createAgedEntry(t, benchDir, "fresh-run", 64, time.Now(), true)

	out, err := execCLI(t, "gc", "--json")
	if err != nil {
		t.Fatalf("mavor gc --json: %v\n%s", err, out)
	}
	var rep gcReport
	if err := json.Unmarshal([]byte(out), &rep); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(rep.Directories) != 1 || rep.Directories[0].Dir != benchDir {
		t.Fatalf("expected default dir %s, got %+v", benchDir, rep.Directories)
	}
	if _, err := os.Stat(oldEntry); !os.IsNotExist(err) {
		t.Errorf("expected old entry %s to be pruned", oldEntry)
	}
	if _, err := os.Stat(newEntry); err != nil {
		t.Errorf("expected fresh entry %s to be kept: %v", newEntry, err)
	}
	if rep.FreedBytes != 128 || rep.KeptCount != 1 || rep.KeptBytes != 64 {
		t.Errorf("unexpected counts: freed=%d kept=%d keptBytes=%d", rep.FreedBytes, rep.KeptCount, rep.KeptBytes)
	}
}

func TestGCKeepNCap(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()
	p1 := createAgedEntry(t, dir, "run-1", 10, now.Add(-3*time.Hour), false)
	p2 := createAgedEntry(t, dir, "run-2", 10, now.Add(-2*time.Hour), false)
	p3 := createAgedEntry(t, dir, "run-3", 10, now.Add(-1*time.Hour), false)

	out, err := execCLI(t, "gc", "--dir", dir, "--keep", "2", "--max-size", "0", "--max-age", "0", "--json")
	if err != nil {
		t.Fatalf("mavor gc: %v\n%s", err, out)
	}
	if _, err := os.Stat(p1); !os.IsNotExist(err) {
		t.Errorf("expected oldest %s to be pruned", p1)
	}
	for _, kept := range []string{p2, p3} {
		if _, err := os.Stat(kept); err != nil {
			t.Errorf("expected %s to remain: %v", kept, err)
		}
	}
}

func TestGCMaxSizeCap(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()
	pOld := createAgedEntry(t, dir, "old", 1000, now.Add(-2*time.Hour), true)
	pMid := createAgedEntry(t, dir, "mid", 600, now.Add(-1*time.Hour), true)
	pNew := createAgedEntry(t, dir, "new", 600, now, true)

	out, err := execCLI(t, "gc", "--dir", dir, "--max-size", "1300", "--max-age", "0", "--keep", "0", "--json")
	if err != nil {
		t.Fatalf("mavor gc: %v\n%s", err, out)
	}
	var rep gcReport
	if err := json.Unmarshal([]byte(out), &rep); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if _, err := os.Stat(pOld); !os.IsNotExist(err) {
		t.Errorf("expected %s to be pruned for size", pOld)
	}
	if _, err := os.Stat(pMid); err != nil {
		t.Errorf("expected %s to be kept: %v", pMid, err)
	}
	if _, err := os.Stat(pNew); err != nil {
		t.Errorf("expected %s to be kept: %v", pNew, err)
	}
	if rep.KeptBytes != 1200 || rep.FreedBytes != 1000 {
		t.Errorf("got keptBytes=%d freedBytes=%d, want 1200 / 1000", rep.KeptBytes, rep.FreedBytes)
	}
}

func TestGCDryRunDoesNotDelete(t *testing.T) {
	dir := t.TempDir()
	p := createAgedEntry(t, dir, "old", 512, time.Now().Add(-10*24*time.Hour), false)

	out, err := execCLI(t, "gc", "--dir", dir, "--max-age", "24h", "--dry-run", "--json")
	if err != nil {
		t.Fatalf("mavor gc --dry-run: %v\n%s", err, out)
	}
	if _, err := os.Stat(p); err != nil {
		t.Errorf("--dry-run deleted %s: %v", p, err)
	}
	var rep gcReport
	if err := json.Unmarshal([]byte(out), &rep); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if !rep.DryRun || rep.FreedBytes != 512 {
		t.Errorf("dry-run report = %+v, want DryRun=true FreedBytes=512", rep)
	}
}

func TestGCInvalidFlagsRejected(t *testing.T) {
	for _, args := range [][]string{
		{"gc", "--keep", "-1"},
		{"gc", "--max-size", "bogus"},
		{"gc", "--max-age", "notaduration"},
	} {
		if _, err := execCLI(t, args...); err == nil {
			t.Errorf("mavor %v: expected error, got nil", args)
		}
	}
}
