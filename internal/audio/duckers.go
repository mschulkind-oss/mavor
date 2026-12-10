package audio

import (
	"errors"
	"sync"
)

// Duckers runs several duckers as one.
//
// The sound server and the mixer are separate places audio comes from, and a
// user can have both: PipeWire for a browser playing music, an X Air for a
// monitor mix that never touches the computer. Ducking one is no reason to
// leave the other up.
//
// Every member is always called concurrently, and the errors are joined in
// slice order. Stopping at the first failure would be a way to leave a channel
// muted or a sink turned down with nothing left to put it back — a partial
// Restore has to keep going, and a partial Duck has to be undone by the same
// Restore that would have run anyway.
type Duckers []Ducker

func (ds Duckers) Duck() error {
	return ds.runAll(func(d Ducker) error { return d.Duck() })
}

func (ds Duckers) Restore() error {
	return ds.runAll(func(d Ducker) error { return d.Restore() })
}

func (ds Duckers) runAll(fn func(Ducker) error) error {
	nonNil := make([]Ducker, 0, len(ds))
	for _, d := range ds {
		if d != nil {
			nonNil = append(nonNil, d)
		}
	}
	switch len(nonNil) {
	case 0:
		return nil
	case 1:
		return fn(nonNil[0])
	}
	errs := make([]error, len(nonNil))
	var wg sync.WaitGroup
	wg.Add(len(nonNil))
	for i, d := range nonNil {
		go func(idx int, ducker Ducker) {
			defer wg.Done()
			errs[idx] = fn(ducker)
		}(i, d)
	}
	wg.Wait()
	return errors.Join(errs...)
}
