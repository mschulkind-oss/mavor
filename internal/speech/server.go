package speech

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime/multipart"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/mschulkind-oss/mavor/internal/audio"
)

// ServerTranscriber sends audio recordings to a warm local whisper-server or OpenAI-compatible
// speech-to-text HTTP/Unix socket server.
type ServerTranscriber struct {
	// Endpoint is either a Unix domain socket path (e.g. "/run/user/1000/mavor-server.sock", "unix:///tmp/mavor.sock")
	// or an HTTP/HTTPS URL (e.g. "http://localhost:8080").
	Endpoint string

	// Model is the model name to pass in the request (e.g. "whisper-base.en").
	Model string

	// Prompt is the initial prompt sent with every request, as the `prompt`
	// form field both whisper.cpp's server and the OpenAI transcription API
	// accept. It carries the vocabulary to a server mavor did not start and
	// cannot pass flags to. Empty sends no field.
	Prompt string

	// Client is the http.Client used to send requests. If nil, one is created automatically.
	Client *http.Client

	// Supervisor is an optional child server supervisor.
	Supervisor *Supervisor

	// Logger is the structured logger.
	Logger *slog.Logger

	// mu guards learnedPath, the request path a previous call found the
	// server answering on. Discovering it costs one 404, and paying that on
	// every utterance would put it in the latency of every dictation. It is a
	// path rather than a whole URL because the address can move under us: a
	// supervised child that restarts comes back on a different port.
	clientOnce sync.Once
	built      *http.Client

	mu          sync.Mutex
	learnedPath string
}

// NewServerTranscriber creates a new ServerTranscriber pointing to endpoint.
func NewServerTranscriber(endpoint string) *ServerTranscriber {
	return &ServerTranscriber{
		Endpoint: endpoint,
		Logger:   slog.Default(),
	}
}

// Start ensures the child server process is running if a Supervisor is configured.
func (s *ServerTranscriber) Start(ctx context.Context) error {
	if s.Supervisor != nil {
		return s.Supervisor.Start(ctx)
	}
	return nil
}

// Close stops the child server process if a Supervisor is configured.
func (s *ServerTranscriber) Close() error {
	if s.Supervisor != nil {
		return s.Supervisor.Stop()
	}
	return nil
}

// Transcribe sends the WAV file at wavPath to the server and returns the transcribed text.
func (s *ServerTranscriber) Transcribe(ctx context.Context, wavPath string) (string, error) {
	return runSupervisedWithGPUFallback(ctx, wavPath, s.Supervisor, s.transcribeOnce)
}

// TranscribeWords sends the WAV file at wavPath to the server requesting
// verbose_json with word-level timestamps, failing loudly if the server omits
// word or token timings.
func (s *ServerTranscriber) TranscribeWords(ctx context.Context, wavPath string) (Result, error) {
	return runSupervisedWithGPUFallback(ctx, wavPath, s.Supervisor, s.transcribeWordsOnce)
}

func runSupervisedWithGPUFallback[T any](
	ctx context.Context,
	wavPath string,
	sup *Supervisor,
	once func(context.Context, string) (T, error),
) (T, error) {
	var zero T
	gpu := sup != nil && sup.GPUEnabled()
	res, err := once(ctx, wavPath)
	var serverErr *inferenceServerError
	if err == nil || sup == nil || ctx.Err() != nil ||
		!errors.As(err, &serverErr) || !sup.CPUFallbackAllowed() || !sup.GPUEnabled() {
		if err != nil && gpu && sup != nil && sup.GPUEnabled() && ctx.Err() == nil && errors.As(err, &serverErr) && !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
			if _, wavErr := readFinalPCM(wavPath); wavErr == nil {
				return res, &GPURequestError{Err: err}
			}
		}
		return res, err
	}
	if cpuErr := sup.FallbackToCPU(ctx, err); cpuErr != nil {
		return zero, errors.Join(err, cpuErr)
	}
	// Nothing has been emitted yet. Replay the same WAV, not preview text or
	// a new recording, and never recursively retry a failed CPU request.
	res, cpuErr := once(ctx, wavPath)
	if cpuErr != nil {
		return zero, errors.Join(err, cpuErr)
	}
	return res, nil
}

// inferenceServerError distinguishes transport/server failures from local file
// errors and rejected requests, where changing devices cannot repair the input.
type inferenceServerError struct{ err error }

func (e *inferenceServerError) Error() string { return e.err.Error() }
func (e *inferenceServerError) Unwrap() error { return e.err }

type serverFormField struct {
	key   string
	value string
}

func (s *ServerTranscriber) transcribeOnce(ctx context.Context, wavPath string) (string, error) {
	respBytes, err := s.postTranscription(ctx, wavPath, []serverFormField{
		{key: "response_format", value: "json"},
	})
	if err != nil {
		return "", err
	}

	// Try unmarshaling OpenAI-format JSON response
	var jsonResp struct {
		Text  *string         `json:"text"`
		Error json.RawMessage `json:"error"`
	}
	if err := json.Unmarshal(respBytes, &jsonResp); err == nil {
		if len(jsonResp.Error) > 0 && string(jsonResp.Error) != "null" {
			return "", fmt.Errorf("speech: server error: %s", string(jsonResp.Error))
		}
		if jsonResp.Text != nil {
			return strings.TrimSpace(*jsonResp.Text), nil
		}
	}

	// Fall back to plain text response
	return strings.TrimSpace(string(respBytes)), nil
}

func (s *ServerTranscriber) transcribeWordsOnce(ctx context.Context, wavPath string) (Result, error) {
	info, err := audio.InspectWAV(wavPath)
	if err != nil {
		return Result{}, fmt.Errorf("speech: server: %w", err)
	}
	if info.DataBytes == 0 {
		return Result{Words: []Word{}}, nil
	}

	respBytes, err := s.postTranscription(ctx, wavPath, []serverFormField{
		{key: "response_format", value: "verbose_json"},
		{key: "timestamp_granularities[]", value: "word"},
	})
	if err != nil {
		return Result{}, err
	}

	var errResp struct {
		Error json.RawMessage `json:"error"`
	}
	if err := json.Unmarshal(respBytes, &errResp); err == nil {
		if len(errResp.Error) > 0 && string(errResp.Error) != "null" {
			return Result{}, fmt.Errorf("speech: server error: %s", string(errResp.Error))
		}
	}

	return ParseServerVerboseJSON(respBytes, info.Duration.Seconds())
}

func (s *ServerTranscriber) postTranscription(ctx context.Context, wavPath string, fields []serverFormField) ([]byte, error) {
	log := s.Logger
	if log == nil {
		log = slog.Default()
	}

	// Auto-start supervisor if supervised server is not running
	if s.Supervisor != nil && !s.Supervisor.IsRunning() {
		log.Info("speech: server not running; starting via supervisor")
		if err := s.Supervisor.Start(ctx); err != nil {
			return nil, fmt.Errorf("speech: start server: %w", err)
		}
	}

	file, err := os.Open(wavPath)
	if err != nil {
		return nil, fmt.Errorf("speech: server: open wav %s: %w", wavPath, err)
	}
	defer file.Close()

	var body bytes.Buffer
	writer := multipart.NewWriter(&body)

	part, err := writer.CreateFormFile("file", filepath.Base(wavPath))
	if err != nil {
		return nil, fmt.Errorf("speech: server: create form file: %w", err)
	}
	if _, err := io.Copy(part, file); err != nil {
		return nil, fmt.Errorf("speech: server: copy audio data: %w", err)
	}

	if s.Model != "" {
		if err := writer.WriteField("model", s.Model); err != nil {
			return nil, fmt.Errorf("speech: server: write model field: %w", err)
		}
	}
	if s.Prompt != "" {
		if err := writer.WriteField("prompt", s.Prompt); err != nil {
			return nil, fmt.Errorf("speech: server: write prompt field: %w", err)
		}
	}
	for _, f := range fields {
		if err := writer.WriteField(f.key, f.value); err != nil {
			return nil, fmt.Errorf("speech: server: write %s field: %w", f.key, err)
		}
	}
	if err := writer.Close(); err != nil {
		return nil, fmt.Errorf("speech: server: close multipart writer: %w", err)
	}

	client := s.client()
	contentType := writer.FormDataContentType()
	payload := body.Bytes()

	// Two families of server answer this call on two different paths, and
	// nothing in the endpoint says which one is listening: whisper.cpp serves
	// /inference, everything OpenAI-compatible serves /v1/audio/transcriptions.
	// Try in turn and keep the one that answers.
	candidates := s.candidateURLs()
	var respBytes []byte
	var lastStatus int
	for i, reqURL := range candidates {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, reqURL, bytes.NewReader(payload))
		if err != nil {
			return nil, fmt.Errorf("speech: server: new request: %w", err)
		}
		req.Header.Set("Content-Type", contentType)
		req.Header.Set("Accept", "application/json, text/plain, */*")

		log.Info("speech: sending transcription request to server",
			"endpoint", s.Endpoint,
			"url", reqURL,
			"model", s.Model,
			"wav", wavPath,
			"body_bytes", len(payload),
		)

		start := time.Now()
		resp, err := client.Do(req)
		if err != nil {
			return nil, &inferenceServerError{err: fmt.Errorf("speech: server request failed: %w", err)}
		}
		elapsed := time.Since(start)
		respBytes, err = io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil {
			if resp.StatusCode >= 400 && resp.StatusCode < 500 {
				return nil, fmt.Errorf("speech: rejected request %d: read response: %w", resp.StatusCode, err)
			}
			return nil, &inferenceServerError{err: fmt.Errorf("speech: server: read response: %w", err)}
		}
		lastStatus = resp.StatusCode

		log.Info("speech: server response received",
			"status", resp.StatusCode,
			"duration_ms", elapsed.Milliseconds(),
			"body_len", len(respBytes),
		)

		if wrongPath(resp.StatusCode) && i < len(candidates)-1 {
			log.Info("speech: server does not serve this path; trying the next one",
				"url", reqURL, "status", resp.StatusCode)
			continue
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			err := fmt.Errorf("speech: server returned status %d: %s", resp.StatusCode, strings.TrimSpace(string(respBytes)))
			if resp.StatusCode >= 500 {
				return nil, &inferenceServerError{err: err}
			}
			return nil, err
		}
		s.rememberURL(reqURL)
		break
	}
	if lastStatus == 0 {
		return nil, errors.New("speech: server: no endpoint to send the request to")
	}
	return respBytes, nil
}

// knownPaths are the two request paths a transcription server answers on.
// whisper.cpp's own server is first because it is the one mavor supervises;
// the OpenAI path is what every hosted-compatible server uses.
var knownPaths = []string{"/inference", "/v1/audio/transcriptions"}

// candidateURLs is the ordered list of URLs to try. A path the user wrote
// themselves is the only candidate — a 404 from it is an error to report, not
// a reason to go looking around someone else's server.
func (s *ServerTranscriber) candidateURLs() []string {
	base := s.baseURL()
	for _, p := range knownPaths {
		if strings.HasSuffix(base, p) {
			return []string{base}
		}
	}

	s.mu.Lock()
	learned := s.learnedPath
	s.mu.Unlock()
	if learned != "" {
		return []string{base + learned}
	}

	urls := make([]string, 0, len(knownPaths))
	for _, p := range knownPaths {
		urls = append(urls, base+p)
	}
	return urls
}

// baseURL turns the configured endpoint into an origin the http client can
// use. A Unix socket has no host, so it gets a placeholder: the dialer in
// buildHTTPClient ignores it and connects to the socket path.
func (s *ServerTranscriber) baseURL() string {
	return httpBaseURL(s.target())
}

func httpBaseURL(endpoint string) string {
	if endpoint == "" {
		return ""
	}
	if isUnix, _ := IsUnixSocket(endpoint); isUnix {
		return "http://localhost"
	}
	if !strings.HasPrefix(endpoint, "http://") && !strings.HasPrefix(endpoint, "https://") {
		endpoint = "http://" + endpoint
	}
	return strings.TrimRight(endpoint, "/")
}

// target is where requests actually go. A supervised child may be listening
// somewhere other than the configured endpoint, and it is the supervisor that
// knows where — see Supervisor.Endpoint.
func (s *ServerTranscriber) target() string {
	return supervisedTarget(s.Supervisor, s.Endpoint)
}

func supervisedTarget(sup *Supervisor, endpoint string) string {
	if sup != nil {
		if ep := sup.Endpoint(); ep != "" {
			return ep
		}
	}
	return endpoint
}

// rememberURL records which of the known paths answered, so the next call
// goes straight there even if the address it sits behind has changed.
func (s *ServerTranscriber) rememberURL(u string) {
	for _, p := range knownPaths {
		if strings.HasSuffix(u, p) {
			s.mu.Lock()
			s.learnedPath = p
			s.mu.Unlock()
			return
		}
	}
}

// wrongPath reports whether a status means "not here" rather than "this
// failed". Only those two are worth retrying elsewhere; a 500 from the right
// endpoint is a server problem and trying another path would hide it.
func wrongPath(status int) bool {
	return status == http.StatusNotFound || status == http.StatusMethodNotAllowed
}

// client returns the HTTP client for this transcriber, building it once. A
// fresh http.Client per utterance means a fresh Transport, which means no
// connection is ever kept alive between them — every dictation reopened the
// socket to a server running on this same machine.
func (s *ServerTranscriber) client() *http.Client {
	if s.Client != nil {
		return s.Client
	}
	s.clientOnce.Do(func() { s.built = s.buildClient() })
	return s.built
}

func (s *ServerTranscriber) buildClient() *http.Client {
	return buildHTTPClient(s.target())
}

func buildHTTPClient(target string) *http.Client {
	isUnix, socketPath := IsUnixSocket(target)
	if isUnix {
		transport := &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				var d net.Dialer
				return d.DialContext(ctx, "unix", socketPath)
			},
		}
		return &http.Client{Transport: transport}
	}
	return &http.Client{Transport: http.DefaultTransport}
}

// GPURequestError means a supervised GPU-enabled server request failed, not
// proof of an OOM or even of hardware GPU use. Startup and validation failures
// and unsuccessful explicit CPU retries never receive this classification.
type GPURequestError struct{ Err error }

func (e *GPURequestError) Error() string { return e.Err.Error() }
func (e *GPURequestError) Unwrap() error { return e.Err }
func IsGPURequestFailure(err error) bool {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	var e *GPURequestError
	return errors.As(err, &e)
}
