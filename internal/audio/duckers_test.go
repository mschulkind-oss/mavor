package audio

import (
	"errors"
	"sync"
	"testing"
	"time"
)

type barrierDucker struct {
	duckEntered    chan struct{}
	duckRelease    chan struct{}
	restoreEntered chan struct{}
	restoreRelease chan struct{}
	duckErr        error
	restoreErr     error
}

func (b *barrierDucker) Duck() error {
	if b.duckEntered != nil {
		close(b.duckEntered)
	}
	if b.duckRelease != nil {
		<-b.duckRelease
	}
	return b.duckErr
}

func (b *barrierDucker) Restore() error {
	if b.restoreEntered != nil {
		close(b.restoreEntered)
	}
	if b.restoreRelease != nil {
		<-b.restoreRelease
	}
	return b.restoreErr
}

// Two duckers that each wait for the other to enter would deadlock if Duckers
// ran sequentially. This proves true concurrency without depending on wall-clock
// sleep thresholds.
func TestDuckersRunsMembersConcurrently(t *testing.T) {
	d1 := &barrierDucker{
		duckEntered:    make(chan struct{}),
		duckRelease:    make(chan struct{}),
		restoreEntered: make(chan struct{}),
		restoreRelease: make(chan struct{}),
	}
	d2 := &barrierDucker{
		duckEntered:    make(chan struct{}),
		duckRelease:    make(chan struct{}),
		restoreEntered: make(chan struct{}),
		restoreRelease: make(chan struct{}),
	}
	ds := Duckers{nil, d1, nil, d2}

	duckDone := make(chan error, 1)
	go func() { duckDone <- ds.Duck() }()

	select {
	case <-d1.duckEntered:
	case <-time.After(time.Second):
		t.Fatal("d1 did not enter Duck")
	}
	select {
	case <-d2.duckEntered:
	case <-time.After(time.Second):
		t.Fatal("d2 did not enter Duck concurrently while d1 was blocked")
	}
	close(d1.duckRelease)
	close(d2.duckRelease)
	if err := <-duckDone; err != nil {
		t.Fatalf("Duck: %v", err)
	}

	restoreDone := make(chan error, 1)
	go func() { restoreDone <- ds.Restore() }()

	select {
	case <-d1.restoreEntered:
	case <-time.After(time.Second):
		t.Fatal("d1 did not enter Restore")
	}
	select {
	case <-d2.restoreEntered:
	case <-time.After(time.Second):
		t.Fatal("d2 did not enter Restore concurrently while d1 was blocked")
	}
	close(d1.restoreRelease)
	close(d2.restoreRelease)
	if err := <-restoreDone; err != nil {
		t.Fatalf("Restore: %v", err)
	}
}

func TestDuckersJoinsErrorsDeterministically(t *testing.T) {
	errA := errors.New("sound server failed")
	errB := errors.New("osc mixer failed")
	var wg sync.WaitGroup
	wg.Add(1)
	d1 := &barrierDucker{duckErr: errA, restoreErr: errA}
	d2 := &barrierDucker{duckErr: errB, restoreErr: errB}
	wg.Done()

	ds := Duckers{d1, nil, d2}
	err := ds.Duck()
	if !errors.Is(err, errA) || !errors.Is(err, errB) {
		t.Fatalf("Duck err = %v, want both %v and %v", err, errA, errB)
	}
	if got, want := err.Error(), errA.Error()+"\n"+errB.Error(); got != want {
		t.Fatalf("Duck err order = %q, want %q", got, want)
	}

	err = ds.Restore()
	if !errors.Is(err, errA) || !errors.Is(err, errB) {
		t.Fatalf("Restore err = %v, want both %v and %v", err, errA, errB)
	}
	if got, want := err.Error(), errA.Error()+"\n"+errB.Error(); got != want {
		t.Fatalf("Restore err order = %q, want %q", got, want)
	}
}

type sleepDucker struct{ d time.Duration }

func (s sleepDucker) Duck() error    { time.Sleep(s.d); return nil }
func (s sleepDucker) Restore() error { time.Sleep(s.d); return nil }

func BenchmarkDuckersParallel(b *testing.B) {
	ds := Duckers{sleepDucker{10 * time.Millisecond}, sleepDucker{10 * time.Millisecond}}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if err := ds.Duck(); err != nil {
			b.Fatal(err)
		}
	}
}
