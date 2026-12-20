package speech

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/mavor/internal/audio"
	"github.com/mschulkind-oss/mavor/internal/models"
)

type tailTranscriberFunc func(context.Context, string) (string, error)

func (f tailTranscriberFunc) Transcribe(ctx context.Context, path string) (string, error) {
	return f(ctx, path)
}

// A six-second segment ends with enough quiet audio to decode at exactly the
// configured minimum, independent of the worker's scheduling or feed sizes.
func tailSegmentSamples() []int16 {
	samples := make([]int16, 6*finalSampleRate)
	for i := range 54 * finalSampleRate / 10 {
		samples[i] = 10000
	}
	return samples
}

func TestFinalTailReplacesWholePreviousSegment(t *testing.T) {
	for _, tc := range []struct {
		name      string
		tail      int
		amplitude int16
		merged    bool
	}{
		{"no remainder", 0, 0, false},
		{"one quiet sample", 1, 22, true},
		{"partial quiet frame", 479, 50, true},
		{"quiet frame", 480, 50, true},
		{"digital silence", 8000, 0, true},
		{"four seconds quiet", 4 * finalSampleRate, 50, true},
		{"four seconds speech", 4 * finalSampleRate, 10000, true},
		{"long quiet remainder", 4*finalSampleRate + 1, 50, false},
		{"long spoken remainder", 4*finalSampleRate + 1, 10000, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			segment := tailSegmentSamples()
			samples := append(append([]int16(nil), segment...), segment...)
			for range tc.tail {
				samples = append(samples, tc.amplitude)
			}
			path, pcm := finalWAV(t, samples)
			var chunks [][]int16
			tr := tailTranscriberFunc(func(_ context.Context, input string) (string, error) {
				if input == path {
					t.Error("unexpected full-recording replay")
				}
				chunk, err := audio.ReadWAVSamples(input)
				chunks = append(chunks, chunk)
				return fmt.Sprintf("part%d", len(chunks)), err
			})
			partials := make(chan string, 3)
			s, err := NewFinalSession(t.Context(), tr, FinalSessionOptions{
				Mode: models.FinalSegments, MinSegmentDuration: 6 * time.Second,
				MaxSegmentDuration: 12 * time.Second,
				OnPartial:          func(text string) { partials <- text },
			})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = s.Cancel(context.Background()) })
			// Leave the complete remainder for reconciliation with the final WAV.
			if err := s.Feed(pcm[:4*len(segment)]); err != nil {
				t.Fatal(err)
			}
			for range 2 {
				select {
				case <-partials:
				case <-time.After(3 * time.Second):
					t.Fatal("completed segment did not decode during capture")
				}
			}
			r, err := s.Finish(t.Context(), path)
			if err != nil {
				t.Fatal(err)
			}
			wantText, wantCalls, wantSegments := "part1 part2", 2, 2
			if tc.tail > 0 {
				wantCalls = 3
				if tc.merged {
					wantText = "part1 part3"
				} else {
					wantText, wantSegments = "part1 part2 part3", 3
				}
			}
			if r.Text != wantText || r.ActualMode != models.FinalSegments ||
				r.ReplayReason != "" || len(chunks) != wantCalls || r.Stats.Segments != wantSegments {
				t.Fatalf("result=%+v calls=%d; want text=%q calls=%d segments=%d", r, len(chunks), wantText, wantCalls, wantSegments)
			}
			if tc.tail > 0 {
				start := 2 * len(segment)
				if tc.merged {
					start = len(segment)
				}
				if !reflect.DeepEqual(chunks[2], samples[start:]) {
					t.Fatalf("final request has %d samples, want exact last %d", len(chunks[2]), len(samples)-start)
				}
			}
			if r.Stats.LiveSamples != int64(len(samples)) || r.Stats.CapturedSamples != int64(len(samples)) ||
				r.Stats.TailSamples != int64(tc.tail) {
				t.Fatalf("unique coverage must not count replacement audio twice: %+v", r.Stats)
			}
			wantReprocessed, wantReplacements := int64(0), 0
			if tc.merged {
				wantReprocessed, wantReplacements = int64(len(segment)), 1
			}
			if r.Stats.ReprocessedSamples != wantReprocessed || r.Stats.TailReplacements != wantReplacements ||
				s.Snapshot().PendingSamplesAtRelease != 0 {
				t.Fatalf("incorrect replacement accounting: %+v", r.Stats)
			}
			if tc.merged {
				select {
				case text := <-partials:
					if text != wantText {
						t.Fatalf("replacement partial=%q, want %q", text, wantText)
					}
				default:
					t.Fatal("replacement did not replace the provisional aggregate")
				}
			}
		})
	}
}

func TestFinalTailPreservesRepeatedWordsWithoutTextMatching(t *testing.T) {
	segment := tailSegmentSamples()
	samples := append(append([]int16(nil), segment...), 22)
	path, pcm := finalWAV(t, samples)
	calls := 0
	tr := tailTranscriberFunc(func(context.Context, string) (string, error) {
		calls++
		if calls == 1 {
			return "records records wrong ending", nil
		}
		return "records records corrected ending", nil
	})
	s, err := NewFinalSession(t.Context(), tr, FinalSessionOptions{
		Mode: models.FinalSegments, MinSegmentDuration: 6 * time.Second,
		MaxSegmentDuration: 12 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Cancel(context.Background()) })
	if err := s.Feed(pcm); err != nil {
		t.Fatal(err)
	}
	r, err := s.Finish(t.Context(), path)
	if err != nil || r.Text != "records records corrected ending" || strings.Contains(r.Text, "wrong") || calls != 2 {
		t.Fatalf("result=%+v err=%v calls=%d", r, err, calls)
	}
}

func TestFinalTailReplacementFailureNeverReturnsOldText(t *testing.T) {
	for _, gpu := range []bool{false, true} {
		t.Run(fmt.Sprintf("gpu=%t", gpu), func(t *testing.T) {
			samples := append(tailSegmentSamples(), 22)
			path, pcm := finalWAV(t, samples)
			calls, replays := 0, 0
			tr := tailTranscriberFunc(func(_ context.Context, input string) (string, error) {
				if input == path {
					replays++
					return "complete original recording", nil
				}
				calls++
				if calls == 1 {
					return "old provisional text", nil
				}
				var err error = errors.New("replacement failed")
				if gpu {
					err = &GPURequestError{Err: err}
				}
				return "failed replacement text", err
			})
			s, err := NewFinalSession(t.Context(), tr, FinalSessionOptions{
				Mode: models.FinalSegments, MinSegmentDuration: 6 * time.Second,
				MaxSegmentDuration: 12 * time.Second,
			})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = s.Cancel(context.Background()) })
			_ = s.Feed(pcm)
			r, err := s.Finish(t.Context(), path)
			if gpu {
				if !IsGPURequestFailure(err) || r.Text != "" || calls != 2 || replays != 0 {
					t.Fatalf("GPU replacement replayed or emitted partial text: %+v err=%v calls=%d replays=%d", r, err, calls, replays)
				}
			} else if err != nil || r.ActualMode != models.FinalAfterStop || r.Text != "complete original recording" ||
				r.ReplayReason == "" || calls != 2 || replays != 1 {
				t.Fatalf("ordinary replacement failure did not replay: %+v err=%v calls=%d replays=%d", r, err, calls, replays)
			}
		})
	}
}

func TestFinalTailReplacementCancellationJoinsWorker(t *testing.T) {
	samples := append(tailSegmentSamples(), 22)
	path, pcm := finalWAV(t, samples)
	entered := make(chan struct{})
	calls, replays := 0, 0
	tr := tailTranscriberFunc(func(ctx context.Context, input string) (string, error) {
		if input == path {
			replays++
		}
		calls++
		if calls == 1 {
			return "old provisional text", nil
		}
		close(entered)
		<-ctx.Done()
		return "late replacement must not emit", nil
	})
	s, err := NewFinalSession(t.Context(), tr, FinalSessionOptions{
		Mode: models.FinalSegments, MinSegmentDuration: 6 * time.Second,
		MaxSegmentDuration: 12 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Cancel(context.Background()) })
	_ = s.Feed(pcm)
	type outcome struct {
		result FinalResult
		err    error
	}
	finished := make(chan outcome, 1)
	go func() {
		r, err := s.Finish(context.Background(), path)
		finished <- outcome{r, err}
	}()
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("replacement did not start")
	}
	if err := s.Cancel(t.Context()); err != nil {
		t.Fatal(err)
	}
	r := <-finished
	if !errors.Is(r.err, context.Canceled) || r.result.Text != "" || replays != 0 {
		t.Fatalf("cancelled replacement accepted: %+v err=%v replays=%d", r.result, r.err, replays)
	}
	actual := s.(*finalSession)
	if actual.segment != nil || actual.previousSegment != nil {
		t.Fatal("cancelled session retained its segment audio")
	}
}

func TestFinalTailDefaultReservationFitsCombinedRequest(t *testing.T) {
	// The last safe cut is close to the live limit. Its four-second remainder
	// must still fit the original maximum, without trimming either side.
	const previousSamples = 799 * 480 // 23.97 seconds
	samples := make([]int16, previousSamples+4*finalSampleRate)
	for i := range samples {
		samples[i] = 10000
	}
	for i := previousSamples - 15*480; i < previousSamples; i++ {
		samples[i] = 0
	}
	path, pcm := finalWAV(t, samples)
	var lengths []int
	tr := tailTranscriberFunc(func(_ context.Context, input string) (string, error) {
		if input == path {
			t.Error("unexpected full replay")
		}
		chunk, err := audio.ReadWAVSamples(input)
		lengths = append(lengths, len(chunk))
		return "final words", err
	})
	s := newFinal(t, tr, models.FinalSegments)
	if got := s.(*finalSession).maxLiveSegSamples; got != 24*finalSampleRate {
		t.Fatalf("live bound=%d samples, want room for four seconds within 28 seconds", got)
	}
	if err := s.Feed(pcm); err != nil {
		t.Fatal(err)
	}
	r, err := s.Finish(t.Context(), path)
	if err != nil || r.ActualMode != models.FinalSegments || r.Stats.TailReplacements != 1 ||
		!reflect.DeepEqual(lengths, []int{previousSamples, len(samples)}) {
		t.Fatalf("result=%+v err=%v request lengths=%v", r, err, lengths)
	}
	for _, n := range lengths {
		if n > 28*finalSampleRate {
			t.Fatalf("request exceeded input bound: %d samples", n)
		}
	}
}

func TestFinalTailTightCustomLimitReplaysInsteadOfOversize(t *testing.T) {
	samples := append(tailSegmentSamples(), 22)
	path, pcm := finalWAV(t, samples)
	calls, replays := 0, 0
	tr := tailTranscriberFunc(func(_ context.Context, input string) (string, error) {
		if input == path {
			replays++
			return "full recording", nil
		}
		calls++
		chunk, err := audio.ReadWAVSamples(input)
		if len(chunk) > 6*finalSampleRate {
			t.Error("oversized segment request")
		}
		return "provisional", err
	})
	s, err := NewFinalSession(t.Context(), tr, FinalSessionOptions{
		Mode: models.FinalSegments, MinSegmentDuration: 6 * time.Second,
		MaxSegmentDuration: 6 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Cancel(context.Background()) })
	_ = s.Feed(pcm)
	r, err := s.Finish(t.Context(), path)
	if err != nil || r.ActualMode != models.FinalAfterStop || r.Text != "full recording" ||
		!strings.Contains(r.ReplayReason, "plus tail exceeds") || calls != 1 || replays != 1 {
		t.Fatalf("result=%+v err=%v calls=%d replays=%d", r, err, calls, replays)
	}
}
