package main

import (
	"context"
	"encoding/binary"
	"fmt"
	"os"
	"os/exec"
	"time"

	"github.com/mschulkind-oss/mavor/internal/models"
	"github.com/mschulkind-oss/mavor/internal/speech"
)

// benchWhisper runs one whisper model on one device, o.runs times, and folds
// the runs into a single row. The transcript kept is the last successful one:
// whisper is deterministic at these settings, so they agree, and keeping one
// makes the accuracy columns reproducible from the JSON alone.
func benchWhisper(ctx context.Context, w whisperRunner, m catalogModel, modelDir string, o options, reference string, audioSec float64) runResult {
	res := runResult{
		Model:   m.Name,
		Family:  m.Family,
		Backend: backend{Engine: "whisper-cli", Device: w.device, Build: w.build, Mode: "batch", Binary: w.binary},
	}
	modelPath := speech.WhisperModelPath(modelDir, m.Name)
	if _, err := os.Stat(modelPath); err != nil {
		res.Failed, res.Error = true, fmt.Sprintf("model file not found at %s", modelPath)
		return res
	}

	var times []float64
	var text string
	var peak, peakVRAM int64
	for i := 0; i < o.runs; i++ {
		runCtx, cancel := context.WithTimeout(ctx, o.timeout)
		out, elapsed, rss, vram, err := w.run(runCtx, modelPath, o.audio)
		cancel()
		if err != nil {
			res.Failed, res.Error = true, err.Error()
			return res
		}
		times = append(times, float64(elapsed)/float64(time.Millisecond))
		text = out
		peak = max(peak, rss)
		peakVRAM = max(peakVRAM, vram)
	}

	res.Runs = len(times)
	res.TotalMS = median(times)
	res.PeakRSSKB = peak
	res.PeakVRAMKB = peakVRAM
	res.RTF = res.TotalMS / 1000 / audioSec
	scoreAccuracy(&res, reference, text)
	return res
}

// benchSherpa runs one sherpa model, batch or streaming, in a worker process
// per run. The isolation is what lets a model sherpa-onnx aborts on become a
// single failed cell instead of the end of the sweep — see worker.go.
func benchSherpa(ctx context.Context, s sherpaRunner, self string, m catalogModel, o options, reference string, audioSec float64, streaming bool) runResult {
	mode := "batch"
	if streaming {
		mode = "streaming"
	}
	res := runResult{
		Model:   m.Name,
		Family:  m.Family,
		Backend: backend{Engine: "sherpa", Device: "cpu", Mode: mode},
	}

	req := workerRequest{
		Model:     m.Name,
		ModelDir:  s.modelDir,
		Audio:     o.audio,
		Threads:   s.threads,
		Streaming: streaming,
	}

	var totals, loads, firsts []float64
	var updates, meanGaps, maxGaps, slowest, slowCounts []float64
	var text string
	var peak int64
	for i := 0; i < o.runs; i++ {
		runCtx, cancel := context.WithTimeout(ctx, o.timeout)
		resp, rss, err := callWorker(runCtx, self, req)
		cancel()
		peak = max(peak, rss)
		if err != nil {
			res.Failed, res.Error = true, err.Error()
			return res
		}
		totals = append(totals, resp.TotalMS)
		if resp.LoadMS > 0 {
			loads = append(loads, resp.LoadMS)
		}
		if resp.FirstTokenMS > 0 {
			firsts = append(firsts, resp.FirstTokenMS)
		}
		if streaming {
			// Collected unconditionally, zeros included: a run in which the
			// preview never updated is a result about the model, and dropping
			// it would let one lucky run out of three stand for all three.
			updates = append(updates, float64(resp.Updates))
			meanGaps = append(meanGaps, resp.MeanGapMS)
			maxGaps = append(maxGaps, resp.MaxGapMS)
			slowest = append(slowest, resp.SlowestChunkMS)
			slowCounts = append(slowCounts, float64(resp.SlowChunks))
		}
		text = resp.Text
	}

	res.Runs = len(totals)
	res.TotalMS = median(totals)
	res.LoadMS = median(loads)
	res.FirstTokenMS = median(firsts)
	// Median across runs, like every other figure here — including the
	// slowest chunk. Taking the max across runs would let a single scheduler
	// stall anywhere in the sweep define the column, which is the same reason
	// the timings are not reported best-case either.
	res.Updates = int(median(updates))
	res.MeanGapMS = median(meanGaps)
	res.MaxGapMS = median(maxGaps)
	res.SlowestChunkMS = median(slowest)
	res.SlowChunks = int(median(slowCounts))
	res.PeakRSSKB = peak
	res.RTF = res.TotalMS / 1000 / audioSec
	scoreAccuracy(&res, reference, text)
	return res
}

// benchLlama starts one supervised llama-server instance, times startup as
// LoadMS, and runs o.runs warm inferences against it, matching llama-server's
// warm daemon placement. PeakRSSKB stays 0 for the long-lived child process.
func benchLlama(ctx context.Context, l llamaRunner, m catalogModel, modelDir string, o options, reference string, audioSec float64) runResult {
	res := runResult{
		Model:   m.Name,
		Family:  m.Family,
		Backend: backend{Engine: "llama-server", Device: l.device, Mode: "batch", Binary: l.binary},
	}

	modelPath, mmprojPath, err := speech.LlamaModelPaths(modelDir, m.Name)
	if err != nil {
		res.Failed, res.Error = true, err.Error()
		return res
	}

	protocol := "chat"
	if spec, ok := models.Lookup(m.Name); ok && spec.LlamaProtocol != "" {
		protocol = spec.LlamaProtocol
	}

	lt := speech.NewLlamaTranscriber("")
	lt.Model = m.Name
	lt.Protocol = protocol
	lt.Supervisor = speech.NewSupervisor(speech.SupervisorConfig{
		BinaryPath: l.binary,
		ModelPath:  modelPath,
		MMProjPath: mmprojPath,
		Threads:    l.threads,
		NoGPU:      l.device == "cpu",
		HealthPath: "/health",
		CommandFunc: func(ctx context.Context, cfg speech.SupervisorConfig) *exec.Cmd {
			cmd := speech.LlamaServerCommand(ctx, cfg)
			cmd.Env = l.env()
			return cmd
		},
	})
	defer func() { _ = lt.Close() }()

	startLoad := time.Now()
	loadCtx, loadCancel := context.WithTimeout(ctx, o.timeout)
	loadErr := lt.Start(loadCtx)
	loadCancel()
	if loadErr != nil {
		res.Failed, res.Error = true, loadErr.Error()
		return res
	}
	res.LoadMS = float64(time.Since(startLoad)) / float64(time.Millisecond)
	sampler := startMemSampler(lt.Supervisor.PID(), 50*time.Millisecond)

	var times []float64
	var text string
	for i := 0; i < o.runs; i++ {
		runCtx, cancel := context.WithTimeout(ctx, o.timeout)
		t0 := time.Now()
		out, err := lt.Transcribe(runCtx, o.audio)
		elapsed := time.Since(t0)
		cancel()
		if err != nil {
			_, _ = sampler.Stop()
			res.Failed, res.Error = true, err.Error()
			return res
		}
		times = append(times, float64(elapsed)/float64(time.Millisecond))
		text = out
	}

	res.PeakRSSKB, res.PeakVRAMKB = sampler.Stop()

	res.Runs = len(times)
	res.TotalMS = median(times)
	res.RTF = res.TotalMS / 1000 / audioSec
	scoreAccuracy(&res, reference, text)
	return res
}

// benchCrisp starts one supervised `crispasr --server` instance, times startup
// as LoadMS, and runs o.runs warm inferences against it.
func benchCrisp(ctx context.Context, c crispRunner, m catalogModel, modelDir string, o options, reference string, audioSec float64) runResult {
	res := runResult{
		Model:   m.Name,
		Family:  m.Family,
		Backend: backend{Engine: "crispasr", Device: c.device, Mode: "batch", Binary: c.binary},
	}

	modelPath, err := speech.CrispModelPath(modelDir, m.Name)
	if err != nil {
		res.Failed, res.Error = true, err.Error()
		return res
	}

	st := speech.NewServerTranscriber("")
	st.Model = m.Name
	st.Supervisor = speech.NewSupervisor(speech.SupervisorConfig{
		BinaryPath: c.binary,
		ModelPath:  modelPath,
		Threads:    c.threads,
		NoGPU:      c.device == "cpu",
		HealthPath: "/health",
		CommandFunc: func(ctx context.Context, cfg speech.SupervisorConfig) *exec.Cmd {
			cmd := speech.CrispServerCommand(ctx, cfg)
			cmd.Env = c.env()
			return cmd
		},
	})
	defer func() { _ = st.Close() }()

	startLoad := time.Now()
	loadCtx, loadCancel := context.WithTimeout(ctx, o.timeout)
	loadErr := st.Start(loadCtx)
	loadCancel()
	if loadErr != nil {
		res.Failed, res.Error = true, loadErr.Error()
		return res
	}
	res.LoadMS = float64(time.Since(startLoad)) / float64(time.Millisecond)
	sampler := startMemSampler(st.Supervisor.PID(), 50*time.Millisecond)

	var times []float64
	var text string
	for i := 0; i < o.runs; i++ {
		runCtx, cancel := context.WithTimeout(ctx, o.timeout)
		t0 := time.Now()
		out, err := st.Transcribe(runCtx, o.audio)
		elapsed := time.Since(t0)
		cancel()
		if err != nil {
			_, _ = sampler.Stop()
			res.Failed, res.Error = true, err.Error()
			return res
		}
		times = append(times, float64(elapsed)/float64(time.Millisecond))
		text = out
	}

	res.PeakRSSKB, res.PeakVRAMKB = sampler.Stop()

	res.Runs = len(times)
	res.TotalMS = median(times)
	res.RTF = res.TotalMS / 1000 / audioSec
	scoreAccuracy(&res, reference, text)
	return res
}

// scoreAccuracy fills the accuracy columns from one transcript. It is
// separate from the timing loop so that every backend is scored by identical
// code — a per-engine scoring path is how two engines end up with numbers
// that are not comparable.
func scoreAccuracy(res *runResult, reference, text string) {
	res.Transcript = text
	res.WER = wordErrorRate(reference, text)
	res.CER = characterErrorRate(reference, text)
	res.PunctDens = punctuationDensity(text)
	res.CapF1 = capitalizationF1(reference, text)
}

// wavDurationSeconds reads the RIFF header for the audio length. Every
// real-time factor in the report divides by this, so it is read from the file
// rather than configured: a mismatched duration would scale every number in
// the report by a constant and look entirely plausible.
func wavDurationSeconds(path string) (float64, error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, err
	}
	defer f.Close()

	header := make([]byte, 12)
	if _, err := f.Read(header); err != nil {
		return 0, err
	}
	if string(header[0:4]) != "RIFF" || string(header[8:12]) != "WAVE" {
		return 0, fmt.Errorf("%s is not a RIFF/WAVE file", path)
	}

	var byteRate uint32
	var dataBytes uint32
	for {
		chunk := make([]byte, 8)
		if _, err := f.Read(chunk); err != nil {
			break
		}
		id := string(chunk[0:4])
		size := binary.LittleEndian.Uint32(chunk[4:8])
		switch id {
		case "fmt ":
			body := make([]byte, size)
			if _, err := f.Read(body); err != nil {
				return 0, err
			}
			if len(body) >= 12 {
				byteRate = binary.LittleEndian.Uint32(body[8:12])
			}
		case "data":
			dataBytes = size
			if byteRate == 0 {
				return 0, fmt.Errorf("%s has a data chunk before its fmt chunk", path)
			}
			return float64(dataBytes) / float64(byteRate), nil
		default:
			if _, err := f.Seek(int64(size), 1); err != nil {
				return 0, err
			}
		}
	}
	return 0, fmt.Errorf("%s has no data chunk", path)
}
