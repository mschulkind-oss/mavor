package speech

import (
	"context"
	"encoding/binary"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/mschulkind-oss/mavor/internal/audio"
	"github.com/mschulkind-oss/mavor/internal/models"
)

// proportionalTranscriber simulates an offline model whose decode time scales
// with audio duration (e.g. rtf=0.025 corresponds to 40x realtime, matching
// cohere-transcribe-2.0-nano on GPU).
type proportionalTranscriber struct {
	mu      sync.Mutex
	rtf     float64
	calls   int
	decoded time.Duration
}

func (p *proportionalTranscriber) totalDecoded() time.Duration {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.decoded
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
	p.mu.Lock()
	p.calls++
	p.decoded += dur
	p.mu.Unlock()
	return "segment", nil
}

// buildMultiSegmentPCM builds nSegments of speechDur speech separated by 0.5s
// pauses (16 kHz mono s16le).
func buildMultiSegmentPCM(nSegments int, speechDur time.Duration) ([]int16, []byte) {
	const (
		rate       = 16000
		pauseN     = 500 * rate / 1000 // 0.5s (>= 450ms boundary)
		speechTone = int16(4000)
	)
	speechN := int(speechDur * rate / time.Second)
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
// transcription with capture (using the default silence-bounded live window)
// completes earlier chunks before release, so Finish() only pays for the final
// tail chunk instead of the full recording.
func TestFinalSegmentsReducesPostStopLatency(t *testing.T) {
	const (
		nSegments = 3
		speechDur = 16 * time.Second // 49s total, matching real long dictations
	)
	samples, pcm := buildMultiSegmentPCM(nSegments, speechDur)
	wavPath := filepath.Join(t.TempDir(), "multi.wav")
	if err := audio.WriteWAV(wavPath, samples, 16000); err != nil {
		t.Fatal(err)
	}
	defer os.Remove(wavPath)

	const rtf = 0

	// 1. After-stop baseline.
	baseTr := &proportionalTranscriber{rtf: rtf}
	baseSession, err := NewFinalSession(t.Context(), baseTr, FinalSessionOptions{Mode: models.FinalAfterStop})
	if err != nil {
		t.Fatal(err)
	}
	if err := baseSession.Feed(pcm); err != nil {
		t.Fatal(err)
	}
	baseRes, err := baseSession.Finish(t.Context(), wavPath)
	if err != nil {
		t.Fatalf("after-stop Finish: %v", err)
	}
	if baseRes.ActualMode != models.FinalAfterStop || baseTr.calls != 1 {
		t.Fatalf("after-stop unexpected result: %+v calls=%d", baseRes, baseTr.calls)
	}
	basePostStopAudio := baseTr.totalDecoded()

	// 2. Incremental segments with the default thresholds: feed all chunks,
	// allow background worker to finish the first nSegments-1 completed chunks
	// while "speaking", then measure how much audio Finish() still has to decode.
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

	segDecodedBeforeStop := segTr.totalDecoded()
	segRes, err := segSession.Finish(t.Context(), wavPath)
	segPostStopAudio := segTr.totalDecoded() - segDecodedBeforeStop
	if err != nil {
		t.Fatalf("segments Finish: %v", err)
	}
	if segRes.ActualMode != models.FinalSegments || segRes.ReplayReason != "" {
		t.Fatalf("segments unexpectedly replayed: %+v", segRes)
	}
	if segRes.Stats.Segments != nSegments {
		t.Fatalf("total segments = %d, want %d", segRes.Stats.Segments, nSegments)
	}
	if segPostStopAudio >= basePostStopAudio/2 {
		t.Fatalf("expected segments post-stop audio (%v) to be < half of after-stop (%v)", segPostStopAudio, basePostStopAudio)
	}
	t.Logf("49s dictation post-stop audio: after-stop=%v vs segments=%v (%.1fx less audio after stop)",
		basePostStopAudio.Round(time.Millisecond), segPostStopAudio.Round(time.Millisecond),
		float64(basePostStopAudio)/float64(segPostStopAudio))
}

func BenchmarkFinalPostStopLatency(b *testing.B) {
	const (
		nSegments = 3
		speechDur = 16 * time.Second // 49s total, with default live segment bounds
		rtf       = 0.025            // 40x realtime (cohere-transcribe-2.0-nano on GPU)
	)
	samples, pcm := buildMultiSegmentPCM(nSegments, speechDur)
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
