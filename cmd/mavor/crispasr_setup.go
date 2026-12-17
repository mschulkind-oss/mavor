package main

import (
	"archive/tar"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/mschulkind-oss/mavor/internal/config"
	"github.com/mschulkind-oss/mavor/internal/models"
	"github.com/mschulkind-oss/mavor/internal/speech"
)

const (
	crispASRVersion        = "v0.8.57"
	crispASRReleaseBaseURL = "https://github.com/CrispStrobe/CrispASR/releases/download/" + crispASRVersion
)

// crispASRTargets returns the ordered list of CrispASR release archive names
// to try for the given OS and architecture. On linux/amd64, the Vulkan build
// (which also includes the CPU backend) is tried first, with the CPU-only
// archive as a fallback when libvulkan.so.1 is unavailable.
func crispASRTargets(goos, goarch string) ([]string, error) {
	if goos == "linux" {
		switch goarch {
		case "amd64":
			return []string{
				"crispasr-linux-x86_64-vulkan.tar.gz",
				"crispasr-linux-x86_64.tar.gz",
			}, nil
		case "arm64":
			return []string{"crispasr-linux-arm64.tar.gz"}, nil
		}
	}
	return nil, fmt.Errorf(
		"crispasr prebuilt releases are not supported on %s/%s (supported: linux/amd64, linux/arm64) — "+
			"build from source or download from https://github.com/CrispStrobe/CrispASR/releases",
		goos, goarch,
	)
}

func needsCrispASR(cfg config.Config) bool {
	if cfg.Advanced.Server != "" {
		return false
	}
	for _, name := range configuredModels(cfg) {
		if models.RuntimeFor(name) == models.RuntimeCrisp {
			return true
		}
	}
	return false
}

func crispASRInstallDir() string {
	return filepath.Join(config.XDGDataHome(), "mavor", "crispasr")
}

func crispASRSymlinkPath() string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return ""
	}
	return filepath.Join(home, ".local", "bin", "crispasr")
}

type crispInstaller struct {
	goos        string
	goarch      string
	baseURL     string
	installDir  string
	symlinkPath string
	resolve     func() (string, error)
	verify      func(binPath string) error
	download    func(url, destDir string) error
}

func defaultCrispInstaller() *crispInstaller {
	return &crispInstaller{
		goos:        runtime.GOOS,
		goarch:      runtime.GOARCH,
		baseURL:     crispASRReleaseBaseURL,
		installDir:  crispASRInstallDir(),
		symlinkPath: crispASRSymlinkPath(),
		resolve:     speech.ResolveCrispBinary,
		verify:      verifyCrispBinary,
		download:    downloadAndExtractTarGz,
	}
}

func ensureCrispASR(cfg config.Config, force bool) (bool, error) {
	return defaultCrispInstaller().ensure(cfg, force)
}

func (c *crispInstaller) ensure(cfg config.Config, force bool) (bool, error) {
	if !needsCrispASR(cfg) {
		return false, nil
	}

	if !force {
		if path, err := c.resolve(); err == nil {
			fmt.Printf("✅ crispasr is already installed (%s)\n", path)
			return false, nil
		}
	}

	assets, err := crispASRTargets(c.goos, c.goarch)
	if err != nil {
		return false, err
	}

	parentDir := filepath.Dir(c.installDir)
	if err := os.MkdirAll(parentDir, 0o755); err != nil {
		return false, fmt.Errorf("create crispasr parent dir %s: %w", parentDir, err)
	}

	var lastErr error
	for _, asset := range assets {
		tmpDir, err := os.MkdirTemp(parentDir, "crispasr-tmp-*")
		if err != nil {
			return false, fmt.Errorf("create temp dir in %s: %w", parentDir, err)
		}

		url := strings.TrimRight(c.baseURL, "/") + "/" + asset
		fmt.Printf("📥 Downloading crispasr (%s) from %s...\n", asset, url)
		if err := c.download(url, tmpDir); err != nil {
			lastErr = fmt.Errorf("download %s: %w", asset, err)
			_ = os.RemoveAll(tmpDir)
			continue
		}

		binPath := filepath.Join(tmpDir, "crispasr")
		info, err := os.Stat(binPath)
		if err != nil || info.IsDir() {
			lastErr = fmt.Errorf("archive %s did not contain a crispasr binary", asset)
			_ = os.RemoveAll(tmpDir)
			continue
		}
		if err := os.Chmod(binPath, 0o755); err != nil {
			lastErr = fmt.Errorf("chmod %s: %w", binPath, err)
			_ = os.RemoveAll(tmpDir)
			continue
		}

		if err := c.verify(binPath); err != nil {
			lastErr = err
			_ = os.RemoveAll(tmpDir)
			continue
		}

		if err := replaceDir(tmpDir, c.installDir); err != nil {
			_ = os.RemoveAll(tmpDir)
			return false, err
		}

		installedBin := filepath.Join(c.installDir, "crispasr")
		linkDest := installedBin
		if c.symlinkPath != "" {
			if err := linkCrispBinary(installedBin, c.symlinkPath); err != nil {
				_ = os.RemoveAll(c.installDir)
				return false, err
			}
			linkDest = c.symlinkPath
		}

		fmt.Printf("✅ Installed crispasr (%s) to %s\n", crispASRVersion, linkDest)
		return true, nil
	}

	return false, fmt.Errorf(
		"install crispasr (%s/%s): %w — build from source with 'just install-crispasr' or install from https://github.com/CrispStrobe/CrispASR/releases",
		c.goos, c.goarch, lastErr,
	)
}

func replaceDir(srcDir, destDir string) error {
	if err := os.RemoveAll(destDir); err != nil {
		return fmt.Errorf("remove existing %s: %w", destDir, err)
	}
	if err := os.Rename(srcDir, destDir); err != nil {
		return fmt.Errorf("move %s to %s: %w", srcDir, destDir, err)
	}
	return nil
}

func linkCrispBinary(target, symlinkPath string) error {
	if err := os.MkdirAll(filepath.Dir(symlinkPath), 0o755); err != nil {
		return fmt.Errorf("create bin dir %s: %w", filepath.Dir(symlinkPath), err)
	}
	if err := os.Remove(symlinkPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("replace %s: %w", symlinkPath, err)
	}
	if err := os.Symlink(target, symlinkPath); err != nil {
		return fmt.Errorf("symlink %s -> %s: %w", symlinkPath, target, err)
	}
	return nil
}

func verifyCrispBinary(binPath string) error {
	out, err := exec.Command(binPath, "--version").CombinedOutput()
	if err != nil {
		detail := strings.TrimSpace(string(out))
		if detail != "" {
			return fmt.Errorf("crispasr --version failed: %w (%s)", err, detail)
		}
		return fmt.Errorf("crispasr --version failed: %w", err)
	}
	return nil
}

func downloadAndExtractTarGz(url, destDir string) error {
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "mavor/1.0")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("HTTP %s", resp.Status)
	}

	prog := newProgressReader(resp.Body, resp.ContentLength, "downloading crispasr")
	defer prog.Close()

	gz, err := gzip.NewReader(prog)
	if err != nil {
		return fmt.Errorf("gzip reader: %w", err)
	}
	defer gz.Close()

	tr := tar.NewReader(gz)
	count := 0
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fmt.Errorf("read tar entry: %w", err)
		}

		cleanPath := filepath.Clean(hdr.Name)
		if cleanPath == "." || cleanPath == "/" {
			continue
		}
		parts := strings.Split(filepath.ToSlash(cleanPath), "/")
		var relPath string
		if len(parts) > 1 {
			relPath = filepath.Join(parts[1:]...)
		} else {
			relPath = parts[0]
		}
		if relPath == "" || relPath == "." {
			continue
		}
		if filepath.IsAbs(relPath) || strings.HasPrefix(relPath, ".."+string(filepath.Separator)) || relPath == ".." {
			return fmt.Errorf("unsafe tar path: %q", hdr.Name)
		}

		target := filepath.Join(destDir, relPath)
		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, 0o755); err != nil {
				return fmt.Errorf("create dir %s: %w", target, err)
			}
		case tar.TypeReg:
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return fmt.Errorf("create dir %s: %w", filepath.Dir(target), err)
			}
			mode := os.FileMode(hdr.Mode) & 0o777
			if mode == 0 {
				mode = 0o644
			}
			f, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
			if err != nil {
				return fmt.Errorf("create %s: %w", target, err)
			}
			if _, err := io.Copy(f, tr); err != nil {
				f.Close()
				return fmt.Errorf("extract %s: %w", target, err)
			}
			if err := f.Close(); err != nil {
				return fmt.Errorf("close %s: %w", target, err)
			}
			count++
		}
	}
	if count == 0 {
		return fmt.Errorf("archive contained no regular files")
	}
	return nil
}
