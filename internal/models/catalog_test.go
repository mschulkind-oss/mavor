package models

import "testing"

func TestCatalogMeasuredRTF(t *testing.T) {
	// CPU baseline RTF values from docs/reports/model-benchmarks.md
	// (whisper-cli / cpu (stock) and sherpa / cpu).
	wantMeasured := map[string]float64{
		"whisper-tiny":                        0.047,
		"whisper-tiny.en":                     0.051,
		"whisper-base":                        0.099,
		"whisper-base.en":                     0.093,
		"whisper-small":                       0.243,
		"whisper-small.en":                    0.312,
		"whisper-medium":                      0.948,
		"whisper-medium.en":                   0.679,
		"whisper-large-v3":                    1.199,
		"whisper-large-v3-turbo":              0.785,
		"whisper-distil-large-v3":             0.783,
		"fastconformer-streaming":             0.415,
		"parakeet-tdt-0.6b":                   0.275,
		"parakeet-tdt-0.6b-v2":                0.264,
		"parakeet-unified-en":                 0.316,
		"parakeet-unified-en-streaming-240ms": 5.070,
		"parakeet-ctc":                        0.111,
		"canary-1b":                           0.602,
		"canary-180m":                         0.165,
		"nemotron-streaming-en-80ms":          1.409,
		"nemotron-streaming-en-560ms":         0.395,
		"nemotron-streaming-multi-560ms":      0.313,
		"cohere-transcribe":                   0.479,
		"moonshine-tiny":                      0.069,
		"moonshine-base":                      0.096,
		"sensevoice-small":                    0.107,
		"paraformer":                          0.154,
		"zipformer-streaming":                 0.210,
		"zipformer-streaming-20m":             0.065,
		"zipformer-offline":                   0.112,
		"zipformer-ctc":                       0.073,
	}

	seen := map[string]bool{}
	for _, m := range Catalog {
		seen[m.Name] = true
		if m.MeasuredRTF < 0 {
			t.Errorf("model %q has negative MeasuredRTF %v", m.Name, m.MeasuredRTF)
		}
		want, ok := wantMeasured[m.Name]
		if !ok {
			if m.MeasuredRTF != 0 {
				t.Errorf("unbenchmarked model %q has MeasuredRTF %v, want 0", m.Name, m.MeasuredRTF)
			}
			continue
		}
		if m.MeasuredRTF != want {
			t.Errorf("model %q MeasuredRTF = %v, want %v", m.Name, m.MeasuredRTF, want)
		}
	}

	for name := range wantMeasured {
		if !seen[name] {
			t.Errorf("expected benchmarked model %q missing from Catalog", name)
		}
	}
}
