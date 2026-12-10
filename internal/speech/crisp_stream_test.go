package speech

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/mschulkind-oss/mavor/internal/audio"
	"github.com/mschulkind-oss/mavor/internal/models"
)

func TestCrispServerCommandWSPort(t *testing.T) {
	ctx := context.Background()

	cmd := CrispServerCommand(ctx, SupervisorConfig{
		BinaryPath:   "crispasr",
		ModelPath:    "/tmp/model.gguf",
		ServerSocket: "http://127.0.0.1:8123",
		WSPort:       8200,
	})
	if !slices.Contains(cmd.Args, "--ws-port") || !slices.Contains(cmd.Args, "8200") {
		t.Fatalf("expected --ws-port 8200 in args %v", cmd.Args)
	}
	if !slices.Contains(cmd.Env, "CRISPASR_NEMOTRON_MAX_TURN_SECONDS=180") {
		t.Fatalf("expected CRISPASR_NEMOTRON_MAX_TURN_SECONDS=180 in env")
	}

	plain := CrispServerCommand(ctx, SupervisorConfig{
		BinaryPath:   "crispasr",
		ModelPath:    "/tmp/model.gguf",
		ServerSocket: "http://127.0.0.1:8123",
	})
	if slices.Contains(plain.Args, "--ws-port") {
		t.Fatalf("unexpected --ws-port when WSPort == 0: %v", plain.Args)
	}
}

func TestCrispStreamTranscriberProtocol(t *testing.T) {
	pcm1 := []byte{1, 2, 3, 4}
	pcm2 := []byte{5, 6, 7, 8}

	var receivedChunks [][]byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close(websocket.StatusNormalClosure, "")

		ctx := r.Context()
		_ = conn.Write(ctx, websocket.MessageText, []byte(`{"type":"session.created","partial_transcription":true}`))

		deltas := []string{"hello ", "world"}
		deltaIdx := 0

		for {
			_, data, err := conn.Read(ctx)
			if err != nil {
				return
			}
			var msg struct {
				Type  string `json:"type"`
				Audio string `json:"audio"`
			}
			if err := json.Unmarshal(data, &msg); err != nil {
				t.Errorf("invalid client json: %v", err)
				return
			}
			switch msg.Type {
			case "input_audio_buffer.append":
				raw, err := base64.StdEncoding.DecodeString(msg.Audio)
				if err != nil {
					t.Errorf("invalid base64 audio: %v", err)
					return
				}
				receivedChunks = append(receivedChunks, raw)
				if deltaIdx < len(deltas) {
					evt, _ := json.Marshal(crispRealtimeEvent{
						Type:  "conversation.item.input_audio_transcription.delta",
						Delta: deltas[deltaIdx],
					})
					deltaIdx++
					_ = conn.Write(ctx, websocket.MessageText, evt)
				}
			case "input_audio_buffer.commit":
				evt, _ := json.Marshal(crispRealtimeEvent{
					Type:       "conversation.item.input_audio_transcription.completed",
					Transcript: "hello world!",
				})
				_ = conn.Write(ctx, websocket.MessageText, evt)
				return
			}
		}
	}))
	defer srv.Close()

	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/v1/realtime"
	tr := &CrispStreamTranscriber{
		ServerTranscriber: NewServerTranscriber(srv.URL),
		wsURL:             wsURL,
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	if err := tr.StartStream(ctx); err != nil {
		t.Fatalf("StartStream: %v", err)
	}

	if _, err := tr.FeedChunk(ctx, pcm1); err != nil {
		t.Fatalf("FeedChunk 1: %v", err)
	}
	if _, err := tr.FeedChunk(ctx, pcm2); err != nil {
		t.Fatalf("FeedChunk 2: %v", err)
	}

	// Wait briefly for the readLoop goroutine to process both delta events.
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		p, err := tr.FeedChunk(ctx, nil)
		if err != nil {
			t.Fatalf("FeedChunk nil: %v", err)
		}
		if p == "hello world" {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	p, err := tr.FeedChunk(ctx, nil)
	if err != nil {
		t.Fatalf("FeedChunk poll: %v", err)
	}
	if p != "hello world" {
		t.Fatalf("accumulated partial = %q, want %q", p, "hello world")
	}

	finalText, err := tr.StopStream(ctx)
	if err != nil {
		t.Fatalf("StopStream: %v", err)
	}
	if finalText != "hello world!" {
		t.Fatalf("StopStream = %q, want %q", finalText, "hello world!")
	}
	if len(receivedChunks) != 2 || !slices.Equal(receivedChunks[0], pcm1) || !slices.Equal(receivedChunks[1], pcm2) {
		t.Fatalf("receivedChunks = %v, want [%v, %v]", receivedChunks, pcm1, pcm2)
	}
}

func TestCrispStreamTranscriberAbort(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close(websocket.StatusNormalClosure, "")
		_ = conn.Write(r.Context(), websocket.MessageText, []byte(`{"type":"session.created"}`))
		for {
			if _, _, err := conn.Read(r.Context()); err != nil {
				return
			}
		}
	}))
	defer srv.Close()

	tr := &CrispStreamTranscriber{
		ServerTranscriber: NewServerTranscriber(srv.URL),
		wsURL:             "ws" + strings.TrimPrefix(srv.URL, "http"),
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	if err := tr.StartStream(ctx); err != nil {
		t.Fatalf("StartStream: %v", err)
	}
	if err := tr.AbortStream(ctx); err != nil {
		t.Fatalf("AbortStream: %v", err)
	}
	if _, err := tr.FeedChunk(ctx, []byte{1, 2}); err == nil {
		t.Fatalf("expected FeedChunk after AbortStream to fail")
	}
}

func TestCrispStreamTranscriberChunkingAndFinalSession(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close(websocket.StatusNormalClosure, "")
		ctx := r.Context()
		_ = conn.Write(ctx, websocket.MessageText, []byte(`{"type":"session.created"}`))
		for {
			_, data, err := conn.Read(ctx)
			if err != nil {
				return
			}
			var msg struct {
				Type string `json:"type"`
			}
			if json.Unmarshal(data, &msg) == nil && msg.Type == "input_audio_buffer.commit" {
				_ = conn.Write(ctx, websocket.MessageText, []byte(`{"type":"conversation.item.input_audio_transcription.completed","transcript":"streamed ok"}`))
				return
			}
		}
	}))
	defer srv.Close()

	tr := &CrispStreamTranscriber{
		ServerTranscriber: NewServerTranscriber("http://127.0.0.1:8123"),
		wsPort:            8200,
		wsURL:             "ws" + strings.TrimPrefix(srv.URL, "http"),
	}
	wrapped := WrapChunking(tr, "auto", nil)

	if _, ok := wrapped.(StreamTranscriber); !ok {
		t.Fatalf("WrapChunking(%T) does not implement StreamTranscriber", wrapped)
	}
	if _, ok := wrapped.(StreamAborter); !ok {
		t.Fatalf("WrapChunking(%T) does not implement StreamAborter", wrapped)
	}
	if ResidencyProbe(&CrispStreamTranscriber{
		ServerTranscriber: &ServerTranscriber{Supervisor: NewSupervisor(SupervisorConfig{CommandFunc: CrispServerCommand})},
	}) == nil {
		t.Fatalf("ResidencyProbe returned nil for supervised CrispStreamTranscriber")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	sess, err := NewFinalSession(ctx, wrapped, FinalSessionOptions{Mode: models.FinalStreaming})
	if err != nil {
		t.Fatalf("NewFinalSession: %v", err)
	}
	samples := make([]int16, 1600) // 100ms at 16kHz
	pcm := make([]byte, len(samples)*2)
	for i, s := range samples {
		binary.LittleEndian.PutUint16(pcm[i*2:], uint16(s))
	}
	wavPath := filepath.Join(t.TempDir(), "test.wav")
	if err := audio.WriteWAV(wavPath, samples, 16000); err != nil {
		t.Fatalf("WriteWAV: %v", err)
	}

	if err := sess.Feed(pcm); err != nil {
		t.Fatalf("Feed: %v", err)
	}
	res, err := sess.Finish(ctx, wavPath)
	if err != nil {
		t.Fatalf("Finish: %v", err)
	}
	if res.Text != "streamed ok" {
		t.Fatalf("FinalSession text = %q, want %q", res.Text, "streamed ok")
	}
}

func TestCrispStreamTranscriberMultiTurnAutoCommit(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close(websocket.StatusNormalClosure, "")

		ctx := r.Context()
		_ = conn.Write(ctx, websocket.MessageText, []byte(`{"type":"session.created","partial_transcription":true}`))

		appendCount := 0
		for {
			_, data, err := conn.Read(ctx)
			if err != nil {
				return
			}
			var msg struct {
				Type string `json:"type"`
			}
			if err := json.Unmarshal(data, &msg); err != nil {
				t.Errorf("invalid client json: %v", err)
				return
			}
			switch msg.Type {
			case "input_audio_buffer.append":
				appendCount++
				switch appendCount {
				case 1:
					evt, _ := json.Marshal(crispRealtimeEvent{
						Type:  "conversation.item.input_audio_transcription.delta",
						Delta: "first turn",
					})
					_ = conn.Write(ctx, websocket.MessageText, evt)
					completedEvt, _ := json.Marshal(crispRealtimeEvent{
						Type:       "conversation.item.input_audio_transcription.completed",
						Transcript: "first turn",
					})
					_ = conn.Write(ctx, websocket.MessageText, completedEvt)
				case 2:
					evt, _ := json.Marshal(crispRealtimeEvent{
						Type:  "conversation.item.input_audio_transcription.delta",
						Delta: "second turn",
					})
					_ = conn.Write(ctx, websocket.MessageText, evt)
				}
			case "input_audio_buffer.commit":
				evt, _ := json.Marshal(crispRealtimeEvent{
					Type:       "conversation.item.input_audio_transcription.completed",
					Transcript: "second turn",
				})
				_ = conn.Write(ctx, websocket.MessageText, evt)
				return
			}
		}
	}))
	defer srv.Close()

	tr := &CrispStreamTranscriber{
		ServerTranscriber: NewServerTranscriber(srv.URL),
		wsURL:             "ws" + strings.TrimPrefix(srv.URL, "http") + "/v1/realtime",
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	if err := tr.StartStream(ctx); err != nil {
		t.Fatalf("StartStream: %v", err)
	}

	if _, err := tr.FeedChunk(ctx, []byte{1, 2, 3, 4}); err != nil {
		t.Fatalf("FeedChunk 1: %v", err)
	}
	if _, err := tr.FeedChunk(ctx, []byte{5, 6, 7, 8}); err != nil {
		t.Fatalf("FeedChunk 2: %v", err)
	}

	deadline := time.Now().Add(time.Second)
	var gotPartial string
	for time.Now().Before(deadline) {
		p, err := tr.FeedChunk(ctx, nil)
		if err != nil {
			t.Fatalf("FeedChunk poll: %v", err)
		}
		gotPartial = p
		if p == "first turn second turn" {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if gotPartial != "first turn second turn" {
		t.Fatalf("live preview = %q, want %q", gotPartial, "first turn second turn")
	}

	finalText, err := tr.StopStream(ctx)
	if err != nil {
		t.Fatalf("StopStream: %v", err)
	}
	if finalText != "first turn second turn" {
		t.Fatalf("StopStream = %q, want %q", finalText, "first turn second turn")
	}
}

func TestCrispStreamTranscriberMultipleAutoCommitsAndEmptyFinalCommit(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close(websocket.StatusNormalClosure, "")

		ctx := r.Context()
		_ = conn.Write(ctx, websocket.MessageText, []byte(`{"type":"session.created","partial_transcription":true}`))

		appendCount := 0
		for {
			_, data, err := conn.Read(ctx)
			if err != nil {
				return
			}
			var msg struct {
				Type string `json:"type"`
			}
			if err := json.Unmarshal(data, &msg); err != nil {
				t.Errorf("invalid client json: %v", err)
				return
			}
			switch msg.Type {
			case "input_audio_buffer.append":
				appendCount++
				switch appendCount {
				case 1:
					evt, _ := json.Marshal(crispRealtimeEvent{
						Type:       "conversation.item.input_audio_transcription.completed",
						Transcript: "part one",
					})
					_ = conn.Write(ctx, websocket.MessageText, evt)
				case 2:
					evt, _ := json.Marshal(crispRealtimeEvent{
						Type:       "conversation.item.input_audio_transcription.completed",
						Transcript: "part two",
					})
					_ = conn.Write(ctx, websocket.MessageText, evt)
				}
			case "input_audio_buffer.commit":
				evt, _ := json.Marshal(crispRealtimeEvent{
					Type:       "conversation.item.input_audio_transcription.completed",
					Transcript: "",
				})
				_ = conn.Write(ctx, websocket.MessageText, evt)
				return
			}
		}
	}))
	defer srv.Close()

	tr := &CrispStreamTranscriber{
		ServerTranscriber: NewServerTranscriber(srv.URL),
		wsURL:             "ws" + strings.TrimPrefix(srv.URL, "http") + "/v1/realtime",
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	if err := tr.StartStream(ctx); err != nil {
		t.Fatalf("StartStream: %v", err)
	}

	if _, err := tr.FeedChunk(ctx, []byte{1, 2, 3, 4}); err != nil {
		t.Fatalf("FeedChunk 1: %v", err)
	}
	if _, err := tr.FeedChunk(ctx, []byte{5, 6, 7, 8}); err != nil {
		t.Fatalf("FeedChunk 2: %v", err)
	}

	deadline := time.Now().Add(time.Second)
	var gotPartial string
	for time.Now().Before(deadline) {
		p, err := tr.FeedChunk(ctx, nil)
		if err != nil {
			t.Fatalf("FeedChunk poll: %v", err)
		}
		gotPartial = p
		if p == "part one part two" {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if gotPartial != "part one part two" {
		t.Fatalf("live preview = %q, want %q", gotPartial, "part one part two")
	}

	finalText, err := tr.StopStream(ctx)
	if err != nil {
		t.Fatalf("StopStream: %v", err)
	}
	if finalText != "part one part two" {
		t.Fatalf("StopStream = %q, want %q", finalText, "part one part two")
	}
}
