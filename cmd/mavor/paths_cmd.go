package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/spf13/cobra"

	"github.com/mschulkind-oss/mavor/internal/config"
	"github.com/mschulkind-oss/mavor/internal/history"
)

type pathsReport struct {
	Config     string `json:"config"`
	Cache      string `json:"cache"`
	BenchCache string `json:"bench_cache"`
	Models     string `json:"models"`
	State      string `json:"state"`
	History    string `json:"history"`
	Log        string `json:"log"`
	Socket     string `json:"socket"`
}

func newPathsCmd() *cobra.Command {
	var jsonOut bool
	cmd := &cobra.Command{
		Use:   "paths",
		Short: "print config, cache, state, and runtime paths",
		Long: "Print the effective filesystem paths mavor uses for configuration, caches,\n" +
			"state, logs, and the daemon IPC socket.",
		Example: "  mavor paths\n  mavor paths --json",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runPaths(cmd.OutOrStdout(), jsonOut)
		},
	}
	cmd.Flags().BoolVar(&jsonOut, "json", false, "emit paths as JSON")
	return cmd
}

func resolvePaths() pathsReport {
	cfg, err := config.Load("")
	if err != nil {
		cfg = config.Default()
		cfg.Resolve()
	}

	cacheHome := config.XDGCacheHome()
	stateHome := os.Getenv("XDG_STATE_HOME")
	if stateHome == "" {
		if home, err := os.UserHomeDir(); err == nil {
			stateHome = filepath.Join(home, ".local", "state")
		} else {
			stateHome = filepath.Join("/", ".local", "state")
		}
	}
	stateDir := filepath.Join(stateHome, "mavor")

	historyPath, err := history.DefaultPath()
	if err != nil {
		historyPath = filepath.Join(stateDir, "history.jsonl")
	}

	return pathsReport{
		Config:     config.Path(),
		Cache:      filepath.Join(cacheHome, "mavor"),
		BenchCache: filepath.Join(cacheHome, "mavor-bench"),
		Models:     cfg.Paths.Models,
		State:      stateDir,
		History:    historyPath,
		Log:        cfg.Paths.Log,
		Socket:     cfg.Paths.Socket,
	}
}

func runPaths(w io.Writer, jsonOut bool) error {
	r := resolvePaths()
	if jsonOut {
		enc := json.NewEncoder(w)
		enc.SetIndent("", "  ")
		return enc.Encode(r)
	}

	rows := []struct {
		label string
		value string
	}{
		{"config", r.Config},
		{"cache", r.Cache},
		{"bench_cache", r.BenchCache},
		{"models", r.Models},
		{"state", r.State},
		{"history", r.History},
		{"log", r.Log},
		{"socket", r.Socket},
	}
	for _, row := range rows {
		if _, err := fmt.Fprintf(w, "%-12s %s\n", row.label+":", row.value); err != nil {
			return err
		}
	}
	return nil
}
