package config

import (
	"fmt"
	"strings"
)

// ParsePasteChord parses a human-readable paste chord (e.g. "shift+insert",
// "ctrl+shift+v") into normalized wtype modifier names and a target key name.
// Empty or whitespace-only input defaults to DefaultPasteChord.
func ParsePasteChord(chord string) (mods []string, key string, err error) {
	chord = strings.TrimSpace(chord)
	if chord == "" {
		chord = DefaultPasteChord
	}
	parts := strings.Split(chord, "+")
	for _, part := range parts {
		p := strings.ToLower(strings.TrimSpace(part))
		if p == "" {
			continue
		}
		switch p {
		case "shift":
			mods = append(mods, "shift")
		case "ctrl", "control":
			mods = append(mods, "ctrl")
		case "alt", "meta":
			mods = append(mods, "alt")
		case "altgr":
			mods = append(mods, "altgr")
		case "super", "logo", "win":
			mods = append(mods, "logo")
		case "capslock":
			mods = append(mods, "capslock")
		default:
			if key != "" {
				return nil, "", fmt.Errorf("chord %q contains multiple keys (%q and %q)", chord, key, p)
			}
			key = normalizeKeyName(p)
		}
	}

	if key == "" {
		return nil, "", fmt.Errorf("chord %q contains no key", chord)
	}

	return mods, key, nil
}

func normalizeKeyName(key string) string {
	switch strings.ToLower(key) {
	case "insert", "ins":
		return "Insert"
	case "return", "enter":
		return "Return"
	case "escape", "esc":
		return "Escape"
	case "tab":
		return "Tab"
	case "space":
		return "space"
	case "backspace":
		return "BackSpace"
	case "delete", "del":
		return "Delete"
	default:
		if strings.HasPrefix(strings.ToLower(key), "f") && len(key) > 1 {
			return "F" + key[1:]
		}
		return key
	}
}
