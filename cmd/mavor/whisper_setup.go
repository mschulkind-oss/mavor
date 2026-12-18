// Architecture and invariants: docs/reference/packaging-and-distribution.md
package main

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/mschulkind-oss/mavor/internal/config"
	"github.com/mschulkind-oss/mavor/internal/models"
	"github.com/mschulkind-oss/mavor/internal/speech"
)

const (
	whisperCppVersion = "v1.9.2"
	whisperCppRepoURL = "https://github.com/ggml-org/whisper.cpp.git"
)

func needsWhisperCpp(cfg config.Config) bool {
	if cfg.Advanced.Server != "" {
		return false
	}
	for _, name := range configuredModels(cfg) {
		if models.RuntimeFor(name) == models.RuntimeWhisper {
			return true
		}
	}
	return false
}

func whisperCppInstallDir() string {
	return filepath.Join(config.XDGDataHome(), "mavor", "whisper")
}

func localBinDir() string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return ""
	}
	return filepath.Join(home, ".local", "bin")
}

func whisperVulkanBuildPrereqs(distro string) []string {
	switch distro {
	case "arch":
		return []string{
			"base-devel", "cmake", "ninja", "git",
			"shaderc", "vulkan-headers", "spirv-headers", "vulkan-icd-loader",
		}
	case "ubuntu", "debian":
		return []string{
			"build-essential", "cmake", "ninja-build", "git",
			"glslc", "libvulkan-dev", "spirv-headers",
		}
	case "fedora":
		return []string{
			"gcc-c++", "cmake", "ninja-build", "git",
			"glslc", "vulkan-headers", "vulkan-loader-devel", "spirv-headers-devel",
		}
	default:
		return nil
	}
}

func whisperCMakeArgs(srcDir, buildDir string, hasNinja bool, spirvPrefix string) []string {
	args := []string{"-S", srcDir, "-B", buildDir}
	if hasNinja {
		args = append(args, "-G", "Ninja")
	}
	args = append(args,
		"-DCMAKE_BUILD_TYPE=Release",
		"-DBUILD_SHARED_LIBS=OFF",
		"-DGGML_VULKAN=ON",
		"-DWHISPER_BUILD_TESTS=OFF",
		"-DWHISPER_BUILD_EXAMPLES=ON",
	)
	if spirvPrefix != "" {
		args = append(args,
			"-DCMAKE_PREFIX_PATH="+spirvPrefix,
			"-DCMAKE_CXX_FLAGS=-I"+filepath.Join(spirvPrefix, "include"),
		)
	}
	return args
}

func checkWhisperBuildPrereqs(lookPath func(string) (string, error), fileExists func(string) bool, vulkanSDK string) []string {
	var missing []string
	for _, cmd := range []string{"git", "cmake", "glslc"} {
		if _, err := lookPath(cmd); err != nil {
			missing = append(missing, cmd)
		}
	}

	hasCXX := false
	for _, cxx := range []string{"c++", "g++", "clang++"} {
		if _, err := lookPath(cxx); err == nil {
			hasCXX = true
			break
		}
	}
	if !hasCXX {
		missing = append(missing, "c++ compiler (g++ or clang++)")
	}

	includeRoots := []string{"/usr/include", "/usr/local/include"}
	if vulkanSDK != "" {
		includeRoots = append(includeRoots, filepath.Join(vulkanSDK, "include"))
	}

	if !anyFileExists(fileExists, includeRoots, "vulkan/vulkan.h") {
		missing = append(missing, "vulkan/vulkan.h (Vulkan headers)")
	}
	if !anyFileExists(fileExists, includeRoots, "spirv/unified1/spirv.hpp", "spirv/unified1/spirv.h") {
		missing = append(missing, "spirv/unified1/spirv.hpp (SPIR-V headers)")
	}

	return missing
}

func anyFileExists(fileExists func(string) bool, roots []string, relPaths ...string) bool {
	for _, root := range roots {
		for _, rel := range relPaths {
			if fileExists(filepath.Join(root, rel)) {
				return true
			}
		}
	}
	return false
}

func defaultFileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

func detectNixSPIRVPrefix(lookPath func(string) (string, error)) string {
	if _, err := lookPath("nix-build"); err != nil {
		return ""
	}
	matches, err := filepath.Glob("/nix/store/*-spirv-headers-*")
	if err != nil {
		return ""
	}
	for _, m := range matches {
		if strings.HasSuffix(m, ".drv") {
			continue
		}
		if info, err := os.Stat(m); err == nil && info.IsDir() {
			return m
		}
	}
	return ""
}

type whisperInstaller struct {
	version     string
	repoURL     string
	distro      string
	installDir  string
	localBinDir string
	vulkanSDK   string
	spirvPrefix string
	resolve     func(name string) (string, error)
	lookPath    func(file string) (string, error)
	fileExists  func(path string) bool
	runCmd      func(name string, args ...string) error
	verify      func(binPath string) error
}

func defaultWhisperInstaller() *whisperInstaller {
	distro, _ := detectDistro()
	return &whisperInstaller{
		version:     whisperCppVersion,
		repoURL:     whisperCppRepoURL,
		distro:      distro,
		installDir:  whisperCppInstallDir(),
		localBinDir: localBinDir(),
		vulkanSDK:   os.Getenv("VULKAN_SDK"),
		spirvPrefix: detectNixSPIRVPrefix(exec.LookPath),
		resolve:     speech.ResolveWhisperBinary,
		lookPath:    exec.LookPath,
		fileExists:  defaultFileExists,
		runCmd:      runStreamingCmd,
		verify:      verifyWhisperBinary,
	}
}

func ensureWhisperCpp(cfg config.Config, force bool) (bool, error) {
	return defaultWhisperInstaller().ensure(cfg, force)
}

func (w *whisperInstaller) ensure(cfg config.Config, force bool) (bool, error) {
	if !needsWhisperCpp(cfg) {
		return false, nil
	}

	if !force {
		if cliPath, err := w.resolve("whisper-cli"); err == nil {
			if srvPath, err := w.resolve("whisper-server"); err == nil {
				fmt.Printf("✅ whisper-cli (%s) and whisper-server (%s) are already installed\n", cliPath, srvPath)
				return false, nil
			}
		}
	}

	missing := checkWhisperBuildPrereqs(w.lookPath, w.fileExists, w.vulkanSDK)
	if len(missing) > 0 {
		return false, w.missingPrereqsError(missing)
	}

	parentDir := filepath.Dir(w.installDir)
	if err := os.MkdirAll(parentDir, 0o755); err != nil {
		return false, fmt.Errorf("create whisper parent dir %s: %w", parentDir, err)
	}

	workDir, err := os.MkdirTemp(parentDir, "whisper-build-*")
	if err != nil {
		return false, fmt.Errorf("create temp build dir in %s: %w", parentDir, err)
	}
	defer os.RemoveAll(workDir)

	srcDir := filepath.Join(workDir, "src")
	buildDir := filepath.Join(workDir, "build")
	stageDir := filepath.Join(workDir, "stage")
	if err := os.MkdirAll(stageDir, 0o755); err != nil {
		return false, fmt.Errorf("create staging dir %s: %w", stageDir, err)
	}

	fmt.Printf("📥 Cloning whisper.cpp %s...\n", w.version)
	if err := w.runCmd("git", "clone", "--depth", "1", "--branch", w.version, w.repoURL, srcDir); err != nil {
		return false, fmt.Errorf("clone whisper.cpp %s: %w", w.version, err)
	}

	_, ninjaErr := w.lookPath("ninja")
	cmakeArgs := whisperCMakeArgs(srcDir, buildDir, ninjaErr == nil, w.spirvPrefix)
	fmt.Println("⚙️  Configuring whisper.cpp with Vulkan GPU acceleration...")
	if err := w.runCmd("cmake", cmakeArgs...); err != nil {
		return false, fmt.Errorf("configure whisper.cpp: %w", err)
	}

	fmt.Println("🔨 Building whisper-cli and whisper-server...")
	if err := w.runCmd("cmake", "--build", buildDir, "--target", "whisper-cli", "whisper-server", "-j"); err != nil {
		return false, fmt.Errorf("build whisper.cpp: %w", err)
	}

	bins := []string{"whisper-cli", "whisper-server"}
	for _, name := range bins {
		src := filepath.Join(buildDir, "bin", name)
		dst := filepath.Join(stageDir, name)
		if err := copyExecutable(src, dst); err != nil {
			return false, fmt.Errorf("stage %s: %w", name, err)
		}
		if err := w.verify(dst); err != nil {
			return false, fmt.Errorf("verify %s: %w", name, err)
		}
	}

	if err := replaceDir(stageDir, w.installDir); err != nil {
		return false, err
	}

	if w.localBinDir != "" {
		for _, name := range bins {
			target := filepath.Join(w.installDir, name)
			linkPath := filepath.Join(w.localBinDir, name)
			if err := linkBinary(target, linkPath); err != nil {
				return false, err
			}
		}
		fmt.Printf("✅ Installed Vulkan whisper-cli and whisper-server (%s) to %s\n", w.version, w.localBinDir)
	} else {
		fmt.Printf("✅ Installed Vulkan whisper-cli and whisper-server (%s) to %s\n", w.version, w.installDir)
	}
	return true, nil
}

func (w *whisperInstaller) missingPrereqsError(missing []string) error {
	hint := ""
	if pkgs := whisperVulkanBuildPrereqs(w.distro); len(pkgs) > 0 {
		switch w.distro {
		case "arch":
			hint = fmt.Sprintf(" — install with: sudo pacman -S --needed %s", strings.Join(pkgs, " "))
		case "ubuntu", "debian":
			hint = fmt.Sprintf(" — install with: sudo apt install -y %s", strings.Join(pkgs, " "))
		case "fedora":
			hint = fmt.Sprintf(" — install with: sudo dnf install -y %s", strings.Join(pkgs, " "))
		}
	}
	return fmt.Errorf("missing Vulkan whisper.cpp build prerequisites: %s%s", strings.Join(missing, ", "), hint)
}

func runStreamingCmd(name string, args ...string) error {
	cmd := exec.Command(name, args...)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	return cmd.Run()
}

func verifyWhisperBinary(binPath string) error {
	out, err := exec.Command(binPath, "--help").CombinedOutput()
	if err == nil {
		return nil
	}
	lower := strings.ToLower(string(out))
	if strings.Contains(lower, "usage:") {
		return nil
	}
	detail := strings.TrimSpace(string(out))
	if detail != "" {
		return fmt.Errorf("%s --help failed: %w (%s)", filepath.Base(binPath), err, detail)
	}
	return fmt.Errorf("%s --help failed: %w", filepath.Base(binPath), err)
}

func copyExecutable(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()

	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}
