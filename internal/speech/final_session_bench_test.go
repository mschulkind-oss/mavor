package speech

import (
	"context"
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/mschulkind-oss/mavor/internal/audio"
	"github.com/mschulkind-oss/mavor/internal/models"
)

// proportionalTranscriber simulates an offline model whose decode time scales
// with audio duration (e.g. rtf=0.025 corresponds to 40x realtime, matching
// cohere-transcribe-2.0-nano on GPU).
type proportionalTranscriber struct {
	rtf   float64
	calls int
}

func (p *proportionalTranscriber) Transcribe(ctx context.Context, wavPath string) (string, error) {
	dur, err := audio.AudioDuration(wavPath)
	if err != nil {
		return "", err
	}
	wait := time.Duration(float64(dur) * p.rtf)
	if wait > 0 {
		t := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			t.Stop()
			return "", ctx.Err()
		case <-t.C:
		}
	}
	p.calls++
	return "segment", nil
}

// buildMultiSegmentPCM builds nSegments of 2.5s speech separated by 0.5s pauses
// (16 kHz mono s16le).
func buildMultiSegmentPCM(nSegments int) ([]int16, []byte) {
	const (
		rate       = 16000
		speechN    = 2500 * rate / 1000 // 2.5s
		pauseN     = 500 * rate / 1000  // 0.5s (>= 450ms boundary)
		speechTone = int16(4000)
	)
	samples := make([]int16, 0, nSegments*(speechN+pauseN))
	for i := range nSegments {
		for range speechN {
			samples = append(samples, speechTone)
		}
		if i < nSegments-1 {
			samples = append(samples, make([]int16, pauseN)...)
		}
	}
	pcm := make([]byte, len(samples)*2)
	for i, v := range samples {
		binary.LittleEndian.PutUint16(pcm[i*2:], uint16(v))
	}
	return samples, pcm
}

// TestFinalSegmentsReducesPostStopLatency proves that overlapping segment
// transcription with capture completes earlier segments before release, so
// Finish() only pays for the final tail segment instead of the full recording.
func TestFinalSegmentsReducesPostStopLatency(t *testing.T) {
	const nSegments = 4
	samples, pcm := buildMultiSegmentPCM(nSegments)
	wavPath := filepath.Join(t.TempDir(), "multi.wav")
	if err := audio.WriteWAV(wavPath, samples, 16000); err != nil {
		t.Fatal(err)
	}
	defer os.Remove(wavPath)

	// Simulate ~40x realtime GPU model (25ms per 1s audio -> ~290ms full WAV, ~62ms tail).
	const rtf = 0.025

	// 1. After-stop baseline.
	baseTr := &proportionalTranscriber{rtf: rtf}
	baseSession, err := NewFinalSession(t.Context(), baseTr, FinalSessionOptions{Mode: models.FinalAfterStop})
	if err != nil {
		t.Fatal(err)
	}
	if err := baseSession.Feed(pcm); err != nil {
		t.Fatal(err)
	}
	t0 := time.Now()
	baseRes, err := baseSession.Finish(t.Context(), wavPath)
	basePostStop := time.Since(t0)
	if err != nil {
		t.Fatalf("after-stop Finish: %v", err)
	}
	if baseRes.ActualMode != models.FinalAfterStop || baseTr.calls != 1 {
		t.Fatalf("after-stop unexpected result: %+v calls=%d", baseRes, baseTr.calls)
	}

	// 2. Incremental segments: feed all segments, allow background worker to
	// finish the first nSegments-1 completed segments while "speaking", then
	// measure Finish() post-stop latency.
	segTr := &proportionalTranscriber{rtf: rtf}
	segSession, err := NewFinalSession(t.Context(), segTr, FinalSessionOptions{Mode: models.FinalSegments})
	if err != nil {
		t.Fatal(err)
	}
	const chunkBytes = 960 // 30ms ticks
	for off := 0; off < len(pcm); off += chunkBytes {
		end := min(off+chunkBytes, len(pcm))
		if err := segSession.Feed(pcm[off:end]); err != nil {
			t.Fatal(err)
		}
	}
	// Wait until the first nSegments-1 segments have finished decoding during capture.
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if segSession.Snapshot().Segments >= nSegments-1 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if got := segSession.Snapshot().Segments; got != nSegments-1 {
		t.Fatalf("live segments before release = %d, want %d", got, nSegments-1)
	}

	t1 := time.Now()
	segRes, err := segSession.Finish(t.Context(), wavPath)
	segPostStop := time.Since(t1)
	if err != nil {
		t.Fatalf("segments Finish: %v", err)
	}
	if segRes.ActualMode != models.FinalSegments || segRes.ReplayReason != "" {
		t.Fatalf("segments unexpectedly replayed: %+v", segRes)
	}
	if segRes.Stats.Segments != nSegments {
		t.Fatalf("total segments = %d, want %d", segRes.Stats.Segments, nSegments)
	}
	if segPostStop >= basePostStop/2 {
		t.Fatalf("expected segments post-stop latency (%v) to be < half of after-stop (%v)", segPostStop, basePostStop)
	}
	t.Logf("post-stop latency: after-stop=%v vs segments=%v (%.1fx faster after stop)",
		basePostStop.Round(time.Millisecond), segPostStop.Round(time.Millisecond),
		float64(basePostStop)/float64(segPostStop))
}

func BenchmarkFinalPostStopLatency(b *testing.B) {
	const (
		nSegments = 4
		rtf       = 0.025 // 40x realtime
	)
	samples, pcm := buildMultiSegmentPCM(nSegments)
	wavPath := filepath.Join(b.TempDir(), "bench.wav")
	if err := audio.WriteWAV(wavPath, samples, 16000); err != nil {
		b.Fatal(err)
	}

	b.Run("after-stop", func(b *testing.B) {
		for i := 0; i < b.N; i++ {
			b.StopTimer()
			tr := &proportionalTranscriber{rtf: rtf}
			s, err := NewFinalSession(b.Context(), tr, FinalSessionOptions{Mode: models.FinalAfterStop})
			if err != nil {
				b.Fatal(err)
			}
			_ = s.Feed(pcm)
			b.StartTimer()
			if _, err := s.Finish(b.Context(), wavPath); err != nil {
				b.Fatal(err)
			}
		}
	})

	b.Run("segments", func(b *testing.B) {
		for i := 0; i < b.N; i++ {
			b.StopTimer()
			tr := &proportionalTranscriber{rtf: rtf}
			s, err := NewFinalSession(b.Context(), tr, FinalSessionOptions{Mode: models.FinalSegments})
			if err != nil {
				b.Fatal(err)
			}
			for off := 0; off < len(pcm); off += 960 {
				end := min(off+960, len(pcm))
				if err := s.Feed(pcm[off:end]); err != nil {
					b.Fatal(err)
				}
			}
			for s.Snapshot().Segments < nSegments-1 {
				time.Sleep(2 * time.Millisecond)
			}
			b.StartTimer()
			res, err := s.Finish(b.Context(), wavPath)
			if err != nil || res.ActualMode != models.FinalSegments {
				b.Fatalf("Finish: res=%+v err=%v", res, err)
			}
		}
	})
}
