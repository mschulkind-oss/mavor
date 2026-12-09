package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// parseProcStatusVmHWMKB extracts VmHWM (peak RSS, falling back to VmRSS) in
// KiB from a Linux /proc/<pid>/status file.
func parseProcStatusVmHWMKB(status string) int64 {
	var hwm, rss int64
	for _, line := range strings.Split(status, "\n") {
		switch {
		case strings.HasPrefix(line, "VmHWM:"):
			if v, ok := parseMemValueKB(strings.TrimPrefix(line, "VmHWM:")); ok {
				hwm = v
			}
		case strings.HasPrefix(line, "VmRSS:"):
			if v, ok := parseMemValueKB(strings.TrimPrefix(line, "VmRSS:")); ok {
				rss = v
			}
		}
	}
	if hwm > 0 {
		return hwm
	}
	return rss
}

// parseDRMFDInfoVRAMKB extracts the DRM client ID and VRAM usage in KiB from
// a /proc/<pid>/fdinfo/<fd> file. It prefers `drm-resident-vram:` and falls
// back to `drm-memory-vram:`.
func parseDRMFDInfoVRAMKB(fdinfo string) (clientID string, vramKB int64, ok bool) {
	var resident, memory int64
	var hasResident, hasMemory bool
	for _, line := range strings.Split(fdinfo, "\n") {
		switch {
		case strings.HasPrefix(line, "drm-client-id:"):
			clientID = strings.TrimSpace(strings.TrimPrefix(line, "drm-client-id:"))
		case strings.HasPrefix(line, "drm-resident-vram:"):
			if v, parsed := parseMemValueKB(strings.TrimPrefix(line, "drm-resident-vram:")); parsed {
				resident = v
				hasResident = true
			}
		case strings.HasPrefix(line, "drm-memory-vram:"):
			if v, parsed := parseMemValueKB(strings.TrimPrefix(line, "drm-memory-vram:")); parsed {
				memory = v
				hasMemory = true
			}
		}
	}
	if hasResident {
		return clientID, resident, true
	}
	if hasMemory {
		return clientID, memory, true
	}
	return "", 0, false
}

func parseMemValueKB(raw string) (int64, bool) {
	fields := strings.Fields(strings.TrimSpace(raw))
	if len(fields) == 0 {
		return 0, false
	}
	val, err := strconv.ParseInt(fields[0], 10, 64)
	if err != nil {
		return 0, false
	}
	unit := ""
	if len(fields) > 1 {
		unit = strings.ToLower(fields[1])
	}
	switch unit {
	case "", "b", "bytes":
		return val / 1024, true
	case "kb", "kib":
		return val, true
	case "mb", "mib":
		return val * 1024, true
	case "gb", "gib":
		return val * 1024 * 1024, true
	default:
		return 0, false
	}
}

// readProcessMemoryKB reads the current host peak RSS (VmHWM) and GPU VRAM
// (from /proc/<pid>/fdinfo/*) for pid in KiB.
func readProcessMemoryKB(pid int) (peakRSSKB, vramKB int64) {
	if pid <= 0 {
		return 0, 0
	}
	if data, err := os.ReadFile(fmt.Sprintf("/proc/%d/status", pid)); err == nil {
		peakRSSKB = parseProcStatusVmHWMKB(string(data))
	}

	fdDir := fmt.Sprintf("/proc/%d/fdinfo", pid)
	entries, err := os.ReadDir(fdDir)
	if err != nil {
		return peakRSSKB, 0
	}
	byClient := map[string]int64{}
	var noClientMax int64
	for _, e := range entries {
		data, err := os.ReadFile(filepath.Join(fdDir, e.Name()))
		if err != nil {
			continue
		}
		clientID, kb, ok := parseDRMFDInfoVRAMKB(string(data))
		if !ok || kb <= 0 {
			continue
		}
		if clientID == "" {
			noClientMax = max(noClientMax, kb)
			continue
		}
		byClient[clientID] = max(byClient[clientID], kb)
	}
	for _, kb := range byClient {
		vramKB += kb
	}
	if len(byClient) == 0 {
		vramKB = noClientMax
	}
	return peakRSSKB, vramKB
}

type memSampler struct {
	pid  int
	stop chan struct{}
	done chan struct{}

	mu       sync.Mutex
	peakRSS  int64
	peakVRAM int64
}

func startMemSampler(pid int, interval time.Duration) *memSampler {
	s := &memSampler{
		pid:  pid,
		stop: make(chan struct{}),
		done: make(chan struct{}),
	}
	if pid <= 0 {
		close(s.done)
		return s
	}
	if interval <= 0 {
		interval = 50 * time.Millisecond
	}
	s.sample()
	go func() {
		defer close(s.done)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-s.stop:
				return
			case <-ticker.C:
				s.sample()
			}
		}
	}()
	return s
}

func (s *memSampler) sample() {
	rss, vram := readProcessMemoryKB(s.pid)
	s.mu.Lock()
	s.peakRSS = max(s.peakRSS, rss)
	s.peakVRAM = max(s.peakVRAM, vram)
	s.mu.Unlock()
}

func (s *memSampler) Stop() (peakRSSKB, peakVRAMKB int64) {
	if s == nil {
		return 0, 0
	}
	if s.pid > 0 {
		s.sample()
		close(s.stop)
		<-s.done
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.peakRSS, s.peakVRAM
}
