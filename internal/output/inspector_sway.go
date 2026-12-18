package output

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"time"
)

const (
	// DefaultInspectTimeout bounds active-window IPC inspection on each Emit.
	DefaultInspectTimeout = 50 * time.Millisecond

	// MaxSwayReplyBytes caps Sway GET_TREE IPC replies at 4 MiB.
	MaxSwayReplyBytes = 4 << 20

	swayIPCMagic      = "i3-ipc"
	swayIPCHeaderSize = 14
	swayIPCGetTree    = uint32(4)
)

// ErrNoSwaySock indicates $SWAYSOCK is unset or empty.
var ErrNoSwaySock = errors.New("output: SWAYSOCK is unset")

// WindowInspector queries the compositor for the currently focused window.
type WindowInspector interface {
	FocusedWindow(ctx context.Context) (WindowInfo, error)
}

// SwayInspector queries Sway directly over $SWAYSOCK using i3/Sway binary IPC.
type SwayInspector struct {
	sockPath     string
	hasFixedPath bool
}

// NewSwayInspector returns a SwayInspector that reads $SWAYSOCK on each call.
func NewSwayInspector() *SwayInspector {
	return &SwayInspector{}
}

// NewSwayInspectorWithPath returns a SwayInspector bound to a fixed socket path.
func NewSwayInspectorWithPath(path string) *SwayInspector {
	return &SwayInspector{sockPath: path, hasFixedPath: true}
}

// FocusedWindow queries Sway GET_TREE over Unix socket and returns the deepest
// focused window, or (WindowInfo{}, nil) when the tree is valid but unfocused.
func (s *SwayInspector) FocusedWindow(ctx context.Context) (WindowInfo, error) {
	sock := s.sockPath
	if !s.hasFixedPath {
		sock = os.Getenv("SWAYSOCK")
	}
	if sock == "" {
		return WindowInfo{}, ErrNoSwaySock
	}

	inspectCtx, cancel := context.WithTimeout(ctx, DefaultInspectTimeout)
	defer cancel()

	var dialer net.Dialer
	conn, err := dialer.DialContext(inspectCtx, "unix", sock)
	if err != nil {
		return WindowInfo{}, fmt.Errorf("output: dial sway ipc: %w", err)
	}
	defer conn.Close()

	if deadline, ok := inspectCtx.Deadline(); ok {
		if err := conn.SetDeadline(deadline); err != nil {
			return WindowInfo{}, fmt.Errorf("output: set sway ipc deadline: %w", err)
		}
	}

	var req [swayIPCHeaderSize]byte
	copy(req[0:6], swayIPCMagic)
	binary.LittleEndian.PutUint32(req[6:10], 0)
	binary.LittleEndian.PutUint32(req[10:14], swayIPCGetTree)

	if err := writeFull(conn, req[:]); err != nil {
		return WindowInfo{}, fmt.Errorf("output: write sway ipc request: %w", err)
	}

	var hdr [swayIPCHeaderSize]byte
	if _, err := io.ReadFull(conn, hdr[:]); err != nil {
		return WindowInfo{}, fmt.Errorf("output: read sway ipc header: %w", err)
	}
	if string(hdr[0:6]) != swayIPCMagic {
		return WindowInfo{}, fmt.Errorf("output: invalid sway ipc magic %q", hdr[0:6])
	}

	payloadLen := binary.LittleEndian.Uint32(hdr[6:10])
	msgType := binary.LittleEndian.Uint32(hdr[10:14])
	if msgType != swayIPCGetTree {
		return WindowInfo{}, fmt.Errorf("output: unexpected sway ipc reply type %d", msgType)
	}
	if payloadLen > MaxSwayReplyBytes {
		return WindowInfo{}, fmt.Errorf("output: sway ipc reply too large (%d > %d)", payloadLen, MaxSwayReplyBytes)
	}

	payload := make([]byte, payloadLen)
	if _, err := io.ReadFull(conn, payload); err != nil {
		return WindowInfo{}, fmt.Errorf("output: read sway ipc payload: %w", err)
	}

	win, ok, err := findFocusedWindow(payload)
	if err != nil {
		return WindowInfo{}, fmt.Errorf("output: decode sway tree: %w", err)
	}
	if !ok {
		return WindowInfo{}, nil
	}
	return win, nil
}

func writeFull(w io.Writer, data []byte) error {
	for len(data) > 0 {
		n, err := w.Write(data)
		if err != nil {
			return err
		}
		if n == 0 {
			return io.ErrShortWrite
		}
		data = data[n:]
	}
	return nil
}
