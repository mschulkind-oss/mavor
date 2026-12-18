package output

import (
	"strings"
	"testing"

	"github.com/mschulkind-oss/mavor/internal/config"
)

func TestRoutingCore(t *testing.T) {
	tree := []byte(`{
	  "name": "root", "focused": false,
	  "nodes": [{
	    "name": "ws1", "focused": false,
	    "floating_nodes": [{
	      "name": "", "focused": true,
	      "window_properties": {"class": "Slack", "title": "Slack | #eng"}
	    }]
	  }]
	}`)
	win, ok := FindFocusedWindow(tree)
	if !ok || win.Class != "Slack" || win.Title != "Slack | #eng" || win.AppID != "" || win.Compositor != "sway" {
		t.Fatalf("FindFocusedWindow = %+v, ok=%v", win, ok)
	}
	if !MatchGlob("*code/nvim*", "NVIM ~/Code/nvim/init.lua") || MatchGlob("kitty", "") {
		t.Fatalf("MatchGlob failed")
	}
	base := config.Default().Output
	rules := []config.OutputRule{
		{Class: "slack", Title: "*#eng*", PasteChord: "ctrl+v"},
		{Class: "slack", Mode: config.OutputModeCopyOnly},
	}
	eff, idx := ResolveEffectiveOutput(base, rules, win)
	if idx != 0 || eff.Mode != base.Mode || eff.PasteChord != "ctrl+v" {
		t.Fatalf("ResolveEffectiveOutput = %+v, idx=%d", eff, idx)
	}
}

func TestFindFocusedWindow(t *testing.T) {
	tests := []struct {
		name    string
		json    string
		want    WindowInfo
		wantOK  bool
		wantErr bool
	}{
		{
			name: "wayland app_id with name",
			json: `{
				"name": "root", "focused": false,
				"nodes": [{
					"name": "1", "focused": false,
					"nodes": [{
						"app_id": "kitty",
						"name": "nvim ~/code/mavor",
						"focused": true
					}]
				}]
			}`,
			want: WindowInfo{
				AppID:      "kitty",
				Title:      "nvim ~/code/mavor",
				Compositor: "sway",
			},
			wantOK: true,
		},
		{
			name: "xwayland window_properties class and name",
			json: `{
				"nodes": [{
					"name": "Slack | #general",
					"focused": true,
					"window_properties": {
						"class": "Slack",
						"title": "ignored fallback"
					}
				}]
			}`,
			want: WindowInfo{
				Class:      "Slack",
				Title:      "Slack | #general",
				Compositor: "sway",
			},
			wantOK: true,
		},
		{
			name: "xwayland fallback to window_properties.title when name empty",
			json: `{
				"floating_nodes": [{
					"name": "",
					"focused": true,
					"window_properties": {
						"class": "Chromium",
						"title": "New Tab"
					}
				}]
			}`,
			want: WindowInfo{
				Class:      "Chromium",
				Title:      "New Tab",
				Compositor: "sway",
			},
			wantOK: true,
		},
		{
			name: "deepest focused node wins over focused parent",
			json: `{
				"name": "root", "focused": true,
				"nodes": [{
					"name": "ws1", "focused": true,
					"nodes": [{
						"app_id": "foot",
						"name": "shell",
						"focused": true
					}]
				}]
			}`,
			want: WindowInfo{
				AppID:      "foot",
				Title:      "shell",
				Compositor: "sway",
			},
			wantOK: true,
		},
		{
			name: "deepest focused node in floating_nodes",
			json: `{
				"name": "root", "focused": true,
				"nodes": [{
					"name": "ws1", "focused": false,
					"floating_nodes": [{
						"name": "container", "focused": true,
						"nodes": [{
							"app_id": "org.pwmt.zathura",
							"name": "paper.pdf",
							"focused": true
						}]
					}]
				}]
			}`,
			want: WindowInfo{
				AppID:      "org.pwmt.zathura",
				Title:      "paper.pdf",
				Compositor: "sway",
			},
			wantOK: true,
		},
		{
			name:   "unfocused tree",
			json:   `{"name": "root", "focused": false, "nodes": [{"name": "1", "focused": false}]}`,
			wantOK: false,
		},
		{
			name:    "malformed json",
			json:    `{"nodes": [`,
			wantOK:  false,
			wantErr: true,
		},
		{
			name:    "empty input",
			json:    ``,
			wantOK:  false,
			wantErr: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := FindFocusedWindow([]byte(tc.json))
			if ok != tc.wantOK || got != tc.want {
				t.Fatalf("FindFocusedWindow() = (%+v, %v), want (%+v, %v)", got, ok, tc.want, tc.wantOK)
			}
			got2, ok2, err := findFocusedWindow([]byte(tc.json))
			if (err != nil) != tc.wantErr {
				t.Fatalf("findFocusedWindow() err = %v, wantErr = %v", err, tc.wantErr)
			}
			if ok2 != tc.wantOK || got2 != tc.want {
				t.Fatalf("findFocusedWindow() = (%+v, %v), want (%+v, %v)", got2, ok2, tc.want, tc.wantOK)
			}
		})
	}
}

func TestMatchGlob(t *testing.T) {
	tests := []struct {
		pattern string
		value   string
		want    bool
	}{
		{"", "", true},
		{"", "a", false},
		{"*", "", true},
		{"*", "anything/with/slashes", true},
		{"*code/nvim*", "NVIM ~/Code/nvim/init.lua", true},
		{"kitty", "KITTY", true},
		{"kitty", "", false},
		{"?", "", false},
		{"?", "a", true},
		{"?", "é", true},
		{"?", "ab", false},
		{"café", "CAFÉ", true},
		{"日本語*", "日本語テスト", true},
		{"a?c*e", "AbCdEf", false},
		{"a?c*f", "AbCdEf", true},
		{"foo.bar[0]+(x)", "FOO.BAR[0]+(X)", true},
		{"foo.bar", "fooxbar", false},
		{"**a**b**", "xxAyyBzz", true},
	}

	for _, tc := range tests {
		if got := MatchGlob(tc.pattern, tc.value); got != tc.want {
			t.Errorf("MatchGlob(%q, %q) = %v, want %v", tc.pattern, tc.value, got, tc.want)
		}
	}

	// Verify no catastrophic backtracking on pathological star/mismatch input.
	long := strings.Repeat("a", 200)
	pat := strings.Repeat("*a", 50) + "b"
	if MatchGlob(pat, long) {
		t.Fatalf("expected false for %q against %q", pat, long)
	}
}

func TestResolveEffectiveOutput(t *testing.T) {
	delay1 := 1
	delay5 := 5
	base := config.Output{
		Mode:             config.OutputModePasteLeaveTranscript,
		PasteChord:       config.DefaultPasteChord,
		ClipboardBackend: "wayland",
		CopyCommand:      []string{"custom-copy"},
		TypingDelayMS:    &delay1,
	}

	rules := []config.OutputRule{
		{AppID: "kitty", Title: "*nvim*", Mode: config.OutputModeCopyOnly},
		{AppID: "kitty", PasteChord: "ctrl+shift+v"},
		{Class: "Slack", PasteChord: "ctrl+v"},
		{AppID: "remmina", Mode: config.OutputModeTypeOnly, TypingDelayMS: &delay5},
	}

	t.Run("first match wins (specific before general)", func(t *testing.T) {
		eff, idx := ResolveEffectiveOutput(base, rules, WindowInfo{
			AppID: "kitty",
			Title: "nvim main.go",
		})
		if idx != 0 {
			t.Fatalf("idx = %d, want 0", idx)
		}
		if eff.Mode != config.OutputModeCopyOnly {
			t.Fatalf("Mode = %q, want %q", eff.Mode, config.OutputModeCopyOnly)
		}
		if eff.PasteChord != base.PasteChord {
			t.Fatalf("PasteChord = %q, want inherited %q", eff.PasteChord, base.PasteChord)
		}
	})

	t.Run("general rule matches when title differs", func(t *testing.T) {
		eff, idx := ResolveEffectiveOutput(base, rules, WindowInfo{
			AppID: "kitty",
			Title: "zsh",
		})
		if idx != 1 {
			t.Fatalf("idx = %d, want 1", idx)
		}
		if eff.Mode != base.Mode || eff.PasteChord != "ctrl+shift+v" {
			t.Fatalf("eff = %+v", eff)
		}
		if len(eff.CopyCommand) != 1 || eff.CopyCommand[0] != "custom-copy" {
			t.Fatalf("CopyCommand = %v, want inherited [custom-copy]", eff.CopyCommand)
		}
	})

	t.Run("typing_delay_ms override and ConfigOutput", func(t *testing.T) {
		eff, idx := ResolveEffectiveOutput(base, rules, WindowInfo{
			AppID: "remmina",
		})
		if idx != 3 {
			t.Fatalf("idx = %d, want 3", idx)
		}
		if eff.Mode != config.OutputModeTypeOnly || eff.TypingDelayMS == nil || *eff.TypingDelayMS != 5 {
			t.Fatalf("eff = %+v", eff)
		}
		co := eff.ConfigOutput()
		if co.Mode != eff.Mode || co.TypingDelayMS == nil || *co.TypingDelayMS != 5 {
			t.Fatalf("ConfigOutput = %+v", co)
		}
	})

	t.Run("empty window field does not match rule", func(t *testing.T) {
		eff, idx := ResolveEffectiveOutput(base, []config.OutputRule{
			{AppID: "*", PasteChord: "ctrl+v"},
		}, WindowInfo{Class: "Slack"})
		if idx != -1 || eff.PasteChord != base.PasteChord {
			t.Fatalf("expected no match for empty AppID, got eff=%+v idx=%d", eff, idx)
		}
	})

	t.Run("no rule matches returns -1 and base", func(t *testing.T) {
		eff, idx := ResolveEffectiveOutput(base, rules, WindowInfo{
			AppID: "foot",
			Title: "bash",
		})
		if idx != -1 || eff.Mode != base.Mode || eff.PasteChord != base.PasteChord || eff.ClipboardBackend != base.ClipboardBackend {
			t.Fatalf("eff = %+v, idx = %d", eff, idx)
		}
	})

	t.Run("empty rules returns -1 and base", func(t *testing.T) {
		eff, idx := ResolveEffectiveOutput(base, nil, WindowInfo{AppID: "kitty"})
		if idx != -1 || eff.Mode != base.Mode {
			t.Fatalf("eff = %+v, idx = %d", eff, idx)
		}
	})
}
