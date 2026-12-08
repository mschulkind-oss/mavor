package speech

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/mschulkind-oss/mavor/internal/config"
	"github.com/mschulkind-oss/mavor/internal/models"
)

func TestLlamaHelperProcess(t *testing.T) {
	if os.Getenv("MAVOR_LLAMA_HELPER") != "1" {
		return
	}
	mode := os.Getenv("MAVOR_LLAMA_HELPER_MODE")
	ln, err := net.Listen("tcp", os.Getenv("MAVOR_LLAMA_HELPER_ADDR"))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	var healthCalls atomic.Int32
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/health":
			n := healthCalls.Add(1)
			if n < 3 {
				http.Error(w, `{"error":{"code":503,"message":"Loading model"}}`, http.StatusServiceUnavailable)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"status":"ok"}`)
		case "/v1/chat/completions":
			if mode == "fail-gpu" {
				http.Error(w, `{"error":"vulkan device lost"}`, http.StatusInternalServerError)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"choices": []map[string]any{
					{"message": map[string]string{"content": "recovered on cpu"}},
				},
			})
		default:
			http.NotFound(w, r)
		}
	})}
	_ = srv.Serve(ln)
	os.Exit(0)
}

func writeValidPCM16MonoWAV(t *testing.T, sampleRate int, pcm []byte) string {
	t.Helper()
	if len(pcm) == 0 {
		pcm = make([]byte, 3200) // 100ms silence
	}
	byteRate := sampleRate * 2
	var buf []byte
	buf = append(buf, "RIFF"...)
	buf = binary.LittleEndian.AppendUint32(buf, uint32(36+len(pcm)))
	buf = append(buf, "WAVEfmt "...)
	buf = binary.LittleEndian.AppendUint32(buf, 16)
	buf = binary.LittleEndian.AppendUint16(buf, 1) // PCM
	buf = binary.LittleEndian.AppendUint16(buf, 1) // mono
	buf = binary.LittleEndian.AppendUint32(buf, uint32(sampleRate))
	buf = binary.LittleEndian.AppendUint32(buf, uint32(byteRate))
	buf = binary.LittleEndian.AppendUint16(buf, 2)  // block align
	buf = binary.LittleEndian.AppendUint16(buf, 16) // bits per sample
	buf = append(buf, "data"...)
	buf = binary.LittleEndian.AppendUint32(buf, uint32(len(pcm)))
	buf = append(buf, pcm...)

	p := filepath.Join(t.TempDir(), "test.wav")
	if err := os.WriteFile(p, buf, 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestLlamaServerCommandArgs(t *testing.T) {
	cmd := LlamaServerCommand(context.Background(), SupervisorConfig{
		BinaryPath:   "/usr/bin/llama-server",
		ModelPath:    "/models/granite.gguf",
		MMProjPath:   "/models/mmproj.gguf",
		Threads:      6,
		NoGPU:        true,
		ServerSocket: "http://127.0.0.1:41234",
	})

	wantArgs := []string{
		"/usr/bin/llama-server",
		"-m", "/models/granite.gguf",
		"--mmproj", "/models/mmproj.gguf",
		"-t", "6",
		"-ngl", "0",
		"--host", "127.0.0.1",
		"--port", "41234",
	}
	if !reflect.DeepEqual(cmd.Args, wantArgs) {
		t.Fatalf("Args = %v, want %v", cmd.Args, wantArgs)
	}

	gpuCmd := LlamaServerCommand(context.Background(), SupervisorConfig{
		BinaryPath:   "/usr/bin/llama-server",
		ModelPath:    "/models/voxtral.gguf",
		MMProjPath:   "/models/mmproj.gguf",
		ServerSocket: "127.0.0.1:41235",
	})
	for _, a := range gpuCmd.Args {
		if a == "-ngl" {
			t.Fatalf("unexpected -ngl flag when NoGPU is false: %v", gpuCmd.Args)
		}
	}
}

func TestSupervisorWaitsForHealth200AndRecoversOnCPU(t *testing.T) {
	wavPath := writeValidPCM16MonoWAV(t, 16000, nil)
	var launches atomic.Int32

	lt := NewLlamaTranscriber("")
	lt.Model = "granite-speech-5.0-2b"
	lt.Logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	lt.Supervisor = NewSupervisor(SupervisorConfig{
		AllowCPUFallback: true,
		HealthPath:       "/health",
		PollInterval:     10 * time.Millisecond,
		Logger:           lt.Logger,
		CommandFunc: func(ctx context.Context, cfg SupervisorConfig) *exec.Cmd {
			host, port := hostPort(cfg.ServerSocket)
			n := launches.Add(1)
			mode := "fail-gpu"
			if cfg.NoGPU || n > 1 {
				mode = "ok"
			}
			cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestLlamaHelperProcess$")
			cmd.Env = append(os.Environ(),
				"MAVOR_LLAMA_HELPER=1",
				"MAVOR_LLAMA_HELPER_MODE="+mode,
				"MAVOR_LLAMA_HELPER_ADDR="+net.JoinHostPort(host, port),
			)
			return cmd
		},
	})
	defer func() { _ = lt.Close() }()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	got, err := lt.Transcribe(ctx, wavPath)
	if err != nil {
		t.Fatalf("Transcribe() error = %v", err)
	}
	if got != "recovered on cpu" {
		t.Errorf("Transcribe() = %q, want %q", got, "recovered on cpu")
	}
	if launches.Load() != 2 {
		t.Errorf("launches = %d, want 2 (GPU failed 500 -> CPU fallback)", launches.Load())
	}
}

func TestLlamaTranscriberChatProtocolAndErrors(t *testing.T) {
	wavPath := writeValidPCM16MonoWAV(t, 16000, []byte{1, 2, 3, 4})
	wantWAV, err := os.ReadFile(wavPath)
	if err != nil {
		t.Fatal(err)
	}

	var statusCode int
	var gotBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" {
			http.NotFound(w, r)
			return
		}
		if err := json.NewDecoder(r.Body).Decode(&gotBody); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if statusCode != 0 && statusCode != http.StatusOK {
			http.Error(w, "boom", statusCode)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{
				{"message": map[string]string{"content": "  hello llama world \n"}},
			},
		})
	}))
	defer srv.Close()

	lt := NewLlamaTranscriber(srv.URL)
	lt.Model = "granite-speech-5.0-2b"
	lt.Prompt = "mavor, Voxtral"
	lt.Logger = slog.New(slog.NewTextHandler(io.Discard, nil))

	statusCode = http.StatusOK
	got, err := lt.Transcribe(context.Background(), wavPath)
	if err != nil {
		t.Fatalf("Transcribe() = %v", err)
	}
	if got != "hello llama world" {
		t.Errorf("got %q, want %q", got, "hello llama world")
	}

	msgs := gotBody["messages"].([]any)
	content := msgs[0].(map[string]any)["content"].([]any)
	audioPart := content[0].(map[string]any)["input_audio"].(map[string]any)
	if audioPart["format"] != "wav" {
		t.Errorf("audio format = %v, want wav", audioPart["format"])
	}
	if audioPart["data"] != base64.StdEncoding.EncodeToString(wantWAV) {
		t.Error("input_audio data does not match WAV base64")
	}
	textPart := content[1].(map[string]any)["text"].(string)
	if !strings.Contains(textPart, "mavor, Voxtral") {
		t.Errorf("instruction %q does not contain vocabulary prompt", textPart)
	}

	vox := NewLlamaTranscriber(srv.URL)
	vox.Model = "voxtral-mini-3b"
	if got := vox.chatInstruction(); strings.Contains(strings.ToLower(got), "transcribe") {
		t.Errorf("voxtral chatInstruction %q contains \"transcribe\", which triggers model refusal", got)
	}

	// HTTP 400 is a plain error (not GPU fallback / inferenceServerError).
	statusCode = http.StatusBadRequest
	_, err = lt.Transcribe(context.Background(), wavPath)
	if err == nil {
		t.Fatal("expected error for HTTP 400")
	}
	var srvErr *inferenceServerError
	if errors.As(err, &srvErr) {
		t.Errorf("HTTP 400 wrapped as inferenceServerError: %v", err)
	}

	// Verify HTTP 500 is wrapped as inferenceServerError.
	statusCode = http.StatusInternalServerError
	_, err = lt.transcribeChat(context.Background(), wavPath)
	if !errors.As(err, &srvErr) {
		t.Errorf("HTTP 500 not wrapped as inferenceServerError: %v", err)
	}
}

func TestLlamaSupervisedGPUFailureReturnsGPURequestError(t *testing.T) {
	wavPath := writeValidPCM16MonoWAV(t, 16000, nil)
	lt := NewLlamaTranscriber("")
	lt.Model = "granite-speech-5.0-2b"
	lt.Logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	lt.Supervisor = NewSupervisor(SupervisorConfig{
		NoGPU:            false,
		AllowCPUFallback: false,
		HealthPath:       "/health",
		PollInterval:     10 * time.Millisecond,
		Logger:           lt.Logger,
		CommandFunc: func(ctx context.Context, cfg SupervisorConfig) *exec.Cmd {
			host, port := hostPort(cfg.ServerSocket)
			cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestLlamaHelperProcess$")
			cmd.Env = append(os.Environ(),
				"MAVOR_LLAMA_HELPER=1",
				"MAVOR_LLAMA_HELPER_MODE=fail-gpu",
				"MAVOR_LLAMA_HELPER_ADDR="+net.JoinHostPort(host, port),
			)
			return cmd
		},
	})
	defer func() { _ = lt.Close() }()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	_, err := lt.Transcribe(ctx, wavPath)
	if err == nil || !IsGPURequestFailure(err) {
		t.Fatalf("got err = %v, want IsGPURequestFailure(err) == true", err)
	}
}

func TestLlamaTranscriberRealtimeProtocol(t *testing.T) {
	// 40000 bytes (> 2 chunks of 16000 bytes) of mono 16-bit 16kHz PCM
	pcm := make([]byte, 40000)
	for i := range pcm {
		pcm[i] = byte(i)
	}
	wavPath := writeValidPCM16MonoWAV(t, 24000, pcm)

	var seenIntent string
	var gotRate int
	var receivedPCM []byte
	var sawFinalCommit bool

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/realtime" {
			http.NotFound(w, r)
			return
		}
		seenIntent = r.URL.Query().Get("intent")
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer func() { _ = conn.CloseNow() }()

		ctx := r.Context()
		_ = wsjson.Write(ctx, conn, map[string]any{
			"type": "session.created",
			"session": map[string]any{
				"audio": map[string]any{
					"input": map[string]any{
						"format": map[string]any{"rate": 16000},
					},
				},
			},
		})

		for {
			var msg map[string]any
			if err := wsjson.Read(ctx, conn, &msg); err != nil {
				return
			}
			switch msg["type"] {
			case "session.update":
				s := msg["session"].(map[string]any)
				in := s["audio"].(map[string]any)["input"].(map[string]any)
				gotRate = int(in["format"].(map[string]any)["rate"].(float64))
				_ = wsjson.Write(ctx, conn, map[string]any{"type": "session.updated"})
			case "input_audio_buffer.append":
				chunk, err := base64.StdEncoding.DecodeString(msg["audio"].(string))
				if err != nil {
					return
				}
				receivedPCM = append(receivedPCM, chunk...)
			case "input_audio_buffer.commit":
				if fin, _ := msg["final"].(bool); fin {
					sawFinalCommit = true
				}
				_ = wsjson.Write(ctx, conn, map[string]any{
					"type":    "conversation.item.input_audio_transcription.completed",
					"item_id": "item-0", "transcript": "first segment",
				})
				_ = wsjson.Write(ctx, conn, map[string]any{
					"type": "input_audio_buffer.committed", "item_id": "item-1",
				})
				_ = wsjson.Write(ctx, conn, map[string]any{
					"type":    "conversation.item.input_audio_transcription.delta",
					"item_id": "item-1", "delta": "second ",
				})
				_ = wsjson.Write(ctx, conn, map[string]any{
					"type":    "conversation.item.input_audio_transcription.completed",
					"item_id": "item-1", "transcript": "second segment",
				})
			}
		}
	}))
	defer srv.Close()

	lt := NewLlamaTranscriber(srv.URL)
	lt.Model = "voxtral-mini-4b-realtime"
	lt.Protocol = "realtime"
	lt.Logger = slog.New(slog.NewTextHandler(io.Discard, nil))

	got, err := lt.Transcribe(context.Background(), wavPath)
	if err != nil {
		t.Fatalf("realtime Transcribe() = %v", err)
	}
	if seenIntent != "transcription" {
		t.Errorf("intent query = %q, want transcription", seenIntent)
	}
	if gotRate != 24000 {
		t.Errorf("session.update rate = %d, want 24000", gotRate)
	}
	if !sawFinalCommit {
		t.Error("did not receive commit with final: true")
	}
	if len(receivedPCM) != len(pcm) {
		t.Errorf("received %d PCM bytes, want %d", len(receivedPCM), len(pcm))
	}
	if got != "first segment second segment" {
		t.Errorf("got %q, want %q", got, "first segment second segment")
	}
}

func TestLlamaTranscriberRealtimeErrorEvent(t *testing.T) {
	wavPath := writeValidPCM16MonoWAV(t, 16000, nil)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer func() { _ = conn.CloseNow() }()
		_ = wsjson.Write(r.Context(), conn, map[string]any{
			"type":  "error",
			"error": map[string]string{"message": "model does not support realtime"},
		})
	}))
	defer srv.Close()

	lt := NewLlamaTranscriber(srv.URL)
	lt.Protocol = "realtime"
	lt.Logger = slog.New(slog.NewTextHandler(io.Discard, nil))

	_, err := lt.Transcribe(context.Background(), wavPath)
	if err == nil || !strings.Contains(err.Error(), "model does not support realtime") {
		t.Fatalf("got error %v, want realtime error message", err)
	}
}

func TestFactoryAndResolveForLlamaModels(t *testing.T) {
	cfg := config.Default()
	cfg.Model = "granite-speech-5.0-2b"
	cfg.Paths.Models = t.TempDir()

	// Missing files error instructs `mavor models pull`.
	if _, err := Resolve(cfg); err == nil || !strings.Contains(err.Error(), "mavor models pull granite-speech-5.0-2b") {
		t.Fatalf("missing llama model error = %v, want pull instruction", err)
	}

	// Populate weights + mmproj on disk.
	modelDir := LlamaModelDir(cfg.Paths.Models, cfg.Model)
	if err := os.MkdirAll(modelDir, 0o755); err != nil {
		t.Fatal(err)
	}
	spec, _ := models.Lookup(cfg.Model)
	if err := os.WriteFile(filepath.Join(modelDir, spec.Filename), []byte("gguf"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Missing mmproj alone is also an error.
	if _, err := Resolve(cfg); err == nil || !strings.Contains(err.Error(), spec.MMProjFilename) {
		t.Fatalf("missing mmproj error = %v, want %s", err, spec.MMProjFilename)
	}
	if err := os.WriteFile(filepath.Join(modelDir, spec.MMProjFilename), []byte("mmproj"), 0o644); err != nil {
		t.Fatal(err)
	}

	cfg.Vocabulary.Words = []string{"mavor", "granite"}
	tr, err := Factory(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatalf("Factory: %v", err)
	}
	lt, ok := Unwrap(tr).(*LlamaTranscriber)
	if !ok {
		t.Fatalf("got %T, want *LlamaTranscriber", tr)
	}
	if lt.Protocol != "chat" {
		t.Errorf("Protocol = %q, want chat", lt.Protocol)
	}
	if lt.Prompt != "mavor, granite" {
		t.Errorf("Prompt = %q, want %q", lt.Prompt, "mavor, granite")
	}
	if lt.Supervisor == nil || lt.Supervisor.cfg.MMProjPath != filepath.Join(modelDir, spec.MMProjFilename) {
		t.Fatal("supervisor missing expected MMProjPath")
	}
	if lt.Supervisor.cfg.HealthPath != "/health" {
		t.Errorf("HealthPath = %q, want /health", lt.Supervisor.cfg.HealthPath)
	}

	// Realtime model ignores vocabulary prompt and configures realtime protocol;
	// remote placement needs no local files.
	cfg.Model = "voxtral-mini-4b-realtime"
	cfg.Advanced.Server = "http://127.0.0.1:9090"
	rtTr, err := Factory(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatalf("Factory remote realtime: %v", err)
	}
	rtLt, ok := Unwrap(rtTr).(*LlamaTranscriber)
	if !ok {
		t.Fatalf("got %T, want *LlamaTranscriber", rtTr)
	}
	if rtLt.Protocol != "realtime" || rtLt.Prompt != "" || rtLt.Supervisor != nil {
		t.Errorf("unexpected remote realtime config: protocol=%q prompt=%q supervisor=%v", rtLt.Protocol, rtLt.Prompt, rtLt.Supervisor)
	}
}
