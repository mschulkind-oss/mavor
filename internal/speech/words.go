// Architecture and invariants: docs/reference/batch-word-timestamp-cli.md

package speech

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"math"
	"strings"

	"github.com/mschulkind-oss/mavor/internal/config"
	"github.com/mschulkind-oss/mavor/internal/models"
)

// Word is a single transcribed word with timing offsets relative to the start
// of the audio file.
type Word struct {
	Text           string   `json:"text"`
	StartSec       float64  `json:"startSec"`
	EndSec         float64  `json:"endSec"`
	EndSecInferred bool     `json:"endSecInferred,omitempty"`
	Prob           *float64 `json:"prob,omitempty"`
}

// Result is the output of a WordTranscriber invocation.
type Result struct {
	Text  string `json:"text"`
	Words []Word `json:"words"`
}

// WordChunk pairs a transcribed chunk Result with its audio offset window.
type WordChunk struct {
	StartSec float64
	EndSec   float64
	Result   Result
}

// WordTranscriber is an optional capability interface for backends that can
// produce word-level timestamps and confidence scores.
type WordTranscriber interface {
	TranscribeWords(ctx context.Context, wavPath string) (Result, error)
}

// TranscribeRequest holds CLI flag overrides for headless `mavor transcribe`.
type TranscribeRequest struct {
	Model          string
	JSON           bool
	WordTimestamps bool
	Prompt         string
	Hotwords       string
	ServerURL      string
	NoGPU          bool
	Threads        int
	Chunking       string
}

// ResolveTranscribeConfig merges CLI overrides onto base and validates flag
// compatibility without performing any I/O.
func ResolveTranscribeConfig(base config.Config, req TranscribeRequest) (config.Config, error) {
	if req.WordTimestamps && !req.JSON {
		return config.Config{}, fmt.Errorf("speech: --word-timestamps requires --json")
	}
	if req.Threads < 0 {
		return config.Config{}, fmt.Errorf("speech: --threads must be >= 0, got %d", req.Threads)
	}

	cfg := base
	if req.Model != "" {
		cfg.Model = req.Model
	}
	if req.ServerURL != "" {
		cfg.Advanced.Server = req.ServerURL
	}
	if req.NoGPU {
		cfg.Advanced.GPU = "off"
	}
	if req.Threads > 0 {
		cfg.Advanced.Threads = req.Threads
	}
	if req.Chunking != "" {
		cfg.Advanced.Chunking = req.Chunking
	}
	if cfg.Advanced.Chunking == "" {
		cfg.Advanced.Chunking = config.DefaultChunking
	}

	switch cfg.Advanced.Chunking {
	case "auto", "vad", "overlap", "off":
	default:
		return config.Config{}, fmt.Errorf("speech: invalid --chunking mode %q (must be auto, vad, overlap, or off)", cfg.Advanced.Chunking)
	}

	sel, err := models.Select(cfg.Model, cfg.Advanced.Placement, cfg.Advanced.Server)
	if err != nil {
		return config.Config{}, fmt.Errorf("speech: %w", err)
	}

	if req.Hotwords != "" && sel.Runtime != models.RuntimeSherpa {
		return config.Config{}, fmt.Errorf("speech: --hotwords is only supported for sherpa-onnx models, not %s (%s)", cfg.Model, sel.Runtime)
	}
	if req.Prompt != "" && sel.Runtime == models.RuntimeSherpa {
		return config.Config{}, fmt.Errorf("speech: --prompt is not supported for sherpa-onnx models (%s); use --hotwords instead", cfg.Model)
	}

	return cfg, nil
}

// CapPromptString truncates raw --prompt text at a word boundary to fit within
// WhisperPromptTokenCap estimated tokens and logs a warning if truncated.
func CapPromptString(prompt string, logger *slog.Logger) string {
	if logger == nil {
		logger = slog.Default()
	}
	prompt = strings.TrimSpace(prompt)
	if prompt == "" {
		return ""
	}
	words := strings.Fields(prompt)
	kept, dropped := CapPhrasesForPrompt(words, WhisperPromptTokenCap)
	if dropped == 0 {
		return prompt
	}
	logger.Warn("speech: prompt exceeds whisper initial prompt token cap; tail words dropped",
		"dropped", dropped, "kept", len(kept), "token_cap", WhisperPromptTokenCap)
	if len(kept) == 0 {
		runes := []rune(words[0])
		maxRunes := (WhisperPromptTokenCap - 1) * promptCharsPerToken
		if maxRunes > 0 && len(runes) > maxRunes {
			return string(runes[:maxRunes])
		}
		return words[0]
	}
	return strings.Join(kept, " ")
}

// AggregateSherpaTokensToWords groups sherpa-onnx subword tokens into whole
// words, computing exact or inferred endSec and optional exp(mean(logProb)).
func AggregateSherpaTokensToWords(tokens []string, timestamps, durations, ysLogProbs []float32, durationSec float64) []Word {
	if len(tokens) == 0 {
		return []Word{}
	}

	hasDurations := len(durations) == len(tokens) && len(durations) > 0
	hasLogProbs := len(ysLogProbs) == len(tokens) && len(ysLogProbs) > 0

	type pendingWord struct {
		text     strings.Builder
		startSec float64
		endSec   float64
		logProbs []float64
	}

	var raw []pendingWord
	var cur *pendingWord

	flush := func() {
		if cur == nil {
			return
		}
		text := strings.TrimSpace(cur.text.String())
		if text != "" {
			raw = append(raw, *cur)
		}
		cur = nil
	}

	for i, tok := range tokens {
		startsWord := strings.HasPrefix(tok, "\u2581") || strings.HasPrefix(tok, " ")
		piece := strings.TrimPrefix(tok, "\u2581")
		piece = strings.TrimPrefix(piece, " ")

		var ts float64
		if i < len(timestamps) {
			ts = float64(timestamps[i])
		}
		var end float64
		if hasDurations {
			end = ts + float64(durations[i])
		} else {
			end = ts
		}

		if cur == nil || startsWord {
			flush()
			cur = &pendingWord{
				startSec: ts,
				endSec:   end,
			}
		} else if end > cur.endSec {
			cur.endSec = end
		}

		cur.text.WriteString(piece)
		if hasLogProbs {
			cur.logProbs = append(cur.logProbs, float64(ysLogProbs[i]))
		}
	}
	flush()

	words := make([]Word, 0, len(raw))
	for i, pw := range raw {
		w := Word{
			Text:     strings.TrimSpace(pw.text.String()),
			StartSec: pw.startSec,
			EndSec:   pw.endSec,
		}
		if !hasDurations {
			w.EndSecInferred = true
			if i+1 < len(raw) {
				w.EndSec = raw[i+1].startSec
			} else if durationSec > 0 {
				w.EndSec = durationSec
			}
		}
		if hasLogProbs && len(pw.logProbs) > 0 {
			sum := 0.0
			for _, lp := range pw.logProbs {
				sum += lp
			}
			p := clampProb(math.Exp(sum / float64(len(pw.logProbs))))
			w.Prob = &p
		}
		words = append(words, w)
	}

	return clampWords(words, durationSec)
}

type whisperFullJSON struct {
	Transcription []struct {
		Text   string             `json:"text"`
		Tokens []whisperFullToken `json:"tokens"`
	} `json:"transcription"`
}

type whisperFullToken struct {
	Text    string `json:"text"`
	Offsets *struct {
		From int64 `json:"from"`
		To   int64 `json:"to"`
	} `json:"offsets"`
	Start *float64 `json:"start"`
	End   *float64 `json:"end"`
	P     *float64 `json:"p"`
	Prob  *float64 `json:"prob"`
}

// ParseWhisperFullJSON parses `whisper-cli -ojf` JSON output into a Result,
// skipping control tokens, stripping non-speech annotations, grouping subwords,
// and aggregating token probabilities by geometric mean.
func ParseWhisperFullJSON(data []byte, durationSec float64) (Result, error) {
	var doc whisperFullJSON
	if err := json.Unmarshal(data, &doc); err != nil {
		return Result{}, fmt.Errorf("speech: parse whisper JSON: %w", err)
	}

	var allWords []Word
	for _, seg := range doc.Transcription {
		segWords := aggregateWhisperTokens(seg.Tokens)
		allWords = append(allWords, segWords...)
	}

	allWords = clampWords(allWords, durationSec)
	return Result{
		Text:  joinWordTexts(allWords),
		Words: allWords,
	}, nil
}

type serverVerboseJSON struct {
	Text  string `json:"text"`
	Words []struct {
		Word        string   `json:"word"`
		Text        string   `json:"text"`
		Start       float64  `json:"start"`
		End         float64  `json:"end"`
		Prob        *float64 `json:"prob"`
		Probability *float64 `json:"probability"`
	} `json:"words"`
	Segments []struct {
		Text  string `json:"text"`
		Words []struct {
			Word        string   `json:"word"`
			Text        string   `json:"text"`
			Start       float64  `json:"start"`
			End         float64  `json:"end"`
			Prob        *float64 `json:"prob"`
			Probability *float64 `json:"probability"`
		} `json:"words"`
		Tokens json.RawMessage `json:"tokens"`
	} `json:"segments"`
}

// ParseServerVerboseJSON parses OpenAI / whisper-server `verbose_json` output.
// It fails loudly if the response contains speech text without word/token timings.
func ParseServerVerboseJSON(data []byte, durationSec float64) (Result, error) {
	var doc serverVerboseJSON
	if err := json.Unmarshal(data, &doc); err != nil {
		return Result{}, fmt.Errorf("speech: parse server verbose_json: %w", err)
	}

	var words []Word
	hasTimings := doc.Words != nil

	for _, w := range doc.Words {
		txt := w.Word
		if txt == "" {
			txt = w.Text
		}
		p := w.Prob
		if p == nil {
			p = w.Probability
		}
		words = append(words, Word{
			Text:     strings.TrimSpace(txt),
			StartSec: w.Start,
			EndSec:   w.End,
			Prob:     clampProbPtr(p),
		})
	}

	if len(words) == 0 {
		for _, seg := range doc.Segments {
			if seg.Words != nil {
				hasTimings = true
				for _, w := range seg.Words {
					txt := w.Word
					if txt == "" {
						txt = w.Text
					}
					p := w.Prob
					if p == nil {
						p = w.Probability
					}
					words = append(words, Word{
						Text:     strings.TrimSpace(txt),
						StartSec: w.Start,
						EndSec:   w.End,
						Prob:     clampProbPtr(p),
					})
				}
			} else if len(seg.Tokens) > 0 {
				var toks []whisperFullToken
				if err := json.Unmarshal(seg.Tokens, &toks); err == nil && len(toks) > 0 {
					hasTimings = true
					words = append(words, aggregateWhisperTokens(toks)...)
				}
			}
		}
	}

	if !hasTimings && strings.TrimSpace(StripNonSpeech(doc.Text)) != "" {
		return Result{}, fmt.Errorf("speech: server verbose_json response omitted word/token timings")
	}

	words = stripNonSpeechWords(words)
	words = clampWords(words, durationSec)

	text := joinWordTexts(words)
	if text == "" && len(words) == 0 {
		text = StripNonSpeech(doc.Text)
	}
	return Result{
		Text:  text,
		Words: words,
	}, nil
}

// StitchWordChunks shifts chunk word timestamps by each chunk's StartSec,
// concatenates silence-split chunks, deduplicates overlapping chunks at the
// overlap midpoint using normalized suffix/prefix alignment, and clamps
// timestamps to [0, durationSec] monotonically.
func StitchWordChunks(chunks []WordChunk, durationSec float64) Result {
	if len(chunks) == 0 {
		return Result{Words: []Word{}}
	}

	var out []Word
	var textOut string
	prevEnd := 0.0

	for i, ch := range chunks {
		shifted := make([]Word, len(ch.Result.Words))
		for j, w := range ch.Result.Words {
			w.StartSec += ch.StartSec
			w.EndSec += ch.StartSec
			shifted[j] = w
		}

		overlapping := i > 0 && prevEnd > ch.StartSec
		if i == 0 {
			out = append(out, shifted...)
			textOut = strings.TrimSpace(ch.Result.Text)
		} else if !overlapping {
			out = append(out, shifted...)
			t := strings.TrimSpace(ch.Result.Text)
			if t != "" {
				if textOut == "" {
					textOut = t
				} else {
					textOut += " " + t
				}
			}
		} else {
			mid := (prevEnd + ch.StartSec) / 2.0
			out = stitchWordPair(out, shifted, mid)
			textOut = StitchOverlappingTexts(textOut, ch.Result.Text)
		}

		if ch.EndSec > prevEnd {
			prevEnd = ch.EndSec
		}
	}

	out = clampWords(out, durationSec)
	if len(out) > 0 {
		textOut = joinWordTexts(out)
	}
	return Result{
		Text:  textOut,
		Words: out,
	}
}

func stitchWordPair(left, right []Word, mid float64) []Word {
	if len(left) == 0 {
		return right
	}
	if len(right) == 0 {
		return left
	}

	c1 := make([]string, len(left))
	for i, w := range left {
		c1[i] = cleanWordToken(w.Text)
	}
	c2 := make([]string, len(right))
	for i, w := range right {
		c2[i] = cleanWordToken(w.Text)
	}

	maxK := len(c1)
	if len(c2) < maxK {
		maxK = len(c2)
	}
	if maxK > 25 {
		maxK = 25
	}

	bestK := 0
	bestStart2 := 0
	for k := maxK; k >= 2; k-- {
		suffix := c1[len(c1)-k:]
		maxStart2 := 12
		if len(c2)-k < maxStart2 {
			maxStart2 = len(c2) - k
		}
		for start2 := 0; start2 <= maxStart2; start2++ {
			matched := true
			for m := 0; m < k; m++ {
				if c2[start2+m] != suffix[m] {
					matched = false
					break
				}
			}
			if matched {
				bestK = k
				bestStart2 = start2
				break
			}
		}
		if bestK > 0 {
			break
		}
	}

	if bestK > 0 {
		leftMatchStart := len(left) - bestK
		keptFromMatch := 0
		for m := 0; m < bestK; m++ {
			if left[leftMatchStart+m].StartSec <= mid {
				keptFromMatch = m + 1
			} else {
				break
			}
		}
		res := make([]Word, 0, leftMatchStart+keptFromMatch+len(right))
		res = append(res, left[:leftMatchStart+keptFromMatch]...)
		res = append(res, right[bestStart2+keptFromMatch:]...)
		return res
	}

	// No lexical match: split cleanly at the overlap midpoint timestamp.
	leftCut := len(left)
	for leftCut > 0 && left[leftCut-1].StartSec > mid {
		leftCut--
	}
	rightStart := 0
	for rightStart < len(right) && right[rightStart].StartSec <= mid {
		rightStart++
	}
	res := make([]Word, 0, leftCut+(len(right)-rightStart))
	res = append(res, left[:leftCut]...)
	res = append(res, right[rightStart:]...)
	return res
}

func aggregateWhisperTokens(tokens []whisperFullToken) []Word {
	type pendingWord struct {
		text     strings.Builder
		startSec float64
		endSec   float64
		probs    []float64
	}

	var raw []Word
	var cur *pendingWord

	flush := func() {
		if cur == nil {
			return
		}
		txt := strings.TrimSpace(cur.text.String())
		if txt != "" {
			raw = append(raw, Word{
				Text:     txt,
				StartSec: cur.startSec,
				EndSec:   cur.endSec,
				Prob:     geometricMeanProb(cur.probs),
			})
		}
		cur = nil
	}

	for _, tok := range tokens {
		if isWhisperControlToken(tok.Text) {
			continue
		}
		startsWord := strings.HasPrefix(tok.Text, " ") || strings.HasPrefix(tok.Text, "\t")
		piece := strings.TrimLeft(tok.Text, " \t")

		startSec, endSec := whisperTokenTimes(tok)
		p := tok.P
		if p == nil {
			p = tok.Prob
		}

		if cur == nil || startsWord {
			flush()
			cur = &pendingWord{
				startSec: startSec,
				endSec:   endSec,
			}
		} else if endSec > cur.endSec {
			cur.endSec = endSec
		}

		cur.text.WriteString(piece)
		if p != nil {
			cur.probs = append(cur.probs, *p)
		}
	}
	flush()

	return stripNonSpeechWords(raw)
}

func isWhisperControlToken(t string) bool {
	return (strings.HasPrefix(t, "[_") && strings.HasSuffix(t, "]")) ||
		(strings.HasPrefix(t, "<|") && strings.HasSuffix(t, "|>"))
}

func whisperTokenTimes(tok whisperFullToken) (float64, float64) {
	if tok.Offsets != nil {
		return float64(tok.Offsets.From) / 1000.0, float64(tok.Offsets.To) / 1000.0
	}
	var start, end float64
	if tok.Start != nil {
		start = *tok.Start
	}
	if tok.End != nil {
		end = *tok.End
	}
	return start, end
}

func stripNonSpeechWords(words []Word) []Word {
	out := make([]Word, 0, len(words))
	for i := 0; i < len(words); i++ {
		w := words[i]
		if opener, closer, ok := unclosedNonSpeechDelimiter(w.Text); ok {
			closedAt := -1
			for j := i + 1; j < len(words); j++ {
				if strings.Contains(words[j].Text, closer) {
					closedAt = j
					break
				}
				if strings.Contains(words[j].Text, opener) {
					break
				}
			}
			if closedAt >= 0 {
				i = closedAt
				continue
			}
		}

		cleaned := strings.TrimSpace(nonSpeechSpan.ReplaceAllString(w.Text, ""))
		if cleaned == "" {
			continue
		}
		w.Text = cleaned
		out = append(out, w)
	}
	return out
}

func unclosedNonSpeechDelimiter(s string) (opener, closer string, ok bool) {
	switch {
	case strings.Contains(s, "[") && !strings.Contains(s, "]"):
		return "[", "]", true
	case strings.Contains(s, "(") && !strings.Contains(s, ")"):
		return "(", ")", true
	case strings.Count(s, "*")%2 == 1:
		return "*", "*", true
	default:
		return "", "", false
	}
}

func geometricMeanProb(probs []float64) *float64 {
	if len(probs) == 0 {
		return nil
	}
	sumLog := 0.0
	for _, p := range probs {
		if p < 1e-12 {
			p = 1e-12
		}
		sumLog += math.Log(p)
	}
	mean := clampProb(math.Exp(sumLog / float64(len(probs))))
	return &mean
}

func clampProb(p float64) float64 {
	if p < 0 {
		return 0
	}
	if p > 1 {
		return 1
	}
	return p
}

func clampProbPtr(p *float64) *float64 {
	if p == nil {
		return nil
	}
	v := clampProb(*p)
	return &v
}

func clampWords(words []Word, durationSec float64) []Word {
	if len(words) == 0 {
		return []Word{}
	}
	for i := range words {
		if words[i].StartSec < 0 {
			words[i].StartSec = 0
		}
		if durationSec > 0 && words[i].StartSec > durationSec {
			words[i].StartSec = durationSec
		}
		if i > 0 && words[i].StartSec < words[i-1].StartSec {
			words[i].StartSec = words[i-1].StartSec
		}
		if words[i].EndSec < words[i].StartSec {
			words[i].EndSec = words[i].StartSec
		}
		if durationSec > 0 && words[i].EndSec > durationSec {
			words[i].EndSec = durationSec
		}
	}
	return words
}

func joinWordTexts(words []Word) string {
	if len(words) == 0 {
		return ""
	}
	parts := make([]string, len(words))
	for i, w := range words {
		parts[i] = w.Text
	}
	return strings.Join(parts, " ")
}
