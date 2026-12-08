package speech

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
)

const realtimeAudioChunkBytes = 16000 // 0.5s of 16 kHz mono PCM16

// LlamaPrompt formats the user's vocabulary as a comma-separated phrase list
// for llama.cpp chat-based audio-LLM prompts. It returns empty when nothing is
// configured so the caller sends only the base transcription instruction.
func LlamaPrompt(v Vocabulary) string {
	if v.Empty() {
		return ""
	}
	return strings.Join(v.Phrases, ", ")
}

// LlamaTranscriber sends audio recordings to a warm supervised llama-server
// (or a remote llama.cpp server) over OpenAI-compatible HTTP chat completions
// or WebSocket realtime transcription.
type LlamaTranscriber struct {
	// Endpoint is an HTTP/HTTPS URL or Unix socket path when using a remote
	// server; empty when Supervisor owns the child process.
	Endpoint string

	// Model is the model name sent in /v1/chat/completions requests.
	Model string

	// Prompt carries comma-separated vocabulary phrases appended to the chat
	// transcription instruction. Ignored in realtime mode.
	Prompt string

	// Protocol selects the llama-server endpoint: "" or "chat" uses
	// POST /v1/chat/completions with input_audio; "realtime" uses
	// WebSocket /v1/realtime?intent=transcription.
	Protocol string

	// Client is the http.Client used for HTTP and WebSocket requests. If nil,
	// one is constructed lazily and reused across calls.
	Client *http.Client

	// Supervisor is an optional child server supervisor running llama-server.
	Supervisor *Supervisor

	// Logger is the structured logger.
	Logger *slog.Logger

	clientOnce sync.Once
	built      *http.Client
}

// NewLlamaTranscriber creates a LlamaTranscriber targeting endpoint.
func NewLlamaTranscriber(endpoint string) *LlamaTranscriber {
	return &LlamaTranscriber{
		Endpoint: endpoint,
		Logger:   slog.Default(),
	}
}

// Start ensures the supervised llama-server child is running when configured.
func (l *LlamaTranscriber) Start(ctx context.Context) error {
	if l.Supervisor != nil {
		return l.Supervisor.Start(ctx)
	}
	return nil
}

// Close stops the supervised llama-server child when configured.
func (l *LlamaTranscriber) Close() error {
	if l.Supervisor != nil {
		return l.Supervisor.Stop()
	}
	return nil
}

// Transcribe sends wavPath to llama-server using either the chat completions
// or realtime WebSocket protocol, applying GPU-to-CPU fallback if enabled.
func (l *LlamaTranscriber) Transcribe(ctx context.Context, wavPath string) (string, error) {
	return runSupervisedWithGPUFallback(ctx, wavPath, l.Supervisor, l.transcribeOnce)
}

func (l *LlamaTranscriber) transcribeOnce(ctx context.Context, wavPath string) (string, error) {
	log := l.logger()
	if l.Supervisor != nil && !l.Supervisor.IsRunning() {
		log.Info("speech: llama-server not running; starting via supervisor")
		if err := l.Supervisor.Start(ctx); err != nil {
			return "", fmt.Errorf("speech: start llama-server: %w", err)
		}
	}
	if l.Protocol == "realtime" {
		return l.transcribeRealtime(ctx, wavPath)
	}
	return l.transcribeChat(ctx, wavPath)
}

func (l *LlamaTranscriber) logger() *slog.Logger {
	if l.Logger != nil {
		return l.Logger
	}
	return slog.Default()
}

func (l *LlamaTranscriber) client() *http.Client {
	if l.Client != nil {
		return l.Client
	}
	l.clientOnce.Do(func() {
		l.built = buildHTTPClient(supervisedTarget(l.Supervisor, l.Endpoint))
	})
	return l.built
}

func (l *LlamaTranscriber) baseURL() string {
	return httpBaseURL(supervisedTarget(l.Supervisor, l.Endpoint))
}

func (l *LlamaTranscriber) chatInstruction() string {
	base := "Transcribe this audio file."
	if strings.HasPrefix(l.Model, "voxtral-") {
		// Voxtral Mini 3B's chat tuning refuses requests containing "transcribe"
		// as if text-only, but returns a clean verbatim transcript when asked
		// what the speaker is saying.
		base = "What is the speaker saying? Output only the exact spoken words, with no intro, explanation, or quotation marks."
	}
	if l.Prompt == "" {
		return base
	}
	return base + " Pay special attention to these terms and spellings: " + l.Prompt
}

func (l *LlamaTranscriber) transcribeChat(ctx context.Context, wavPath string) (string, error) {
	wavBytes, err := os.ReadFile(wavPath)
	if err != nil {
		return "", fmt.Errorf("speech: llama: read wav %s: %w", wavPath, err)
	}

	reqBody := struct {
		Model       string  `json:"model,omitempty"`
		Temperature float64 `json:"temperature"`
		Messages    []struct {
			Role    string `json:"role"`
			Content []any  `json:"content"`
		} `json:"messages"`
	}{
		Model:       l.Model,
		Temperature: 0,
		Messages: []struct {
			Role    string `json:"role"`
			Content []any  `json:"content"`
		}{
			{
				Role: "user",
				Content: []any{
					map[string]any{
						"type": "input_audio",
						"input_audio": map[string]string{
							"data":   base64.StdEncoding.EncodeToString(wavBytes),
							"format": "wav",
						},
					},
					map[string]string{
						"type": "text",
						"text": l.chatInstruction(),
					},
				},
			},
		},
	}

	payload, err := json.Marshal(reqBody)
	if err != nil {
		return "", fmt.Errorf("speech: llama: marshal request: %w", err)
	}

	base := l.baseURL()
	if base == "" {
		return "", errors.New("speech: llama: no endpoint configured")
	}
	reqURL := base + "/v1/chat/completions"

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, reqURL, bytes.NewReader(payload))
	if err != nil {
		return "", fmt.Errorf("speech: llama: new request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")

	log := l.logger()
	log.Info("speech: sending llama-server chat transcription request",
		"url", reqURL, "model", l.Model, "wav", wavPath, "body_bytes", len(payload))

	start := time.Now()
	resp, err := l.client().Do(req)
	if err != nil {
		return "", &inferenceServerError{err: fmt.Errorf("speech: llama-server request failed: %w", err)}
	}
	respBytes, readErr := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if readErr != nil {
		if resp.StatusCode >= 400 && resp.StatusCode < 500 {
			return "", fmt.Errorf("speech: llama-server rejected request %d: read response: %w", resp.StatusCode, readErr)
		}
		return "", &inferenceServerError{err: fmt.Errorf("speech: llama-server read response: %w", readErr)}
	}

	log.Info("speech: llama-server response received",
		"status", resp.StatusCode, "duration_ms", time.Since(start).Milliseconds(), "body_len", len(respBytes))

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		statusErr := fmt.Errorf("speech: llama-server returned status %d: %s",
			resp.StatusCode, strings.TrimSpace(string(respBytes)))
		if resp.StatusCode >= 500 {
			return "", &inferenceServerError{err: statusErr}
		}
		return "", statusErr
	}

	var parsed struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
		Error *struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(respBytes, &parsed); err != nil {
		return "", fmt.Errorf("speech: llama-server invalid JSON response: %w", err)
	}
	if parsed.Error != nil && parsed.Error.Message != "" {
		return "", fmt.Errorf("speech: llama-server error: %s", parsed.Error.Message)
	}
	if len(parsed.Choices) == 0 {
		return "", errors.New("speech: llama-server response contained no choices")
	}
	return strings.TrimSpace(parsed.Choices[0].Message.Content), nil
}

type realtimeEvent struct {
	Type       string `json:"type"`
	ItemID     string `json:"item_id,omitempty"`
	Delta      string `json:"delta,omitempty"`
	Transcript string `json:"transcript,omitempty"`
	Session    *struct {
		Audio *struct {
			Input *struct {
				Format *struct {
					Rate int `json:"rate"`
				} `json:"format"`
			} `json:"input"`
		} `json:"audio"`
	} `json:"session,omitempty"`
	Error *struct {
		Message string `json:"message"`
	} `json:"error,omitempty"`
}

func (l *LlamaTranscriber) transcribeRealtime(ctx context.Context, wavPath string) (string, error) {
	sampleRate, pcm, err := readPCM16MonoWAV(wavPath)
	if err != nil {
		return "", fmt.Errorf("speech: llama realtime: %w", err)
	}

	base := l.baseURL()
	if base == "" {
		return "", errors.New("speech: llama realtime: no endpoint configured")
	}
	wsURL := strings.Replace(base, "http://", "ws://", 1)
	wsURL = strings.Replace(wsURL, "https://", "wss://", 1) + "/v1/realtime?intent=transcription"

	log := l.logger()
	log.Info("speech: opening llama-server realtime transcription session",
		"url", wsURL, "model", l.Model, "sample_rate", sampleRate, "pcm_bytes", len(pcm))

	start := time.Now()
	conn, _, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{
		HTTPClient: l.client(),
	})
	if err != nil {
		return "", &inferenceServerError{err: fmt.Errorf("speech: llama realtime dial: %w", err)}
	}
	defer func() { _ = conn.CloseNow() }()

	if err := awaitRealtimeEvent(ctx, conn, "session.created"); err != nil {
		return "", &inferenceServerError{err: fmt.Errorf("speech: llama realtime handshake: %w", err)}
	}

	update := map[string]any{
		"type": "session.update",
		"session": map[string]any{
			"audio": map[string]any{
				"input": map[string]any{
					"format": map[string]any{
						"rate": sampleRate,
					},
				},
			},
		},
	}
	if err := wsjson.Write(ctx, conn, update); err != nil {
		return "", &inferenceServerError{err: fmt.Errorf("speech: llama realtime session.update: %w", err)}
	}
	if err := awaitRealtimeEvent(ctx, conn, "session.updated"); err != nil {
		return "", &inferenceServerError{err: fmt.Errorf("speech: llama realtime session.update: %w", err)}
	}

	for offset := 0; offset < len(pcm); offset += realtimeAudioChunkBytes {
		end := min(offset+realtimeAudioChunkBytes, len(pcm))
		appendMsg := map[string]any{
			"type":  "input_audio_buffer.append",
			"audio": base64.StdEncoding.EncodeToString(pcm[offset:end]),
		}
		if err := wsjson.Write(ctx, conn, appendMsg); err != nil {
			return "", &inferenceServerError{err: fmt.Errorf("speech: llama realtime append: %w", err)}
		}
	}

	if err := wsjson.Write(ctx, conn, map[string]any{
		"type":  "input_audio_buffer.commit",
		"final": true,
	}); err != nil {
		return "", &inferenceServerError{err: fmt.Errorf("speech: llama realtime commit: %w", err)}
	}

	var itemOrder []string
	seen := map[string]bool{}
	completed := map[string]string{}
	deltas := make(map[string]*strings.Builder)
	noteItem := func(id string) {
		if id != "" && !seen[id] {
			seen[id] = true
			itemOrder = append(itemOrder, id)
		}
	}
	var finalItemID string

	for {
		var ev realtimeEvent
		if err := wsjson.Read(ctx, conn, &ev); err != nil {
			if ctx.Err() == nil && (errors.Is(err, io.EOF) || websocket.CloseStatus(err) == websocket.StatusNormalClosure) {
				break
			}
			return "", &inferenceServerError{err: fmt.Errorf("speech: llama realtime read: %w", err)}
		}
		switch ev.Type {
		case "error":
			msg := "unknown realtime server error"
			if ev.Error != nil && ev.Error.Message != "" {
				msg = ev.Error.Message
			}
			return "", &inferenceServerError{err: fmt.Errorf("speech: llama realtime server error: %s", msg)}
		case "input_audio_buffer.committed":
			noteItem(ev.ItemID)
			finalItemID = ev.ItemID
		case "conversation.item.input_audio_transcription.delta":
			noteItem(ev.ItemID)
			b := deltas[ev.ItemID]
			if b == nil {
				b = &strings.Builder{}
				deltas[ev.ItemID] = b
			}
			b.WriteString(ev.Delta)
		case "conversation.item.input_audio_transcription.completed":
			noteItem(ev.ItemID)
			completed[ev.ItemID] = ev.Transcript
			if finalItemID != "" && ev.ItemID == finalItemID {
				goto done
			}
		}
	}

done:
	_ = conn.Close(websocket.StatusNormalClosure, "")

	var parts []string
	for _, id := range itemOrder {
		if t, ok := completed[id]; ok {
			if trimmed := strings.TrimSpace(t); trimmed != "" {
				parts = append(parts, trimmed)
			}
			continue
		}
		if b := deltas[id]; b != nil {
			if trimmed := strings.TrimSpace(b.String()); trimmed != "" {
				parts = append(parts, trimmed)
			}
		}
	}
	out := strings.TrimSpace(strings.Join(parts, " "))
	log.Info("speech: llama realtime transcription completed",
		"duration_ms", time.Since(start).Milliseconds(), "text_len", len(out))
	return out, nil
}

func awaitRealtimeEvent(ctx context.Context, conn *websocket.Conn, want string) error {
	for {
		var ev realtimeEvent
		if err := wsjson.Read(ctx, conn, &ev); err != nil {
			return err
		}
		if ev.Type == "error" {
			msg := "realtime error"
			if ev.Error != nil && ev.Error.Message != "" {
				msg = ev.Error.Message
			}
			return errors.New(msg)
		}
		if ev.Type == want {
			return nil
		}
	}
}

func readPCM16MonoWAV(path string) (sampleRate int, pcm []byte, err error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return 0, nil, err
	}
	if len(b) < 12 || string(b[:4]) != "RIFF" || string(b[8:12]) != "WAVE" {
		return 0, nil, errors.New("invalid WAV")
	}
	var validFmt bool
	for i := 12; i+8 <= len(b); {
		n := int(binary.LittleEndian.Uint32(b[i+4 : i+8]))
		id := string(b[i : i+4])
		i += 8
		if n > len(b)-i {
			return 0, nil, errors.New("truncated WAV chunk")
		}
		p := b[i : i+n]
		if id == "fmt " && n >= 16 {
			audioFmt := binary.LittleEndian.Uint16(p[0:2])
			channels := binary.LittleEndian.Uint16(p[2:4])
			rate := binary.LittleEndian.Uint32(p[4:8])
			bits := binary.LittleEndian.Uint16(p[14:16])
			if audioFmt == 1 && channels == 1 && bits == 16 && rate > 0 {
				validFmt = true
				sampleRate = int(rate)
			}
		}
		if id == "data" {
			if !validFmt || n%2 != 0 {
				return 0, nil, errors.New("requires mono 16-bit PCM WAV")
			}
			return sampleRate, p, nil
		}
		i += n + n%2
	}
	return 0, nil, errors.New("missing WAV data")
}
