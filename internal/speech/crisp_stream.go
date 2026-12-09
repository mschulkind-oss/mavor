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

	mu        sync.Mutex
	conn      *websocket.Conn
	readDone  chan struct{}
	partial   string
	completed chan string
	readErr   error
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
	completed := make(chan string, 1)

	c.mu.Lock()
	c.conn = conn
	c.readDone = readDone
	c.partial = ""
	c.completed = completed
	c.readErr = nil
	c.mu.Unlock()

	go c.readLoop(conn, readDone, completed)
	return nil
}

func (c *CrispStreamTranscriber) readLoop(conn *websocket.Conn, readDone chan struct{}, completed chan string) {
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
				c.partial += evt.Delta
			}
			c.mu.Unlock()
		case "conversation.item.input_audio_transcription.completed":
			c.mu.Lock()
			if c.conn == conn && evt.Transcript != "" {
				c.partial = evt.Transcript
			}
			c.mu.Unlock()
			select {
			case completed <- evt.Transcript:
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
	partial := c.partial
	c.mu.Unlock()
	return strings.TrimSpace(partial), nil
}

// StopStream commits the audio buffer, waits for the completed transcript
// event from CrispASR, and closes the WebSocket session.
func (c *CrispStreamTranscriber) StopStream(ctx context.Context) (string, error) {
	c.mu.Lock()
	conn := c.conn
	readDone := c.readDone
	completed := c.completed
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
			c.completed = nil
		}
		c.mu.Unlock()
	}()

	commitPayload := []byte(`{"type":"input_audio_buffer.commit"}`)
	if err := conn.Write(ctx, websocket.MessageText, commitPayload); err != nil {
		return "", fmt.Errorf("crisp realtime commit: %w", err)
	}

	select {
	case transcript := <-completed:
		return strings.TrimSpace(transcript), nil
	case <-readDone:
		c.mu.Lock()
		partial := c.partial
		readErr := c.readErr
		c.mu.Unlock()
		if partial != "" {
			return strings.TrimSpace(partial), nil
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

// AbortStream immediately tears down any active WebSocket session without
// committing or waiting for a final transcript.
func (c *CrispStreamTranscriber) AbortStream(ctx context.Context) error {
	c.mu.Lock()
	conn := c.conn
	readDone := c.readDone
	c.conn = nil
	c.readDone = nil
	c.completed = nil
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
