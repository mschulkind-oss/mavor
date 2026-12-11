package models

import (
	"reflect"
	"strings"
	"testing"
)

func TestFinalCapabilitiesCatalog(t *testing.T) {
	for _, m := range Catalog {
		c, ok := FinalCapabilitiesFor(m.Name)
		offlineEngine := m.Engine == "whisper" || m.Engine == "sherpa" || m.Engine == "crisp" || m.Engine == "llama"
		want := FinalCapabilities{
			NativeStreaming:     m.Streaming,
			StreamingFinal:      (m.Engine == "sherpa" || m.Engine == "crisp") && m.Streaming,
			IncrementalSegments: offlineEngine && !m.Streaming,
		}
		if !ok || c != want || m.FinalCapabilities() != want {
			t.Errorf("%s: got %+v, want %+v", m.Name, c, want)
		}
		modes := []FinalMode{FinalAfterStop}
		if want.StreamingFinal {
			modes = append(modes, FinalStreaming)
		}
		if want.IncrementalSegments {
			modes = append(modes, FinalSegments)
		}
		if !reflect.DeepEqual(c.Modes(), modes) {
			t.Errorf("%s modes = %v", m.Name, c.Modes())
		}
		for _, mode := range []FinalMode{FinalAuto, FinalAfterStop, FinalStreaming, FinalSegments, "invalid"} {
			supported := mode == FinalAuto || mode == FinalAfterStop || mode == FinalStreaming && want.StreamingFinal || mode == FinalSegments && want.IncrementalSegments
			if c.Supports(mode) != supported || (ValidateFinalSelection(m.Name, mode) == nil) != supported {
				t.Errorf("%s/%s eligibility mismatch", m.Name, mode)
			}
		}
		resolved, err := ResolveFinalMode(m.Name, FinalAuto)
		wantAuto := FinalAfterStop
		if want.StreamingFinal {
			wantAuto = FinalStreaming
		} else if want.IncrementalSegments {
			wantAuto = FinalSegments
		}
		if err != nil || resolved != wantAuto {
			t.Errorf("%s auto resolved = (%q, %v), want %q", m.Name, resolved, err, wantAuto)
		}
	}
}

func TestFinalModesStrictParsingAndUnknownIdentity(t *testing.T) {
	for _, s := range []string{"", "auto", "after-stop", "streaming", "segments"} {
		got, err := ParseFinalMode(s)
		want := FinalMode(s)
		if s == "" {
			want = FinalAuto
		}
		if err != nil || got != want {
			t.Errorf("parse %q = %q, %v", s, got, err)
		}
	}
	for _, s := range []string{"Streaming", " streaming", "segments ", "batch"} {
		_, err := ParseFinalMode(s)
		if err == nil || !strings.Contains(err.Error(), "auto, after-stop, streaming, segments") {
			t.Errorf("parse %q: %v", s, err)
		}
	}
	for _, name := range []string{"missing", "/models/nemotron-streaming-en-560ms", "parakeet", "sherpa/parakeet-tdt-0.6b-v2"} {
		c, ok := FinalCapabilitiesFor(name)
		if ok || c != (FinalCapabilities{}) {
			t.Errorf("unknown %q guessed capabilities", name)
		}
		if err := ValidateFinalSelection(name, FinalAfterStop); err != nil {
			t.Fatal(err)
		}
		if got, err := ResolveFinalMode(name, FinalAuto); err != nil || got != FinalAfterStop {
			t.Errorf("unknown %q auto = (%q, %v), want after-stop", name, got, err)
		}
		for _, mode := range []FinalMode{FinalStreaming, FinalSegments, "invalid"} {
			if ValidateFinalSelection(name, mode) == nil {
				t.Errorf("unknown %q accepted %s", name, mode)
			}
		}
	}
	// Eligibility checks the engine/layout flags too, not merely the name.
	for _, m := range []KnownModel{
		{Name: "parakeet-tdt-0.6b-v2", Engine: "unknown"},
		{Name: "parakeet-tdt-0.6b-v2", Engine: ""},
		{Name: "parakeet-tdt-0.6b-v2", Engine: "sherpa", Streaming: true},
		{Name: "cohere-transcribe-2.0-nano", Engine: "crisp", Streaming: true},
	} {
		if m.FinalCapabilities().IncrementalSegments {
			t.Errorf("unsafe segment eligibility: %+v", m)
		}
	}
	// Non-streaming models across all supported offline engines are eligible.
	for _, name := range []string{"cohere-transcribe-2.0-nano", "parakeet-tdt-0.6b-v2", "whisper-base.en", "granite-speech-5.0-2b"} {
		if err := ValidateFinalSelection(name, FinalSegments); err != nil {
			t.Errorf("ValidateFinalSelection(%q, segments) = %v, want nil", name, err)
		}
	}
	if (KnownModel{Engine: "whisper", Streaming: true}).FinalCapabilities().StreamingFinal {
		t.Fatal("non-sherpa streaming final accepted")
	}
}

func TestVoxtral4bRealtimeDoesNotUseBrokenStreamingFinal(t *testing.T) {
	resolved, err := ResolveFinalMode("voxtral-mini-4b-realtime-crisp", FinalAuto)
	if err != nil || resolved != FinalSegments {
		t.Fatalf("ResolveFinalMode(voxtral-mini-4b-realtime-crisp, auto) = (%q, %v), want (%q, nil)", resolved, err, FinalSegments)
	}
	if err := ValidateFinalSelection("voxtral-mini-4b-realtime-crisp", FinalStreaming); err == nil {
		t.Fatal("ValidateFinalSelection(voxtral-mini-4b-realtime-crisp, streaming) = nil, want error")
	}
	if err := ValidateFinalSelection("voxtral-mini-4b-realtime-crisp", FinalSegments); err != nil {
		t.Fatalf("ValidateFinalSelection(voxtral-mini-4b-realtime-crisp, segments) = %v, want nil", err)
	}
}
