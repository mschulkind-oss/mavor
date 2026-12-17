// Architecture and invariants: docs/reference/incremental-final-transcription.md

package models

import (
	"fmt"
	"strings"
)

// FinalMode selects when the main recognizer processes audio. Live modes are
// opt-in prototypes; only their finalized result can be emitted after release.
type FinalMode string

const (
	FinalAuto      FinalMode = "auto"
	FinalAfterStop FinalMode = "after-stop"
	FinalStreaming FinalMode = "streaming"
	FinalSegments  FinalMode = "segments"
)

// FinalCapabilities separates intrinsic native streaming from mavor's supported
// final execution modes. Eligibility is not a quality or speed guarantee.
type FinalCapabilities struct {
	NativeStreaming     bool
	StreamingFinal      bool
	IncrementalSegments bool
}

// FinalCapabilities derives eligibility from catalog identity and runtime flags.
// Any offline catalog model on a supported engine can process silence-bounded
// segments incrementally during capture; slow models are bounded by the live
// backlog budget and fall back to after-stop replay automatically.
func (m KnownModel) FinalCapabilities() FinalCapabilities {
	offlineEngine := m.Engine == "whisper" || m.Engine == "sherpa" || m.Engine == "crisp" || m.Engine == "llama"
	return FinalCapabilities{
		NativeStreaming:     m.Streaming,
		StreamingFinal:      (m.Engine == "sherpa" || m.Engine == "crisp") && m.Streaming,
		IncrementalSegments: offlineEngine && !m.Streaming,
	}
}

// FinalCapabilitiesFor never guesses identity from a path or a legacy alias.
func FinalCapabilitiesFor(name string) (FinalCapabilities, bool) {
	m, ok := Lookup(name)
	if !ok {
		return FinalCapabilities{}, false
	}
	return m.FinalCapabilities(), true
}

// ParseFinalMode defaults only an empty value to auto; all other values match
// exactly.
func ParseFinalMode(value string) (FinalMode, error) {
	switch FinalMode(value) {
	case "", FinalAuto:
		return FinalAuto, nil
	case FinalAfterStop:
		return FinalAfterStop, nil
	case FinalStreaming:
		return FinalStreaming, nil
	case FinalSegments:
		return FinalSegments, nil
	default:
		return "", fmt.Errorf("unknown final mode %q; choose auto, after-stop, streaming, segments", value)
	}
}

// Supports reports catalog eligibility, not loaded-backend compatibility.
func (c FinalCapabilities) Supports(mode FinalMode) bool {
	switch mode {
	case FinalAuto, FinalAfterStop:
		return true
	case FinalStreaming:
		return c.StreamingFinal
	case FinalSegments:
		return c.IncrementalSegments
	default:
		return false
	}
}

// ResolveFinalMode turns a configured mode (including auto) into the concrete
// execution mode for name: streaming for native streaming catalog models,
// segments for offline catalog models, and after-stop for unknown/custom paths.
func ResolveFinalMode(name string, mode FinalMode) (FinalMode, error) {
	if mode == "" || mode == FinalAuto {
		c, known := FinalCapabilitiesFor(name)
		if !known {
			return FinalAfterStop, nil
		}
		if c.StreamingFinal {
			return FinalStreaming, nil
		}
		if c.IncrementalSegments {
			return FinalSegments, nil
		}
		return FinalAfterStop, nil
	}
	if err := ValidateFinalSelection(name, mode); err != nil {
		return "", err
	}
	return mode, nil
}

// Modes returns supported modes in stable default-first order.
func (c FinalCapabilities) Modes() []FinalMode {
	modes := []FinalMode{FinalAfterStop}
	if c.StreamingFinal {
		modes = append(modes, FinalStreaming)
	}
	if c.IncrementalSegments {
		modes = append(modes, FinalSegments)
	}
	return modes
}

// ValidateFinalSelection permits unknown/custom identities only for auto and
// after-stop. Runtime startup must also check the actual loaded backend and
// model layout.
func ValidateFinalSelection(name string, mode FinalMode) error {
	c, known := FinalCapabilitiesFor(name)
	if c.Supports(mode) && (known || mode == FinalAfterStop || mode == FinalAuto) {
		return nil
	}
	var choices []string
	for _, m := range c.Modes() {
		choices = append(choices, string(m))
	}
	return fmt.Errorf("model %q does not support final mode %q; supported modes: %s", name, mode, strings.Join(choices, ", "))
}
