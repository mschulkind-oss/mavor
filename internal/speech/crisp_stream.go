package speech

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
)

// CrispStreamTranscriber wraps a supervised CrispASR *ServerTranscriber to
// provide live WebSocket streaming via CrispASR's /v1/realtime endpoint
// (served on wsPort+1), implementing both StreamTranscriber and StreamAborter.
type CrispStreamTranscriber struct {
	*ServerTranscriber
	wsPort int
	wsURL  string // optional explicit URL override (primarily for tests)

	mu             sync.Mutex
	conn           *websocket.Conn
	readDone       chan struct{}
	committed      []string
	currentPartial string
	completedCount int
	completedCh    chan struct{}
	readErr        error
}

var (
	_ StreamTranscriber = (*CrispStreamTranscriber)(nil)
	_ StreamAborter     = (*CrispStreamTranscriber)(nil)
)

type crispRealtimeEvent struct {
	Type       string `json:"type"`
	Delta      string `json:"delta,omitempty"`
	Transcript string `json:"transcript,omitempty"`
	Error      *struct {
		Message string `json:"message"`
	} `json:"error,omitempty"`
}

func (c *CrispStreamTranscriber) realtimeURL() (string, error) {
	if c.wsURL != "" {
		return c.wsURL, nil
	}
	if c.wsPort > 0 {
		return fmt.Sprintf("ws://127.0.0.1:%d/v1/realtime", c.wsPort+1), nil
	}
	return "", errors.New("crisp streaming: no WebSocket port configured")
}

// StartStream ensures the supervised CrispASR server is running and opens a
// /v1/realtime WebSocket session for incremental transcription.
func (c *CrispStreamTranscriber) StartStream(ctx context.Context) error {
	_ = c.AbortStream(ctx)

	if c.Supervisor != nil {
		if err := c.Start(ctx); err != nil {
			return err
		}
	}

	wsURL, err := c.realtimeURL()
	if err != nil {
		return err
	}

	var conn *websocket.Conn
	// Briefly retry loopback ECONNREFUSED right after HTTP /health comes up.
	deadline := time.Now().Add(500 * time.Millisecond)
	for {
		conn, _, err = websocket.Dial(ctx, wsURL, nil)
		if err == nil {
			break
		}
		var opErr *net.OpError
		if !errors.As(err, &opErr) || time.Now().After(deadline) || ctx.Err() != nil {
			return fmt.Errorf("crisp realtime dial %s: %w", wsURL, err)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(25 * time.Millisecond):
		}
	}

	readDone := make(chan struct{})
	completedCh := make(chan struct{}, 1)

	c.mu.Lock()
	c.conn = conn
	c.readDone = readDone
	c.committed = nil
	c.currentPartial = ""
	c.completedCount = 0
	c.completedCh = completedCh
	c.readErr = nil
	c.mu.Unlock()

	go c.readLoop(conn, readDone, completedCh)
	return nil
}

func joinTranscript(committed []string, current string) string {
	parts := make([]string, 0, len(committed)+1)
	for _, p := range committed {
		if t := strings.TrimSpace(p); t != "" {
			parts = append(parts, t)
		}
	}
	if t := strings.TrimSpace(current); t != "" {
		parts = append(parts, t)
	}
	return strings.Join(parts, " ")
}

func (c *CrispStreamTranscriber) readLoop(conn *websocket.Conn, readDone chan struct{}, completedCh chan struct{}) {
	defer close(readDone)

	for {
		_, data, err := conn.Read(context.Background())
		if err != nil {
			c.mu.Lock()
			if c.conn == conn && c.readErr == nil {
				c.readErr = err
			}
			c.mu.Unlock()
			return
		}

		var evt crispRealtimeEvent
		if err := json.Unmarshal(data, &evt); err != nil {
			continue
		}

		switch evt.Type {
		case "conversation.item.input_audio_transcription.delta":
			c.mu.Lock()
			if c.conn == conn {
				c.currentPartial += evt.Delta
			}
			c.mu.Unlock()
		case "conversation.item.input_audio_transcription.completed":
			c.mu.Lock()
			if c.conn == conn {
				if t := strings.TrimSpace(evt.Transcript); t != "" {
					c.committed = append(c.committed, t)
				}
				c.currentPartial = ""
				c.completedCount++
			}
			c.mu.Unlock()
			select {
			case completedCh <- struct{}{}:
			default:
			}
		case "error":
			msg := "crisp realtime error"
			if evt.Error != nil && evt.Error.Message != "" {
				msg = evt.Error.Message
			}
			c.mu.Lock()
			if c.conn == conn {
				c.readErr = errors.New(msg)
			}
			c.mu.Unlock()
			select {
			case completedCh <- struct{}{}:
			default:
			}
		}
	}
}

// FeedChunk sends 16kHz mono s16le PCM bytes as a base64
// input_audio_buffer.append event and returns the accumulated partial text.
func (c *CrispStreamTranscriber) FeedChunk(ctx context.Context, chunk []byte) (string, error) {
	c.mu.Lock()
	conn := c.conn
	readErr := c.readErr
	c.mu.Unlock()

	if conn == nil {
		if readErr != nil {
			return "", readErr
		}
		return "", errors.New("crisp streaming: stream not started")
	}

	if len(chunk) > 0 {
		msg := struct {
			Type  string `json:"type"`
			Audio string `json:"audio"`
		}{
			Type:  "input_audio_buffer.append",
			Audio: base64.StdEncoding.EncodeToString(chunk),
		}
		payload, err := json.Marshal(msg)
		if err != nil {
			return "", err
		}
		if err := conn.Write(ctx, websocket.MessageText, payload); err != nil {
			return "", fmt.Errorf("crisp realtime append: %w", err)
		}
	}

	c.mu.Lock()
	partial := joinTranscript(c.committed, c.currentPartial)
	c.mu.Unlock()
	return partial, nil
}

// StopStream commits the audio buffer, waits for the completed transcript
// event from CrispASR, and closes the WebSocket session.
func (c *CrispStreamTranscriber) StopStream(ctx context.Context) (string, error) {
	c.mu.Lock()
	conn := c.conn
	readDone := c.readDone
	completedCh := c.completedCh
	beforeCommit := c.completedCount
	c.mu.Unlock()

	if conn == nil {
		return "", errors.New("crisp streaming: stream not started")
	}

	defer func() {
		_ = conn.Close(websocket.StatusNormalClosure, "")
		if readDone != nil {
			<-readDone
		}
		c.mu.Lock()
		if c.conn == conn {
			c.conn = nil
			c.readDone = nil
			c.completedCh = nil
			c.committed = nil
			c.currentPartial = ""
			c.completedCount = 0
		}
		c.mu.Unlock()
	}()

	commitPayload := []byte(`{"type":"input_audio_buffer.commit"}`)
	if err := conn.Write(ctx, websocket.MessageText, commitPayload); err != nil {
		return "", fmt.Errorf("crisp realtime commit: %w", err)
	}

	for {
		c.mu.Lock()
		done := c.completedCount > beforeCommit
		transcript := joinTranscript(c.committed, c.currentPartial)
		readErr := c.readErr
		c.mu.Unlock()

		if done {
			return transcript, nil
		}
		if readErr != nil {
			if transcript != "" {
				return transcript, nil
			}
			return "", fmt.Errorf("crisp realtime stream error: %w", readErr)
		}

		select {
		case <-completedCh:
		case <-readDone:
			c.mu.Lock()
			transcript := joinTranscript(c.committed, c.currentPartial)
			readErr := c.readErr
			c.mu.Unlock()
			if transcript != "" {
				return transcript, nil
			}
			if readErr != nil {
				return "", fmt.Errorf("crisp realtime stream closed: %w", readErr)
			}
			return "", nil
		case <-ctx.Done():
			_ = conn.CloseNow()
			return "", ctx.Err()
		}
	}
}

// AbortStream immediately tears down any active WebSocket session without
// committing or waiting for a final transcript.
func (c *CrispStreamTranscriber) AbortStream(ctx context.Context) error {
	c.mu.Lock()
	conn := c.conn
	readDone := c.readDone
	c.conn = nil
	c.readDone = nil
	c.completedCh = nil
	c.committed = nil
	c.currentPartial = ""
	c.completedCount = 0
	c.mu.Unlock()

	if conn == nil {
		return nil
	}
	_ = conn.CloseNow()
	if readDone != nil {
		select {
		case <-readDone:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return nil
}

// Close aborts any active streaming session and stops the underlying supervisor.
func (c *CrispStreamTranscriber) Close() error {
	_ = c.AbortStream(context.Background())
	return c.ServerTranscriber.Close()
}
