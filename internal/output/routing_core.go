package output

import (
	"encoding/json"
	"strings"

	"github.com/mschulkind-oss/mavor/internal/config"
)

// WindowInfo identifies the currently focused compositor window.
type WindowInfo struct {
	AppID      string
	Class      string
	Title      string
	Compositor string
}

// EffectiveOutput is the resolved output configuration for a single dispatch.
type EffectiveOutput struct {
	Mode             string
	PasteChord       string
	ClipboardBackend string
	CopyCommand      []string
	TypingDelayMS    *int
}

// ConfigOutput converts EffectiveOutput back to a config.Output value.
func (e EffectiveOutput) ConfigOutput() config.Output {
	return config.Output{
		Mode:             e.Mode,
		PasteChord:       e.PasteChord,
		ClipboardBackend: e.ClipboardBackend,
		CopyCommand:      e.CopyCommand,
		TypingDelayMS:    e.TypingDelayMS,
	}
}

type swayWindowProps struct {
	Class string `json:"class"`
	Title string `json:"title"`
}

type swayNode struct {
	Name             string           `json:"name"`
	AppID            string           `json:"app_id"`
	Focused          bool             `json:"focused"`
	WindowProperties *swayWindowProps `json:"window_properties"`
	Nodes            []swayNode       `json:"nodes"`
	FloatingNodes    []swayNode       `json:"floating_nodes"`
}

// FindFocusedWindow iteratively traverses nodes and floating_nodes in a Sway
// GET_TREE JSON payload and returns the deepest node with focused == true.
// Returns (_, false) when no node is focused or when treeJSON is malformed.
func FindFocusedWindow(treeJSON []byte) (WindowInfo, bool) {
	win, ok, _ := findFocusedWindow(treeJSON)
	return win, ok
}

// findFocusedWindow distinguishes malformed JSON from a valid unfocused tree so
// callers like SwayInspector can log parse errors while treating unfocused trees
// as a normal no-match.
func findFocusedWindow(treeJSON []byte) (WindowInfo, bool, error) {
	var root swayNode
	if err := json.Unmarshal(treeJSON, &root); err != nil {
		return WindowInfo{}, false, err
	}

	type stackItem struct {
		node  *swayNode
		depth int
	}

	stack := []stackItem{{node: &root, depth: 0}}
	var best *swayNode
	bestDepth := -1

	for len(stack) > 0 {
		item := stack[len(stack)-1]
		stack = stack[:len(stack)-1]

		if item.node.Focused && item.depth > bestDepth {
			best = item.node
			bestDepth = item.depth
		}

		nextDepth := item.depth + 1
		// Push floating_nodes then nodes in reverse so pre-order DFS visits
		// nodes[0..] before floating_nodes[0..].
		for i := len(item.node.FloatingNodes) - 1; i >= 0; i-- {
			stack = append(stack, stackItem{node: &item.node.FloatingNodes[i], depth: nextDepth})
		}
		for i := len(item.node.Nodes) - 1; i >= 0; i-- {
			stack = append(stack, stackItem{node: &item.node.Nodes[i], depth: nextDepth})
		}
	}

	if best == nil {
		return WindowInfo{}, false, nil
	}

	win := WindowInfo{
		AppID:      best.AppID,
		Title:      best.Name,
		Compositor: "sway",
	}
	if best.WindowProperties != nil {
		win.Class = best.WindowProperties.Class
		if win.Title == "" {
			win.Title = best.WindowProperties.Title
		}
	}
	return win, true, nil
}

// MatchGlob reports whether value matches pattern case-insensitively across
// Unicode runes. '*' matches zero or more runes (including '/') and '?' matches
// any single rune; no regex syntax is interpreted.
func MatchGlob(pattern, value string) bool {
	p := []rune(strings.ToLower(pattern))
	s := []rune(strings.ToLower(value))

	pi, si := 0, 0
	starIdx := -1
	matchIdx := 0

	for si < len(s) {
		switch {
		case pi < len(p) && (p[pi] == '?' || p[pi] == s[si]):
			pi++
			si++
		case pi < len(p) && p[pi] == '*':
			starIdx = pi
			matchIdx = si
			pi++
		case starIdx != -1:
			pi = starIdx + 1
			matchIdx++
			si = matchIdx
		default:
			return false
		}
	}

	for pi < len(p) && p[pi] == '*' {
		pi++
	}

	return pi == len(p)
}

// ResolveEffectiveOutput evaluates rules in order (first match wins), returning
// the merged EffectiveOutput and the 0-based matched rule index, or (-1) with
// base when no rule matches.
func ResolveEffectiveOutput(base config.Output, rules []config.OutputRule, win WindowInfo) (EffectiveOutput, int) {
	eff := EffectiveOutput{
		Mode:             base.Mode,
		PasteChord:       base.PasteChord,
		ClipboardBackend: base.ClipboardBackend,
		CopyCommand:      base.CopyCommand,
		TypingDelayMS:    base.TypingDelayMS,
	}

	for i, rule := range rules {
		if !ruleMatchesWindow(rule, win) {
			continue
		}
		if rule.Mode != "" {
			eff.Mode = rule.Mode
		}
		if rule.PasteChord != "" {
			eff.PasteChord = rule.PasteChord
		}
		if rule.TypingDelayMS != nil {
			eff.TypingDelayMS = rule.TypingDelayMS
		}
		return eff, i
	}

	return eff, -1
}

func ruleMatchesWindow(rule config.OutputRule, win WindowInfo) bool {
	if rule.AppID == "" && rule.Class == "" && rule.Title == "" {
		return false
	}
	if rule.AppID != "" && (win.AppID == "" || !MatchGlob(rule.AppID, win.AppID)) {
		return false
	}
	if rule.Class != "" && (win.Class == "" || !MatchGlob(rule.Class, win.Class)) {
		return false
	}
	if rule.Title != "" && (win.Title == "" || !MatchGlob(rule.Title, win.Title)) {
		return false
	}
	return true
}
