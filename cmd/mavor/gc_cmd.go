package main

import (
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/mschulkind-oss/mavor/internal/config"
)

const (
	defaultGCMaxSize = "4GiB"
	defaultGCMaxAge  = "30d"
	defaultGCKeep    = 5
)

type gcOptions struct {
	dirs    []string
	maxSize string
	maxAge  string
	keep    int
	dryRun  bool
	jsonOut bool
}

type gcPrunedEntry struct {
	Path    string `json:"path"`
	Size    int64  `json:"size_bytes"`
	ModTime string `json:"mod_time"`
	Reason  string `json:"reason"`
}

type gcDirReport struct {
	Dir        string          `json:"dir"`
	Exists     bool            `json:"exists"`
	KeptCount  int             `json:"kept_count"`
	KeptBytes  int64           `json:"kept_bytes"`
	FreedBytes int64           `json:"freed_bytes"`
	Removed    []gcPrunedEntry `json:"removed"`
}

type gcReport struct {
	DryRun      bool          `json:"dry_run"`
	MaxSize     int64         `json:"max_size_bytes"`
	MaxAge      string        `json:"max_age"`
	Keep        int           `json:"keep"`
	FreedBytes  int64         `json:"freed_bytes"`
	KeptBytes   int64         `json:"kept_bytes"`
	KeptCount   int           `json:"kept_count"`
	Directories []gcDirReport `json:"directories"`
}

type gcEntry struct {
	name    string
	path    string
	size    int64
	modTime time.Time
}

func newGCCmd() *cobra.Command {
	var opts gcOptions
	cmd := &cobra.Command{
		Use:   "gc",
		Short: "prune cache directories by size, age, and keep-N caps",
		Long: "Enforce size, age, and keep-N caps on mavor cache directories\n" +
			"(defaulting to ~/.cache/mavor-bench).",
		Example: "  mavor gc\n  mavor gc --dry-run\n  mavor gc --max-size 2G --max-age 14d --keep 3 --json",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runGC(cmd.OutOrStdout(), opts, time.Now())
		},
	}
	cmd.Flags().StringArrayVar(&opts.dirs, "dir", nil, "cache directory to prune (repeatable; default: ~/.cache/mavor-bench)")
	cmd.Flags().StringVar(&opts.maxSize, "max-size", defaultGCMaxSize, "maximum total size per directory (0 for unlimited)")
	cmd.Flags().StringVar(&opts.maxAge, "max-age", defaultGCMaxAge, "maximum entry age, e.g. 30d or 24h (0 for unlimited)")
	cmd.Flags().IntVar(&opts.keep, "keep", defaultGCKeep, "maximum newest entries to keep per directory (0 for unlimited)")
	cmd.Flags().BoolVarP(&opts.dryRun, "dry-run", "n", false, "report what would be removed without deleting")
	cmd.Flags().BoolVar(&opts.jsonOut, "json", false, "emit pruning summary as JSON")
	return cmd
}

func runGC(w io.Writer, opts gcOptions, now time.Time) error {
	if opts.keep < 0 {
		return fmt.Errorf("--keep must be non-negative, got %d", opts.keep)
	}
	maxSizeBytes, err := parseByteSize(opts.maxSize)
	if err != nil {
		return fmt.Errorf("invalid --max-size %q: %w", opts.maxSize, err)
	}
	maxAgeDur, err := parseGCDuration(opts.maxAge)
	if err != nil {
		return fmt.Errorf("invalid --max-age %q: %w", opts.maxAge, err)
	}

	dirs := opts.dirs
	if len(dirs) == 0 {
		dirs = []string{filepath.Join(config.XDGCacheHome(), "mavor-bench")}
	}

	report := gcReport{
		DryRun:      opts.dryRun,
		MaxSize:     maxSizeBytes,
		MaxAge:      opts.maxAge,
		Keep:        opts.keep,
		Directories: make([]gcDirReport, 0, len(dirs)),
	}

	for _, dir := range dirs {
		dr, err := pruneCacheDir(dir, maxSizeBytes, maxAgeDur, opts.keep, opts.dryRun, now)
		if err != nil {
			return err
		}
		report.Directories = append(report.Directories, dr)
		report.FreedBytes += dr.FreedBytes
		report.KeptBytes += dr.KeptBytes
		report.KeptCount += dr.KeptCount
	}

	if opts.jsonOut {
		enc := json.NewEncoder(w)
		enc.SetIndent("", "  ")
		return enc.Encode(report)
	}

	verb := "Pruned"
	if opts.dryRun {
		verb = "Would prune"
	}
	for _, dr := range report.Directories {
		if !dr.Exists {
			if _, err := fmt.Fprintf(w, "%s: does not exist (0 bytes)\n", dr.Dir); err != nil {
				return err
			}
			continue
		}
		if _, err := fmt.Fprintf(w, "%s: %s %d entries (%s), kept %d (%s)\n",
			dr.Dir, verb, len(dr.Removed), formatFileSize(dr.FreedBytes),
			dr.KeptCount, formatFileSize(dr.KeptBytes)); err != nil {
			return err
		}
	}
	return nil
}

func pruneCacheDir(dir string, maxSize int64, maxAge time.Duration, keep int, dryRun bool, now time.Time) (gcDirReport, error) {
	dr := gcDirReport{
		Dir:     dir,
		Removed: []gcPrunedEntry{},
	}

	dirEntries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return dr, nil
		}
		return dr, fmt.Errorf("read cache dir %s: %w", dir, err)
	}
	dr.Exists = true

	entries := make([]gcEntry, 0, len(dirEntries))
	for _, de := range dirEntries {
		info, err := de.Info()
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return dr, fmt.Errorf("stat %s: %w", filepath.Join(dir, de.Name()), err)
		}
		p := filepath.Join(dir, de.Name())
		sz, err := entrySize(p, info)
		if err != nil {
			return dr, fmt.Errorf("measure %s: %w", p, err)
		}
		entries = append(entries, gcEntry{
			name:    de.Name(),
			path:    p,
			size:    sz,
			modTime: info.ModTime(),
		})
	}

	// Sort newest-first; tie-break by name ascending for deterministic pruning.
	sort.Slice(entries, func(i, j int) bool {
		if !entries[i].modTime.Equal(entries[j].modTime) {
			return entries[i].modTime.After(entries[j].modTime)
		}
		return entries[i].name < entries[j].name
	})

	var kept []gcEntry
	var keptBytes int64

	for _, e := range entries {
		if maxAge > 0 && now.Sub(e.modTime) > maxAge {
			if !dryRun {
				if err := os.RemoveAll(e.path); err != nil {
					return dr, fmt.Errorf("remove %s: %w", e.path, err)
				}
			}
			dr.Removed = append(dr.Removed, gcPrunedEntry{
				Path:    e.path,
				Size:    e.size,
				ModTime: e.modTime.UTC().Format(time.RFC3339),
				Reason:  "age",
			})
			dr.FreedBytes += e.size
			continue
		}
		if keep > 0 && len(kept) >= keep {
			if !dryRun {
				if err := os.RemoveAll(e.path); err != nil {
					return dr, fmt.Errorf("remove %s: %w", e.path, err)
				}
			}
			dr.Removed = append(dr.Removed, gcPrunedEntry{
				Path:    e.path,
				Size:    e.size,
				ModTime: e.modTime.UTC().Format(time.RFC3339),
				Reason:  "keep",
			})
			dr.FreedBytes += e.size
			continue
		}
		if maxSize > 0 && keptBytes+e.size > maxSize {
			if !dryRun {
				if err := os.RemoveAll(e.path); err != nil {
					return dr, fmt.Errorf("remove %s: %w", e.path, err)
				}
			}
			dr.Removed = append(dr.Removed, gcPrunedEntry{
				Path:    e.path,
				Size:    e.size,
				ModTime: e.modTime.UTC().Format(time.RFC3339),
				Reason:  "size",
			})
			dr.FreedBytes += e.size
			continue
		}
		kept = append(kept, e)
		keptBytes += e.size
	}

	dr.KeptCount = len(kept)
	dr.KeptBytes = keptBytes
	return dr, nil
}

func entrySize(path string, info fs.FileInfo) (int64, error) {
	if !info.IsDir() {
		return info.Size(), nil
	}
	var total int64
	err := filepath.WalkDir(path, func(_ string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			return nil
		}
		fi, err := d.Info()
		if err != nil {
			return err
		}
		total += fi.Size()
		return nil
	})
	return total, err
}

func parseByteSize(s string) (int64, error) {
	raw := strings.TrimSpace(s)
	if raw == "" || raw == "0" {
		return 0, nil
	}
	i := 0
	for i < len(raw) && ((raw[i] >= '0' && raw[i] <= '9') || raw[i] == '.') {
		i++
	}
	if i == 0 {
		return 0, fmt.Errorf("expected number")
	}
	numStr := raw[:i]
	unit := strings.ToUpper(strings.TrimSpace(raw[i:]))
	val, err := strconv.ParseFloat(numStr, 64)
	if err != nil {
		return 0, err
	}
	if val < 0 {
		return 0, fmt.Errorf("size cannot be negative")
	}
	var mult float64 = 1
	switch unit {
	case "", "B":
		mult = 1
	case "K", "KB", "KIB":
		mult = 1024
	case "M", "MB", "MIB":
		mult = 1024 * 1024
	case "G", "GB", "GIB":
		mult = 1024 * 1024 * 1024
	case "T", "TB", "TIB":
		mult = 1024 * 1024 * 1024 * 1024
	default:
		return 0, fmt.Errorf("unknown size unit %q", unit)
	}
	return int64(val * mult), nil
}

func parseGCDuration(s string) (time.Duration, error) {
	raw := strings.TrimSpace(s)
	if raw == "" || raw == "0" {
		return 0, nil
	}
	if strings.HasSuffix(raw, "d") {
		daysStr := strings.TrimSuffix(raw, "d")
		days, err := strconv.ParseFloat(daysStr, 64)
		if err != nil {
			return 0, err
		}
		if days < 0 {
			return 0, fmt.Errorf("duration cannot be negative")
		}
		return time.Duration(days * float64(24*time.Hour)), nil
	}
	if strings.HasSuffix(raw, "w") {
		weeksStr := strings.TrimSuffix(raw, "w")
		weeks, err := strconv.ParseFloat(weeksStr, 64)
		if err != nil {
			return 0, err
		}
		if weeks < 0 {
			return 0, fmt.Errorf("duration cannot be negative")
		}
		return time.Duration(weeks * float64(7*24*time.Hour)), nil
	}
	d, err := time.ParseDuration(raw)
	if err != nil {
		return 0, err
	}
	if d < 0 {
		return 0, fmt.Errorf("duration cannot be negative")
	}
	return d, nil
}
