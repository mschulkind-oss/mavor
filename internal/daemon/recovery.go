package daemon

import (
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

const maxFailedRecordings = 10

// preserveFailedRecording moves a non-empty WAV from ephemeral scratch space
// into the durable FailedRecordingsDir so a failed transcription or mid-capture
// recorder crash does not permanently lose the user's audio.
func (d *Daemon) preserveFailedRecording(wav string) (string, bool) {
	if d.failedRecordingsDir == "" || wav == "" {
		return "", false
	}
	fi, err := os.Stat(wav)
	if err != nil || fi.Size() <= 0 {
		return "", false
	}
	if err := os.MkdirAll(d.failedRecordingsDir, 0o700); err != nil {
		d.logger.Warn("pipeline: mkdir failed-recordings dir failed", "dir", d.failedRecordingsDir, "err", err)
		return "", false
	}
	dst := filepath.Join(d.failedRecordingsDir, filepath.Base(wav))
	if err := moveFile(wav, dst); err != nil {
		d.logger.Warn("pipeline: failed to preserve recording", "src", wav, "dst", dst, "err", err)
		return "", false
	}
	pruneFailedRecordings(d.failedRecordingsDir, maxFailedRecordings)
	return dst, true
}

func moveFile(src, dst string) error {
	if err := os.Rename(src, dst); err == nil {
		return nil
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()

	tmp, err := os.CreateTemp(filepath.Dir(dst), ".mavor-save-*.wav")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	if _, err := io.Copy(tmp, in); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	if err := os.Rename(tmpPath, dst); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	_ = os.Remove(src)
	return nil
}

func pruneFailedRecordings(dir string, keep int) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	type wavEntry struct {
		name    string
		modTime int64
	}
	var wavs []wavEntry
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".wav") {
			continue
		}
		fi, err := e.Info()
		if err != nil {
			continue
		}
		wavs = append(wavs, wavEntry{name: e.Name(), modTime: fi.ModTime().UnixNano()})
	}
	if len(wavs) <= keep {
		return
	}
	sort.Slice(wavs, func(i, j int) bool {
		if wavs[i].modTime != wavs[j].modTime {
			return wavs[i].modTime < wavs[j].modTime
		}
		return wavs[i].name < wavs[j].name
	})
	for _, old := range wavs[:len(wavs)-keep] {
		_ = os.Remove(filepath.Join(dir, old.name))
	}
}
