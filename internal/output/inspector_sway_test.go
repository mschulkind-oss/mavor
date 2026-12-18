package output

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"path/filepath"
	"testing"
	"time"
)

func encodeSwayIPCReply(msgType uint32, payload []byte) []byte {
	resp := make([]byte, 14+len(payload))
	copy(resp[0:6], "i3-ipc")
	binary.LittleEndian.PutUint32(resp[6:10], uint32(len(payload)))
	binary.LittleEndian.PutUint32(resp[10:14], msgType)
	copy(resp[14:], payload)
	return resp
}

func startFakeSwaySock(t *testing.T, handler func(conn net.Conn)) string {
	t.Helper()
	sock := filepath.Join(t.TempDir(), "sway.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })

	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				handler(c)
			}(conn)
		}
	}()
	return sock
}

func TestSwayInspector_HappyPathAndLimits(t *testing.T) {
	sock := startFakeSwaySock(t, func(conn net.Conn) {
		hdr := make([]byte, 14)
		if _, err := io.ReadFull(conn, hdr); err != nil {
			t.Errorf("read request header: %v", err)
			return
		}
		if string(hdr[0:6]) != "i3-ipc" {
			t.Errorf("bad request magic: %q", hdr[0:6])
			return
		}
		if gotLen := binary.LittleEndian.Uint32(hdr[6:10]); gotLen != 0 {
			t.Errorf("bad request length: %d", gotLen)
			return
		}
		if gotType := binary.LittleEndian.Uint32(hdr[10:14]); gotType != 4 {
			t.Errorf("bad request type: %d", gotType)
			return
		}
		payload := []byte(`{"nodes":[{"app_id":"kitty","name":"shell","focused":true}]}`)
		_, _ = conn.Write(encodeSwayIPCReply(4, payload))
	})

	ins := NewSwayInspectorWithPath(sock)
	win, err := ins.FocusedWindow(context.Background())
	if err != nil || win.AppID != "kitty" || win.Title != "shell" || win.Compositor != "sway" {
		t.Fatalf("FocusedWindow = %+v, err=%v", win, err)
	}
}

func TestSwayInspector_EnvUnsetAndLookup(t *testing.T) {
	t.Setenv("SWAYSOCK", "")
	ins := NewSwayInspector()
	_, err := ins.FocusedWindow(context.Background())
	if !errors.Is(err, ErrNoSwaySock) {
		t.Fatalf("got err=%v, want ErrNoSwaySock", err)
	}

	sock := startFakeSwaySock(t, func(conn net.Conn) {
		hdr := make([]byte, 14)
		_, _ = io.ReadFull(conn, hdr)
		payload := []byte(`{"nodes":[{"window_properties":{"class":"Slack","title":"Slack | #eng"},"focused":true}]}`)
		_, _ = conn.Write(encodeSwayIPCReply(4, payload))
	})
	t.Setenv("SWAYSOCK", sock)
	win, err := ins.FocusedWindow(context.Background())
	if err != nil || win.Class != "Slack" || win.Title != "Slack | #eng" {
		t.Fatalf("FocusedWindow after env update = %+v, err=%v", win, err)
	}
}

func TestSwayInspector_UnfocusedTree(t *testing.T) {
	sock := startFakeSwaySock(t, func(conn net.Conn) {
		hdr := make([]byte, 14)
		_, _ = io.ReadFull(conn, hdr)
		payload := []byte(`{"name":"root","focused":false,"nodes":[{"name":"ws1","focused":false}]}`)
		_, _ = conn.Write(encodeSwayIPCReply(4, payload))
	})

	ins := NewSwayInspectorWithPath(sock)
	win, err := ins.FocusedWindow(context.Background())
	if err != nil {
		t.Fatalf("unexpected error on unfocused tree: %v", err)
	}
	if win != (WindowInfo{}) {
		t.Fatalf("got %+v, want zero WindowInfo", win)
	}
}

func TestSwayInspector_ErrorCases(t *testing.T) {
	t.Run("dial failure", func(t *testing.T) {
		ins := NewSwayInspectorWithPath(filepath.Join(t.TempDir(), "missing.sock"))
		if _, err := ins.FocusedWindow(context.Background()); err == nil {
			t.Fatal("expected dial error")
		}
	})

	t.Run("timeout", func(t *testing.T) {
		done := make(chan struct{})
		defer close(done)
		sock := startFakeSwaySock(t, func(conn net.Conn) {
			hdr := make([]byte, 14)
			_, _ = io.ReadFull(conn, hdr)
			select {
			case <-done:
			case <-time.After(500 * time.Millisecond):
			}
		})
		ins := NewSwayInspectorWithPath(sock)
		start := time.Now()
		_, err := ins.FocusedWindow(context.Background())
		if err == nil {
			t.Fatal("expected timeout error")
		}
		if elapsed := time.Since(start); elapsed > 250*time.Millisecond {
			t.Fatalf("timeout took too long: %v", elapsed)
		}
	})

	t.Run("truncated header", func(t *testing.T) {
		sock := startFakeSwaySock(t, func(conn net.Conn) {
			hdr := make([]byte, 14)
			_, _ = io.ReadFull(conn, hdr)
			_, _ = conn.Write([]byte("i3-ipc\x00\x00"))
		})
		ins := NewSwayInspectorWithPath(sock)
		if _, err := ins.FocusedWindow(context.Background()); err == nil {
			t.Fatal("expected truncated header error")
		}
	})

	t.Run("truncated body", func(t *testing.T) {
		sock := startFakeSwaySock(t, func(conn net.Conn) {
			hdr := make([]byte, 14)
			_, _ = io.ReadFull(conn, hdr)
			resp := make([]byte, 14+3)
			copy(resp[0:6], "i3-ipc")
			binary.LittleEndian.PutUint32(resp[6:10], 20)
			binary.LittleEndian.PutUint32(resp[10:14], 4)
			copy(resp[14:], "{}")
			_, _ = conn.Write(resp)
		})
		ins := NewSwayInspectorWithPath(sock)
		if _, err := ins.FocusedWindow(context.Background()); err == nil {
			t.Fatal("expected truncated body error")
		}
	})

	t.Run("wrong magic", func(t *testing.T) {
		sock := startFakeSwaySock(t, func(conn net.Conn) {
			hdr := make([]byte, 14)
			_, _ = io.ReadFull(conn, hdr)
			resp := encodeSwayIPCReply(4, []byte(`{}`))
			copy(resp[0:6], "notipc")
			_, _ = conn.Write(resp)
		})
		ins := NewSwayInspectorWithPath(sock)
		if _, err := ins.FocusedWindow(context.Background()); err == nil {
			t.Fatal("expected wrong magic error")
		}
	})

	t.Run("wrong reply type", func(t *testing.T) {
		sock := startFakeSwaySock(t, func(conn net.Conn) {
			hdr := make([]byte, 14)
			_, _ = io.ReadFull(conn, hdr)
			_, _ = conn.Write(encodeSwayIPCReply(0, []byte(`{}`)))
		})
		ins := NewSwayInspectorWithPath(sock)
		if _, err := ins.FocusedWindow(context.Background()); err == nil {
			t.Fatal("expected wrong reply type error")
		}
	})

	t.Run("oversized reply", func(t *testing.T) {
		sock := startFakeSwaySock(t, func(conn net.Conn) {
			hdr := make([]byte, 14)
			_, _ = io.ReadFull(conn, hdr)
			var replyHdr [14]byte
			copy(replyHdr[0:6], "i3-ipc")
			binary.LittleEndian.PutUint32(replyHdr[6:10], MaxSwayReplyBytes+1)
			binary.LittleEndian.PutUint32(replyHdr[10:14], 4)
			_, _ = conn.Write(replyHdr[:])
		})
		ins := NewSwayInspectorWithPath(sock)
		if _, err := ins.FocusedWindow(context.Background()); err == nil {
			t.Fatal("expected oversized reply error")
		}
	})

	t.Run("invalid JSON", func(t *testing.T) {
		sock := startFakeSwaySock(t, func(conn net.Conn) {
			hdr := make([]byte, 14)
			_, _ = io.ReadFull(conn, hdr)
			_, _ = conn.Write(encodeSwayIPCReply(4, []byte(`{"nodes": [`)))
		})
		ins := NewSwayInspectorWithPath(sock)
		if _, err := ins.FocusedWindow(context.Background()); err == nil {
			t.Fatal("expected invalid JSON error")
		}
	})
}
