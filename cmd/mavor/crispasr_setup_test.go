package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/mavor/internal/config"
	"github.com/mschulkind-oss/mavor/internal/speech"
)

func buildTestTarGz(t *testing.T, topDir string, files map[string]struct {
	content string
	mode    int64
}) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)

	for name, f := range files {
		hdr := &tar.Header{
			Name:     topDir + "/" + name,
			Mode:     f.mode,
			Size:     int64(len(f.content)),
			Typeflag: tar.TypeReg,
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatalf("tar header %s: %v", name, err)
		}
		if _, err := tw.Write([]byte(f.content)); err != nil {
			t.Fatalf("tar write %s: %v", name, err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatalf("tar close: %v", err)
	}
	if err := gz.Close(); err != nil {
		t.Fatalf("gzip close: %v", err)
	}
	return buf.Bytes()
}

func TestCrispASRTargets(t *testing.T) {
	amd64, err := crispASRTargets("linux", "amd64")
	if err != nil {
		t.Fatalf("linux/amd64 error = %v", err)
	}
	if len(amd64) != 2 || amd64[0] != "crispasr-linux-x86_64-vulkan.tar.gz" || amd64[1] != "crispasr-linux-x86_64.tar.gz" {
		t.Errorf("linux/amd64 targets = %v", amd64)
	}

	arm64, err := crispASRTargets("linux", "arm64")
	if err != nil {
		t.Fatalf("linux/arm64 error = %v", err)
	}
	if len(arm64) != 1 || arm64[0] != "crispasr-linux-arm64.tar.gz" {
		t.Errorf("linux/arm64 targets = %v", arm64)
	}

	for _, tc := range []struct{ goos, goarch string }{
		{"darwin", "arm64"},
		{"darwin", "amd64"},
		{"windows", "amd64"},
		{"linux", "386"},
	} {
		_, err := crispASRTargets(tc.goos, tc.goarch)
		if err == nil {
			t.Errorf("crispASRTargets(%s, %s) succeeded, want error", tc.goos, tc.goarch)
			continue
		}
		msg := err.Error()
		if !strings.Contains(msg, tc.goos+"/"+tc.goarch) || !strings.Contains(msg, "not supported") {
			t.Errorf("crispASRTargets(%s, %s) error = %q, want platform and unsupported message", tc.goos, tc.goarch, msg)
		}
	}
}

func TestNeedsCrispASR(t *testing.T) {
	cfg := config.Default()
	cfg.Model = "whisper-base.en"
	if needsCrispASR(cfg) {
		t.Errorf("whisper-base.en should not need crispasr")
	}

	cfg.Model = "cohere-transcribe-2.0-nano"
	if !needsCrispASR(cfg) {
		t.Errorf("cohere-transcribe-2.0-nano should need crispasr")
	}

	cfg.Advanced.Server = "http://127.0.0.1:8080"
	if needsCrispASR(cfg) {
		t.Errorf("remote advanced.server should not need local crispasr")
	}

	cfg = config.Default()
	cfg.Model = "whisper-base.en"
	cfg.Preview.Source = "nemotron-3.5-asr-streaming"
	if !needsCrispASR(cfg) {
		t.Errorf("crisp preview.source should need crispasr")
	}
}

func TestCrispInstaller_EnsureAndIdempotency(t *testing.T) {
	vulkanTar := buildTestTarGz(t, "crispasr-linux-x86_64-vulkan", map[string]struct {
		content string
		mode    int64
	}{
		"crispasr":     {content: "#!/bin/sh\necho crispasr v0.8.57\n", mode: 0o755},
		"libc2pa_c.so": {content: "so-bytes", mode: 0o644},
	})

	var downloads int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		downloads++
		if r.URL.Path != "/crispasr-linux-x86_64-vulkan.tar.gz" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write(vulkanTar)
	}))
	defer srv.Close()

	home := t.TempDir()
	t.Setenv("PATH", t.TempDir())
	t.Setenv("HOME", home)
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, ".local", "share"))

	inst := &crispInstaller{
		goos:        "linux",
		goarch:      "amd64",
		baseURL:     srv.URL,
		installDir:  crispASRInstallDir(),
		symlinkPath: crispASRSymlinkPath(),
		resolve:     speech.ResolveCrispBinary,
		verify:      verifyCrispBinary,
		download:    downloadAndExtractTarGz,
	}

	cfg := config.Default()
	cfg.Model = "cohere-transcribe-2.0-nano"

	// First run installs crispasr and creates the symlink.
	installed, err := inst.ensure(cfg, false)
	if err != nil {
		t.Fatalf("first ensure() error = %v", err)
	}
	if !installed {
		t.Fatalf("first ensure() installed = false, want true")
	}
	if downloads != 1 {
		t.Fatalf("downloads = %d, want 1", downloads)
	}
	if _, err := os.Stat(filepath.Join(inst.installDir, "libc2pa_c.so")); err != nil {
		t.Errorf("shared library not installed beside crispasr: %v", err)
	}
	resolved, err := speech.ResolveCrispBinary()
	if err != nil {
		t.Fatalf("ResolveCrispBinary() after install error = %v", err)
	}
	if resolved != inst.symlinkPath {
		t.Errorf("ResolveCrispBinary() = %q, want %q", resolved, inst.symlinkPath)
	}

	// Second run is idempotent: downloads nothing.
	installed, err = inst.ensure(cfg, false)
	if err != nil {
		t.Fatalf("second ensure() error = %v", err)
	}
	if installed {
		t.Errorf("second ensure() installed = true, want false (idempotent)")
	}
	if downloads != 1 {
		t.Errorf("second ensure() triggered download (count=%d), want 1", downloads)
	}

	// Force run re-downloads.
	installed, err = inst.ensure(cfg, true)
	if err != nil {
		t.Fatalf("force ensure() error = %v", err)
	}
	if !installed || downloads != 2 {
		t.Errorf("force ensure() installed=%v downloads=%d, want true, 2", installed, downloads)
	}
}

func TestCrispInstaller_VulkanFallbackToCPU(t *testing.T) {
	vulkanTar := buildTestTarGz(t, "crispasr-linux-x86_64-vulkan", map[string]struct {
		content string
		mode    int64
	}{
		"crispasr": {content: "#!/bin/sh\necho 'error while loading shared libraries: libvulkan.so.1' >&2\nexit 127\n", mode: 0o755},
	})
	cpuTar := buildTestTarGz(t, "crispasr-linux-x86_64", map[string]struct {
		content string
		mode    int64
	}{
		"crispasr": {content: "#!/bin/sh\necho crispasr cpu\n", mode: 0o755},
	})

	var requested []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requested = append(requested, r.URL.Path)
		switch r.URL.Path {
		case "/crispasr-linux-x86_64-vulkan.tar.gz":
			_, _ = w.Write(vulkanTar)
		case "/crispasr-linux-x86_64.tar.gz":
			_, _ = w.Write(cpuTar)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	home := t.TempDir()
	t.Setenv("PATH", t.TempDir())
	t.Setenv("HOME", home)
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, ".local", "share"))

	inst := &crispInstaller{
		goos:        "linux",
		goarch:      "amd64",
		baseURL:     srv.URL,
		installDir:  crispASRInstallDir(),
		symlinkPath: crispASRSymlinkPath(),
		resolve:     speech.ResolveCrispBinary,
		verify:      verifyCrispBinary,
		download:    downloadAndExtractTarGz,
	}

	cfg := config.Default()
	cfg.Model = "cohere-transcribe-2.0-nano"

	installed, err := inst.ensure(cfg, false)
	if err != nil {
		t.Fatalf("ensure() with CPU fallback error = %v", err)
	}
	if !installed {
		t.Fatalf("ensure() installed = false, want true")
	}
	if len(requested) != 2 || requested[0] != "/crispasr-linux-x86_64-vulkan.tar.gz" || requested[1] != "/crispasr-linux-x86_64.tar.gz" {
		t.Errorf("requested = %v, want vulkan then cpu fallback", requested)
	}
}

func TestCrispInstaller_FailureDiagnostics(t *testing.T) {
	cfg := config.Default()
	cfg.Model = "cohere-transcribe-2.0-nano"

	t.Run("unsupported platform gives clear error", func(t *testing.T) {
		inst := &crispInstaller{
			goos:       "darwin",
			goarch:     "arm64",
			installDir: t.TempDir(),
			resolve:    func() (string, error) { return "", errors.New("missing") },
		}
		_, err := inst.ensure(cfg, false)
		if err == nil {
			t.Fatal("expected error for darwin/arm64")
		}
		if !strings.Contains(err.Error(), "darwin/arm64") || !strings.Contains(err.Error(), "not supported") {
			t.Errorf("err = %q, want clear unsupported platform message", err.Error())
		}
	})

	t.Run("failed download and verify reports actionable error", func(t *testing.T) {
		srv := httptest.NewServer(http.NotFoundHandler())
		defer srv.Close()

		inst := &crispInstaller{
			goos:       "linux",
			goarch:     "amd64",
			baseURL:    srv.URL,
			installDir: filepath.Join(t.TempDir(), "crispasr"),
			resolve:    func() (string, error) { return "", errors.New("missing") },
			verify:     verifyCrispBinary,
			download:   downloadAndExtractTarGz,
		}
		_, err := inst.ensure(cfg, false)
		if err == nil {
			t.Fatal("expected error on 404")
		}
		if !strings.Contains(err.Error(), "HTTP 404") || !strings.Contains(err.Error(), "CrispStrobe/CrispASR/releases") {
			t.Errorf("err = %q, want HTTP 404 and releases link", err.Error())
		}
	})
}

func TestCheckRuntime_CrispResolution(t *testing.T) {
	home := t.TempDir()
	cfgHome := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", cfgHome)
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, ".local", "share"))
	t.Setenv("PATH", t.TempDir())

	if err := os.MkdirAll(filepath.Dir(config.Path()), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(config.Path(), []byte("model = \"cohere-transcribe-2.0-nano\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	ok, msg := checkRuntime()
	if ok {
		t.Fatalf("checkRuntime() = true (%q), want false when crispasr is missing", msg)
	}
	if !strings.Contains(msg, "mavor setup") || !strings.Contains(msg, "mavor doctor --fix") {
		t.Errorf("checkRuntime() msg = %q, want fix instructions naming mavor setup and mavor doctor --fix", msg)
	}

	localBin := filepath.Join(home, ".local", "bin", "crispasr")
	if err := os.MkdirAll(filepath.Dir(localBin), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(localBin, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	ok, msg = checkRuntime()
	if !ok {
		t.Errorf("checkRuntime() = false (%q), want true when ~/.local/bin/crispasr exists", msg)
	}
}
