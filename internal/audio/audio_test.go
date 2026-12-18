package audio

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

const fakeParecWAVPayload = "RIFF....WAVEfmt fakebody"

// setFakeParecCommand configures r with a deterministic fake parec command and
// returns a wait function that blocks until the fake has installed its SIGINT
// trap and written the WAV payload to disk.
func setFakeParecCommand(t *testing.T, r *ParecRecorder) func() {
	t.Helper()
	outCh := make(chan string, 1)
	r.SetCommand(func(out string) *exec.Cmd {
		select {
		case outCh <- out:
		default:
		}
		// Install trap before writing the payload so observing the payload on
		// disk guarantees SIGINT will be handled cleanly.
		return exec.Command("sh", "-c",
			`trap 'exit 0' INT; printf "`+fakeParecWAVPayload+`" > "$1"; while :; do sleep 1; done`,
			"sh", out)
	})
	return func() {
		t.Helper()
		var out string
		select {
		case out = <-outCh:
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for fake parec command invocation")
		}
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			if info, err := os.Stat(out); err == nil && info.Size() >= int64(len(fakeParecWAVPayload)) {
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
		t.Fatalf("timed out waiting for fake parec to write %q", out)
	}
}

func TestMockRecorderRoundTrip(t *testing.T) {
	wav := filepath.Join(t.TempDir(), "fixture.wav")
	if err := writeFakeWAV(wav); err != nil {
		t.Fatal(err)
	}
	m := &MockRecorder{FixturePath: wav}
	if err := m.Start(t.Context()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	got, err := m.Stop()
	if err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if got != wav {
		t.Fatalf("Stop returned %q, want %q", got, wav)
	}
}

func TestMockRecorderDoubleStartFails(t *testing.T) {
	m := &MockRecorder{}
	_ = m.Start(t.Context())
	if err := m.Start(t.Context()); err == nil {
		t.Fatal("second Start should fail")
	}
}

func TestMockRecorderStopWithoutStartFails(t *testing.T) {
	m := &MockRecorder{}
	if _, err := m.Stop(); err == nil {
		t.Fatal("Stop without Start should fail")
	}
}

func TestParecRecorderWritesWAV(t *testing.T) {
	dir := t.TempDir()
	r := NewParecRecorder(dir)
	waitReady := setFakeParecCommand(t, r)

	if err := r.Start(t.Context()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	waitReady()

	wav, err := r.Stop()
	if err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if filepath.Dir(wav) != dir {
		t.Fatalf("WAV %q not in dir %q", wav, dir)
	}
	body, err := readFile(wav)
	if err != nil || len(body) == 0 {
		t.Fatalf("WAV at %q is empty: err=%v", wav, err)
	}
}

func TestParecRecorderDoubleStartFails(t *testing.T) {
	r := NewParecRecorder(t.TempDir())
	r.SetCommand(func(out string) *exec.Cmd {
		return exec.Command("sh", "-c", `printf x > "$1"; sleep 60`, "sh", out)
	})
	if err := r.Start(t.Context()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _, _ = r.Stop() }()
	if err := r.Start(t.Context()); err == nil {
		t.Fatal("second Start should fail")
	}
}

func TestParecRecorderStopWithoutStartFails(t *testing.T) {
	r := NewParecRecorder(t.TempDir())
	if _, err := r.Stop(); err == nil {
		t.Fatal("Stop without Start should fail")
	}
}

func TestParecRecorderEmptyWAVIsAnError(t *testing.T) {
	r := NewParecRecorder(t.TempDir())
	// A command that exits immediately without writing anything.
	r.SetCommand(func(string) *exec.Cmd { return exec.Command("sh", "-c", "exit 0") })
	if err := r.Start(t.Context()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if _, err := r.Stop(); err == nil {
		t.Fatal("Stop on empty WAV should error")
	}
}

func TestMockRecorderLevel(t *testing.T) {
	m := &MockRecorder{}
	if lvl := m.Level(); lvl != 0.0 {
		t.Errorf("Level() before Start = %v, want 0.0", lvl)
	}
	m.SetLevel(0.75)
	if lvl := m.Level(); lvl != 0.0 {
		t.Errorf("Level() before Start with SetLevel = %v, want 0.0", lvl)
	}

	if err := m.Start(t.Context()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if lvl := m.Level(); lvl != 0.75 {
		t.Errorf("Level() during capture = %v, want 0.75", lvl)
	}

	m.SetLevel(0.42)
	if lvl := m.Level(); lvl != 0.42 {
		t.Errorf("Level() during capture = %v, want 0.42", lvl)
	}

	if _, err := m.Stop(); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if lvl := m.Level(); lvl != 0.0 {
		t.Errorf("Level() after Stop = %v, want 0.0", lvl)
	}
}

func TestParecRecorderLevel(t *testing.T) {
	r := NewParecRecorder(t.TempDir())
	if lvl := r.Level(); lvl != 0.0 {
		t.Errorf("Level() before Start = %v, want 0.0", lvl)
	}
	r.SetLevel(0.5)
	if lvl := r.Level(); lvl != 0.0 {
		t.Errorf("Level() before Start with SetLevel = %v, want 0.0", lvl)
	}
}

func TestMockRecorderReadChunk(t *testing.T) {
	m := &MockRecorder{}

	// Not started
	chunk, err := m.ReadChunk()
	if err != nil || chunk != nil {
		t.Fatalf("ReadChunk before Start = (%v, %v), want (nil, nil)", chunk, err)
	}

	if err := m.Start(t.Context()); err != nil {
		t.Fatalf("Start: %v", err)
	}

	// Default chunk
	chunk, err = m.ReadChunk()
	if err != nil || len(chunk) == 0 {
		t.Fatalf("ReadChunk during active capture = (%v, %v)", chunk, err)
	}

	// Custom ChunkData
	m.SetChunkData([]byte{1, 2, 3, 4})
	chunk, err = m.ReadChunk()
	if err != nil || !reflect.DeepEqual(chunk, []byte{1, 2, 3, 4}) {
		t.Fatalf("ReadChunk with ChunkData = (%v, %v), want [1, 2, 3, 4]", chunk, err)
	}

	// Sequential Chunks
	m.SetChunks([]byte("chunk1"), []byte("chunk2"))
	c1, _ := m.ReadChunk()
	c2, _ := m.ReadChunk()
	c3, _ := m.ReadChunk()
	if string(c1) != "chunk1" || string(c2) != "chunk2" || c3 != nil {
		t.Fatalf("Sequential ReadChunk got (%q, %q, %v), want (chunk1, chunk2, nil)", string(c1), string(c2), c3)
	}

	if _, err := m.Stop(); err != nil {
		t.Fatalf("Stop: %v", err)
	}
}

func TestParecRecorderUnexpectedExitNotifiesImmediately(t *testing.T) {
	r := NewParecRecorder(t.TempDir())
	r.SetCommand(func(string) *exec.Cmd {
		return exec.Command("sh", "-c", `echo "open(): No space left on device" >&2; exit 1`)
	})

	if err := r.Start(t.Context()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	exitCh := r.UnexpectedExit()
	if exitCh == nil {
		t.Fatal("UnexpectedExit() returned nil while active")
	}

	select {
	case err, ok := <-exitCh:
		if !ok || err == nil {
			t.Fatalf("expected error on UnexpectedExit, got ok=%v err=%v", ok, err)
		}
		if !strings.Contains(err.Error(), "No space left on device") {
			t.Fatalf("unexpected error: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for UnexpectedExit notification")
	}

	// Stop must still clean up cleanly without panicking on an already-reaped process.
	if _, err := r.Stop(); err == nil {
		t.Fatal("expected Stop to return empty WAV error after premature exit")
	}
}

func TestParecRecorderNormalStopDoesNotFireUnexpectedExit(t *testing.T) {
	r := NewParecRecorder(t.TempDir())
	waitReady := setFakeParecCommand(t, r)

	if err := r.Start(t.Context()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	exitCh := r.UnexpectedExit()
	waitReady()

	if _, err := r.Stop(); err != nil {
		t.Fatalf("Stop: %v", err)
	}

	select {
	case err, ok := <-exitCh:
		if ok && err != nil {
			t.Fatalf("normal Stop fired UnexpectedExit: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("UnexpectedExit channel was not closed after normal Stop")
	}
}

func TestParecRecorderDirSelector(t *testing.T) {
	dir1 := t.TempDir()
	dir2 := t.TempDir()
	calls := 0

	r := NewParecRecorder("")
	r.SetDirSelector(func() (string, error) {
		calls++
		if calls == 1 {
			return dir1, nil
		}
		if calls == 2 {
			return dir2, nil
		}
		return "", errors.New("all disks full")
	})
	waitReady := setFakeParecCommand(t, r)

	for i, wantDir := range []string{dir1, dir2} {
		if err := r.Start(t.Context()); err != nil {
			t.Fatalf("Start #%d: %v", i+1, err)
		}
		waitReady()
		wav, err := r.Stop()
		if err != nil {
			t.Fatalf("Stop #%d: %v", i+1, err)
		}
		if filepath.Dir(wav) != wantDir {
			t.Fatalf("recording #%d landed in %q, want %q", i+1, filepath.Dir(wav), wantDir)
		}
	}

	if err := r.Start(t.Context()); err == nil || !strings.Contains(err.Error(), "all disks full") {
		t.Fatalf("Start #3 = %v, want selector error", err)
	}
}
