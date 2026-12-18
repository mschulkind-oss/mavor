package main

import (
	"github.com/spf13/cobra"

	"bufio"
	"context"
	"errors"
	"fmt"
	"github.com/mschulkind-oss/mavor/internal/overlay"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/mschulkind-oss/mavor/internal/audio"
	"github.com/mschulkind-oss/mavor/internal/config"
	"github.com/mschulkind-oss/mavor/internal/ipc"
	"github.com/mschulkind-oss/mavor/internal/models"
	"github.com/mschulkind-oss/mavor/internal/output"
	"github.com/mschulkind-oss/mavor/internal/speech"
)

type Check struct {
	Name string
	Fn   func() (ok bool, msg string)
}

func newDoctorCmd() *cobra.Command {
	var fix bool
	cmd := &cobra.Command{
		Use:   "doctor",
		Short: "run the environment diagnostic (Wayland, audio, tools, models)",
		Long: "Run the environment diagnostic.\n\n" +
			"Besides checking the environment, doctor is the second half of the config\n" +
			"file: it reports the derived facts a user cannot read off config.toml —\n" +
			"which runtime and placement the model got, the thread count and where it\n" +
			"came from, whether a GPU backend actually loaded, whether the model the\n" +
			"daemon loaded is still in VRAM rather than system RAM, and where preview\n" +
			"text will come from.",
		Args: cobra.NoArgs,
		RunE: func(_ *cobra.Command, _ []string) error {
			if fix {
				return runSetup(false)
			}
			return runDoctor()
		},
	}
	cmd.Flags().BoolVarP(&fix, "fix", "f", false, "run the setup flow to repair what the checks found")
	return cmd
}

func newSetupCmd() *cobra.Command {
	var force bool
	cmd := &cobra.Command{
		Use:     "setup",
		Aliases: []string{"install"},
		Short:   "one-shot setup (creates config, downloads the models it names)",
		Long: "Make the current config fully runnable: scaffold config.toml if it is\n" +
			"missing, install missing runtime tools, and download every model the\n" +
			"config names — the main model and the preview companion.\n\n" +
			"It is idempotent: a second run downloads nothing and exits zero, and it is\n" +
			"the right command to re-run after editing `model` or `preview.source`.",
		Args: cobra.NoArgs,
		RunE: func(_ *cobra.Command, _ []string) error {
			return runSetup(force)
		},
	}
	cmd.Flags().BoolVarP(&force, "force", "f", false, "re-scaffold the config and re-download the models")
	return cmd
}

func runDoctor() error {
	fmt.Println("mavor doctor — system and environment verification")
	fmt.Println("==================================================")

	checks := []Check{
		{"Wayland session", checkWayland},
		{"Audio capture (parec/Pulse)", checkAudio},
		{"Output dispatch", checkOutput},
	}
	if cfg, err := config.Load(""); err == nil && len(cfg.Output.Rules) > 0 {
		checks = append(checks, Check{"Active-window routing", checkOutputRouting})
	}
	checks = append(checks, []Check{
		{"Virtual typing (wtype)", checkWtype},
		{"Clipboard backend", checkClipboard},
		{"HUD presentation", checkHUD},
		{"Runtime and placement", checkRuntime},
		{"Inference threads", checkThreads},
		{"GPU acceleration", checkGPU},
		{"GPU model residency", checkResidency},
		{"Configuration file", checkConfig},
		{"Voice model availability", checkModel},
		{"Live preview source", checkPreview},
		{"Vocabulary biasing", checkVocabulary},
		{"OSC device ducking", checkOSCDucking},
		{"Daemon socket status", checkDaemon},
		{"Systemd user service", checkServiceUnit},
	}...)

	failed := 0
	for _, c := range checks {
		ok, msg := c.Fn()
		icon := "✅"
		if !ok {
			icon = "❌"
			failed++
		}
		fmt.Printf("%s %-28s %s\n", icon, c.Name+":", msg)
	}

	fmt.Println("==================================================")
	if failed > 0 {
		fmt.Printf("❌ %d check(s) failed. Fix the issues above before running mavor.\n", failed)
		fmt.Println("\n💡 Tip: Run 'mavor doctor --fix' (or 'mavor setup') to automatically configure mavor and download the default model.")
		return fmt.Errorf("%d doctor check(s) failed", failed)
	}
	fmt.Println("✅ All environment checks passed! mavor is ready.")
	return nil
}

func runSetup(force bool) error {
	fmt.Println("mavor setup — automated first-run configuration & model install")
	fmt.Println("================================================================")

	// Step 1: Configuration file
	configPath := config.Path()
	if _, err := os.Stat(configPath); os.IsNotExist(err) || force {
		fmt.Printf("⚙️  Creating configuration file at %s...\n", configPath)
		if err := runConfigInit(force); err != nil {
			return fmt.Errorf("setup config: %w", err)
		}
	} else {
		fmt.Printf("✅ Configuration file found at %s\n", configPath)
	}

	cfg, err := config.Load("")
	if err != nil {
		return fmt.Errorf("load config: %w", err)
	}

	// Step 2: System Dependencies & Upfront Batch Sudo
	missingTools := getMissingTools(cfg)
	if len(missingTools) > 0 {
		fmt.Printf("\n📦 Missing system tools detected: %s\n", strings.Join(missingTools, ", "))
		distro, _ := detectDistro()
		fmt.Printf("🔍 Detected Linux distribution: %s\n", distro)
		if err := installSystemPackages(distro, missingTools); err != nil {
			fmt.Printf("⚠️  Automatic package installation had warnings: %v\n", err)
		}
	} else {
		fmt.Println("✅ All required system runtime tools for the configured output driver are available")
	}

	if cfg.Output.CopyOnly() && cfg.Output.ClipboardBackend == "x11" {
		if ok, msg := checkX11Clipboard(); !ok {
			return fmt.Errorf("setup output: %s", msg)
		}
	}

	// Step 2b: CrispASR runtime binary (when a configured model uses CrispASR)
	if _, err := ensureCrispASR(cfg, force); err != nil {
		return fmt.Errorf("setup crispasr: %w", err)
	}

	// Step 3: Model cache directory
	if err := os.MkdirAll(cfg.Paths.Models, 0o755); err != nil {
		return fmt.Errorf("create model directory %s: %w", cfg.Paths.Models, err)
	}

	// Step 4: every model this config names — the main model AND the preview
	// companion. Which path to look at follows from the model, not from a
	// key: the catalog says which runtime owns it.
	if _, err := ensureModels(cfg, configuredModels(cfg), force, pullModel); err != nil {
		return err
	}

	// Step 5: Systemd user service installation
	if _, err := exec.LookPath("systemctl"); err == nil {
		fmt.Println("\n⚙️  Setting up systemd user service...")
		if err := runServiceInstall(false); err != nil {
			fmt.Printf("⚠️  Service setup notice: %v\n", err)
		}
	}

	fmt.Println("\n================================================================")
	fmt.Println("🎉 Setup complete! mavor is configured and ready.")
	fmt.Println("\nQuick Start:")
	fmt.Println("  1. Start the dictation daemon:")
	fmt.Println("     mavor daemon (or systemctl --user start mavor)")
	fmt.Println("\n  2. Add a keybind to your compositor config (sway shown; ~/.config/sway/config):")
	fmt.Println("     bindsym $mod+grave exec mavor toggle")
	fmt.Println("\n  3. Or test push-to-talk in another terminal:")
	fmt.Println("     mavor start    # start recording")
	fmt.Println("     mavor stop     # stop and transcribe")
	return nil
}

// configuredModels is every model this configuration names, main model first:
// the model that produces the text, plus the companion the preview will run
// alongside it if the resolution rule calls for one.
//
// It asks what the config NAMES, not what is on disk — a companion that is
// missing is the thing `mavor setup` exists to install.
func configuredModels(cfg config.Config) []string {
	out := []string{cfg.Model}
	seen := map[string]bool{cfg.Model: true}
	for _, m := range speech.PreviewModels(cfg) {
		if m == "" || seen[m] {
			continue
		}
		seen[m] = true
		out = append(out, m)
	}
	return out
}

// ensureModels downloads each named model that is not already in the cache and
// reports which ones it fetched. Skipping what is present is what makes
// `mavor setup` idempotent: run it twice and the second run downloads nothing
// and exits zero, and run it after an edit to `preview.source` and it fetches
// just the model that edit named.
//
// pull is a parameter so a test can watch what setup decides to download
// without reaching the network.
func ensureModels(cfg config.Config, names []string, force bool, pull func(string) error) ([]string, error) {
	var pulled []string
	for _, name := range names {
		path := installedModelPath(cfg, name)
		if isModelInstalled(cfg, name, path) && !force {
			fmt.Printf("✅ Model %q is already installed (%s)\n", name, path)
			continue
		}
		fmt.Printf("📥 Downloading model %q into %s...\n", name, cfg.Paths.Models)
		if err := pull(name); err != nil {
			return pulled, fmt.Errorf("setup: download model %q: %w", name, err)
		}
		pulled = append(pulled, name)
		fmt.Printf("✅ Downloaded and verified model %q\n", name)
	}
	return pulled, nil
}

// modelInstalled reports whether a model is really in the cache. A sherpa
// model unpacks into a directory, and an empty one is what a download that
// died halfway leaves behind — it is not an installed model, and `mavor
// models pull` re-fetches it.
func modelInstalled(path string) bool {
	fi, err := os.Stat(path)
	if err != nil {
		return false
	}
	if !fi.IsDir() {
		return true
	}
	entries, err := os.ReadDir(path)
	return err == nil && len(entries) > 0
}

func isModelInstalled(cfg config.Config, name, path string) bool {
	switch models.RuntimeFor(name) {
	case models.RuntimeLlama:
		_, _, err := speech.LlamaModelPaths(cfg.Paths.Models, name)
		return err == nil
	case models.RuntimeCrisp:
		_, err := speech.CrispModelPath(cfg.Paths.Models, name)
		return err == nil
	}
	return modelInstalled(path)
}

// installedModelPath is where the model named by a catalog name lands in the
// cache: a file for a whisper model, a directory for everything else.
func installedModelPath(cfg config.Config, name string) string {
	switch models.RuntimeFor(name) {
	case models.RuntimeWhisper:
		return speech.WhisperModelPath(cfg.Paths.Models, name)
	case models.RuntimeLlama:
		return speech.LlamaModelDir(cfg.Paths.Models, name)
	case models.RuntimeCrisp:
		return speech.CrispModelDir(cfg.Paths.Models, name)
	}
	dir := name
	if spec, ok := models.Lookup(name); ok && spec.TargetDir != "" {
		dir = spec.TargetDir
	}
	return filepath.Join(cfg.Paths.Models, "sherpa", dir)
}

func effectiveOutputCapabilities(o config.Output) (needsWtype, needsWlCopy, needsWlPaste, needsX11 bool) {
	checkOne := func(mode string) {
		if mode == "" {
			mode = config.DefaultOutputMode
		}
		eff := config.Output{Mode: mode, ClipboardBackend: o.ClipboardBackend}
		if eff.CopyOnly() {
			if eff.ClipboardBackend == "x11" {
				needsX11 = true
			} else {
				needsWlCopy = true
			}
			return
		}
		needsWtype = true
		needsWlCopy = true
		if eff.PasteDelivered() {
			needsWlPaste = true
		}
	}
	checkOne(o.Mode)
	for _, r := range o.Rules {
		if r.Mode != "" {
			checkOne(r.Mode)
		}
	}
	return needsWtype, needsWlCopy, needsWlPaste, needsX11
}

func getMissingTools(cfg config.Config) []string {
	var missing []string
	if _, err := exec.LookPath("parec"); err != nil {
		missing = append(missing, "parec")
	}
	needsWtype, needsWlCopy, needsWlPaste, needsX11 := effectiveOutputCapabilities(cfg.Output)
	if needsWtype {
		if _, err := exec.LookPath("wtype"); err != nil {
			missing = append(missing, "wtype")
		}
	}
	if needsX11 {
		if _, err := exec.LookPath("xclip"); err != nil {
			missing = append(missing, "xclip")
		}
	}
	if needsWlCopy {
		if _, err := exec.LookPath("wl-copy"); err != nil {
			missing = append(missing, "wl-copy")
		}
	}
	if needsWlPaste {
		if _, err := exec.LookPath("wl-paste"); err != nil {
			missing = append(missing, "wl-paste")
		}
	}
	switch models.RuntimeFor(cfg.Model) {
	case models.RuntimeWhisper:
		if _, err := exec.LookPath("whisper-cli"); err != nil {
			missing = append(missing, "whisper-cli")
		}
	case models.RuntimeLlama:
		if cfg.Advanced.Server == "" {
			if _, err := exec.LookPath("llama-server"); err != nil {
				missing = append(missing, "llama-server")
			}
		}
	}
	return missing
}

func detectDistro() (string, string) {
	f, err := os.Open("/etc/os-release")
	if err != nil {
		return "unknown", "unknown"
	}
	defer f.Close()

	var id, idLike, prettyName string
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := scanner.Text()
		if strings.HasPrefix(line, "ID=") {
			id = strings.Trim(strings.TrimPrefix(line, "ID="), `"`)
		} else if strings.HasPrefix(line, "ID_LIKE=") {
			idLike = strings.Trim(strings.TrimPrefix(line, "ID_LIKE="), `"`)
		} else if strings.HasPrefix(line, "PRETTY_NAME=") {
			prettyName = strings.Trim(strings.TrimPrefix(line, "PRETTY_NAME="), `"`)
		}
	}

	combined := strings.ToLower(id + " " + idLike + " " + prettyName)
	if strings.Contains(combined, "arch") || strings.Contains(combined, "manjaro") || strings.Contains(combined, "endeavouros") {
		return "arch", id
	}
	if strings.Contains(combined, "ubuntu") || strings.Contains(combined, "debian") || strings.Contains(combined, "pop") || strings.Contains(combined, "mint") {
		return "ubuntu", id
	}
	if strings.Contains(combined, "fedora") || strings.Contains(combined, "rhel") || strings.Contains(combined, "centos") {
		return "fedora", id
	}
	if strings.Contains(combined, "nix") {
		return "nixos", id
	}
	if prettyName != "" {
		return prettyName, id
	}
	return "linux", id
}

func installSystemPackages(distro string, missing []string) error {
	var pkgs []string
	var cmdName string
	var cmdArgs []string

	switch distro {
	case "arch":
		cmdName = "sudo"
		cmdArgs = []string{"pacman", "-S", "--needed"}
		for _, m := range missing {
			switch m {
			case "parec":
				pkgs = append(pkgs, "pipewire-pulse", "pulseaudio-utils")
			case "xclip":
				pkgs = append(pkgs, "xclip")
			case "wtype":
				pkgs = append(pkgs, "wtype")
			case "wl-copy":
				pkgs = append(pkgs, "wl-clipboard")
			case "whisper-cli":
				pkgs = append(pkgs, "whisper-cpp")
			}
		}
	case "ubuntu", "debian":
		cmdName = "sudo"
		cmdArgs = []string{"apt", "install", "-y"}
		for _, m := range missing {
			switch m {
			case "parec":
				pkgs = append(pkgs, "pipewire-pulse", "pulseaudio-utils")
			case "xclip":
				pkgs = append(pkgs, "xclip")
			case "wtype":
				pkgs = append(pkgs, "wtype")
			case "wl-copy":
				pkgs = append(pkgs, "wl-clipboard")
			case "whisper-cli":
				pkgs = append(pkgs, "build-essential", "cmake", "git")
			}
		}
	case "fedora":
		cmdName = "sudo"
		cmdArgs = []string{"dnf", "install", "-y"}
		for _, m := range missing {
			switch m {
			case "parec":
				pkgs = append(pkgs, "pipewire-pulseaudio", "pulseaudio-utils")
			case "xclip":
				pkgs = append(pkgs, "xclip")
			case "wtype":
				pkgs = append(pkgs, "wtype")
			case "wl-copy":
				pkgs = append(pkgs, "wl-clipboard")
			case "whisper-cli":
				pkgs = append(pkgs, "gcc-c++", "cmake", "git")
			}
		}
	default:
		fmt.Printf("💡 Please install missing packages manually for your distribution: %s\n", strings.Join(missing, ", "))
		return nil
	}

	// Deduplicate package list
	pkgMap := make(map[string]bool)
	var uniquePkgs []string
	for _, p := range pkgs {
		if !pkgMap[p] {
			pkgMap[p] = true
			uniquePkgs = append(uniquePkgs, p)
		}
	}

	if len(uniquePkgs) > 0 {
		fmt.Println("\n🔐 Privileged setup required to install missing system packages.")
		fmt.Printf("   Running: sudo %s %s\n\n", cmdArgs[0], strings.Join(append(cmdArgs[1:], uniquePkgs...), " "))

		cmdArgs = append(cmdArgs, uniquePkgs...)
		cmd := exec.Command(cmdName, cmdArgs...)
		cmd.Stdin = os.Stdin
		cmd.Stdout = os.Stdout
		cmd.Stderr = os.Stderr
		if err := cmd.Run(); err != nil {
			fmt.Printf("⚠️  Package installation error: %v\n", err)
		}
	}

	for _, m := range missing {
		if m == "whisper-cli" {
			if _, err := exec.LookPath("whisper-cli"); err != nil {
				buildWhisperCpp()
			}
		}
	}
	return nil
}

func buildWhisperCpp() {
	if _, err := exec.LookPath("whisper-cli"); err == nil {
		return
	}
	fmt.Println("\n⚙️  Building whisper.cpp with Vulkan GPU acceleration from source...")
	tmpDir := filepath.Join(os.TempDir(), "mavor-whisper-build")
	_ = os.RemoveAll(tmpDir)

	cloneCmd := exec.Command("git", "clone", "--depth", "1", "https://github.com/ggerganov/whisper.cpp.git", tmpDir)
	cloneCmd.Stdout = os.Stdout
	cloneCmd.Stderr = os.Stderr
	if err := cloneCmd.Run(); err != nil {
		fmt.Printf("⚠️  Failed to clone whisper.cpp: %v\n", err)
		return
	}

	cmakeCmd := exec.Command("cmake", "-B", filepath.Join(tmpDir, "build"), "-S", tmpDir, "-DGGML_VULKAN=ON")
	cmakeCmd.Stdout = os.Stdout
	cmakeCmd.Stderr = os.Stderr
	if err := cmakeCmd.Run(); err != nil {
		fmt.Printf("⚠️  CMake configure failed: %v\n", err)
		return
	}

	buildCmd := exec.Command("cmake", "--build", filepath.Join(tmpDir, "build"), "-j")
	buildCmd.Stdout = os.Stdout
	buildCmd.Stderr = os.Stderr
	if err := buildCmd.Run(); err != nil {
		fmt.Printf("⚠️  CMake build failed: %v\n", err)
		return
	}

	cliSrc := filepath.Join(tmpDir, "build", "bin", "whisper-cli")
	srvSrc := filepath.Join(tmpDir, "build", "bin", "whisper-server")

	// Copy to user local bin (~/.local/bin)
	home, _ := os.UserHomeDir()
	localBin := filepath.Join(home, ".local", "bin")
	_ = os.MkdirAll(localBin, 0o755)
	_ = exec.Command("cp", cliSrc, filepath.Join(localBin, "whisper-cli")).Run()
	_ = exec.Command("cp", srvSrc, filepath.Join(localBin, "whisper-server")).Run()

	// Also try copying to system /usr/local/bin
	installCmd := exec.Command("sudo", "cp", cliSrc, srvSrc, "/usr/local/bin/")
	installCmd.Stdout = os.Stdout
	installCmd.Stderr = os.Stderr
	if err := installCmd.Run(); err == nil {
		fmt.Println("✅ Installed whisper-cli and whisper-server to /usr/local/bin")
	} else {
		fmt.Printf("✅ Installed whisper-cli and whisper-server to %s\n", localBin)
	}
	_ = os.RemoveAll(tmpDir)
}

func checkWayland() (bool, string) {
	wd := os.Getenv("WAYLAND_DISPLAY")
	if wd != "" {
		return true, fmt.Sprintf("WAYLAND_DISPLAY=%s", wd)
	}
	// Check if any wayland socket exists in runtime dir
	rt := os.Getenv("XDG_RUNTIME_DIR")
	if rt != "" {
		matches, _ := filepath.Glob(filepath.Join(rt, "wayland-*"))
		if len(matches) > 0 {
			return true, fmt.Sprintf("socket found at %s", matches[0])
		}
	}
	return false, "No Wayland session detected ($WAYLAND_DISPLAY unset; fix: run inside a Wayland session)"
}

func checkAudio() (bool, string) {
	if _, err := exec.LookPath("parec"); err != nil {
		return false, "parec binary not found in $PATH (fix: install pulseaudio-utils / pipewire-pulse)"
	}
	// Verify pulse server is responding
	cmd := exec.Command("pactl", "info")
	if out, err := cmd.Output(); err == nil && len(out) > 0 {
		return true, "parec available, PipeWire/PulseAudio server connected"
	}
	return true, "parec available (audio server check skipped/idle)"
}

func checkWtype() (bool, string) {
	cfg, err := config.Load("")
	if err != nil {
		return false, err.Error()
	}
	needsWtype, _, _, _ := effectiveOutputCapabilities(cfg.Output)
	if !needsWtype {
		return true, "copy-only output: virtual keyboard and wtype are not required"
	}
	if p, err := exec.LookPath("wtype"); err == nil {
		return true, fmt.Sprintf("wtype installed at %s", p)
	}
	return false, "wtype not found in $PATH (fix: install wtype for virtual typing)"
}

func checkClipboard() (bool, string) {
	cfg, err := config.Load("")
	if err != nil {
		return false, err.Error()
	}
	needsWtype, needsWlCopy, needsWlPaste, needsX11 := effectiveOutputCapabilities(cfg.Output)
	if needsX11 && !needsWlCopy && !needsWlPaste && !needsWtype {
		return checkX11Clipboard()
	}
	if !needsWtype && !needsWlPaste {
		if _, err := exec.LookPath("wl-copy"); err != nil {
			return false, "copy-only mode requires wl-copy (install wl-clipboard)"
		}
		return true, "wl-copy installed; helper availability does not verify a successful clipboard transfer"
	}
	copyOk := false
	pasteOk := false
	if _, err := exec.LookPath("wl-copy"); err == nil {
		copyOk = true
	}
	if _, err := exec.LookPath("wl-paste"); err == nil {
		pasteOk = true
	}
	if needsWlPaste {
		if copyOk && pasteOk {
			return true, "wl-copy and wl-paste installed"
		}
		return false, "wl-clipboard tools missing (fix: install wl-clipboard)"
	}
	if copyOk {
		return true, "wl-copy installed"
	}
	return false, "wl-copy missing (fix: install wl-clipboard)"
}

func checkOutput() (bool, string) {
	cfg, err := config.Load("")
	if err != nil {
		return false, err.Error()
	}
	needsWtype, _, needsWlPaste, needsX11 := effectiveOutputCapabilities(cfg.Output)
	if !needsWtype && !needsWlPaste {
		if needsX11 {
			return checkX11Clipboard()
		}
		_, err := exec.LookPath("wl-copy")
		return outputVerdict(cfg, false, err == nil, false, false, "")
	}
	_, wtypeErr := exec.LookPath("wtype")
	_, copyErr := exec.LookPath("wl-copy")
	_, pasteErr := exec.LookPath("wl-paste")

	pasteOnce := false
	if copyErr == nil {
		out, _ := exec.Command("wl-copy", "--help").CombinedOutput()
		pasteOnce = checkPasteOnceSupport(string(out))
	}

	kittyBinding := detectKittyShiftInsert()
	return outputVerdict(cfg, wtypeErr == nil, copyErr == nil, pasteErr == nil, pasteOnce, kittyBinding)
}

func checkOutputRouting() (bool, string) {
	cfg, err := config.Load("")
	if err != nil {
		return false, err.Error()
	}
	win, err := output.NewSwayInspector().FocusedWindow(context.Background())
	return routingVerdict(cfg.Output, win, err)
}

func routingVerdict(cfg config.Output, win output.WindowInfo, err error) (bool, string) {
	if err := cfg.ValidateMode(); err != nil {
		return false, err.Error()
	}
	if errors.Is(err, output.ErrNoSwaySock) {
		return true, fmt.Sprintf("%d rule(s) configured; warning: SWAYSOCK is unset (routing will fall back to default [output])", len(cfg.Rules))
	}
	if err != nil {
		return true, fmt.Sprintf("%d rule(s) configured; warning: Sway IPC probe failed (%v) (routing will fall back to default [output])", len(cfg.Rules), err)
	}
	eff, idx := output.ResolveEffectiveOutput(cfg, cfg.Rules, win)
	if idx >= 0 {
		return true, fmt.Sprintf("%d rule(s) configured; focused app_id=%q class=%q matched rule[%d] (mode=%s)", len(cfg.Rules), win.AppID, win.Class, idx, eff.Mode)
	}
	return true, fmt.Sprintf("%d rule(s) configured; focused app_id=%q class=%q matched no rule (using default mode=%s)", len(cfg.Rules), win.AppID, win.Class, eff.Mode)
}

func outputVerdict(cfg config.Config, wtypeFound, copyFound, pasteFound bool, pasteOnceSupported bool, kittyBinding string) (bool, string) {
	if err := cfg.Output.ValidateMode(); err != nil {
		return false, err.Error()
	}
	needsWtype, needsWlCopy, needsWlPaste, needsX11 := effectiveOutputCapabilities(cfg.Output)
	if needsX11 && !needsWtype && !needsWlCopy && !needsWlPaste {
		return checkX11Clipboard()
	}
	if !needsWtype && !needsWlPaste {
		if !copyFound {
			return false, "copy-only mode requires wl-copy (install wl-clipboard)"
		}
		return true, "Copy-only output; paste manually. Virtual keyboard and wtype are not required. Helper availability does not verify a successful clipboard transfer."
	}
	if needsWlPaste {
		if !copyFound || !pasteFound {
			return false, "paste modes require wl-copy and wl-paste (wl-clipboard tools missing)"
		}
		if !wtypeFound {
			return false, "paste modes require wtype to synthesize paste chord (wtype not found)"
		}
		if !pasteOnceSupported {
			return false, "wl-copy does not support --paste-once (upgrade wl-clipboard)"
		}
		if cfg.Output.PasteDelivered() {
			msg := fmt.Sprintf("paste mode %s (%s, dual-buffer)", cfg.Output.Mode, cfg.Output.PasteChord)
			if kittyBinding != "" {
				msg += " — Kitty: " + kittyBinding
			}
			return true, msg
		}
		return true, fmt.Sprintf("%s default with %d routing rule(s) (paste tools verified)", cfg.Output.Mode, len(cfg.Output.Rules))
	}

	if !wtypeFound {
		return false, "virtual typing requires wtype (or compositor with zwp_virtual_keyboard_v1)"
	}
	if cfg.Output.CopyOnly() && !copyFound {
		return false, "copy-only mode requires wl-copy (install wl-clipboard)"
	}
	return true, "typing mode (in-process zwp_virtual_keyboard_v1 with wtype fallback)"
}

func checkPasteOnceSupport(helpText string) bool {
	return strings.Contains(helpText, "--paste-once") || strings.Contains(helpText, "-o")
}

func inspectKittyConfig(confContent string) string {
	scanner := bufio.NewScanner(strings.NewReader(confContent))
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) >= 3 && strings.EqualFold(fields[0], "map") && strings.EqualFold(fields[1], "shift+insert") {
			return fields[2]
		}
	}
	return "default (paste_from_selection, covered by dual-buffer)"
}

func detectKittyShiftInsert() string {
	confPath := filepath.Join(config.ConfigHome(), "kitty", "kitty.conf")
	if data, err := os.ReadFile(confPath); err == nil {
		return inspectKittyConfig(string(data))
	}
	if _, err := exec.LookPath("kitty"); err == nil {
		return "default (paste_from_selection, covered by dual-buffer)"
	}
	return ""
}

// checkRuntime reports the two derived facts a user cannot read off the
// config file: which inference runtime the model belongs to, and where that
// runtime will run. Both follow from the model name, so this is the line that
// says what `model = "..."` actually got you.
func checkRuntime() (bool, string) {
	cfg, loadErr := config.Load("")
	if loadErr != nil {
		return false, loadErr.Error()
	}
	parsed, err := models.ParseFinalMode(cfg.Advanced.FinalMode)
	if err != nil {
		return false, err.Error()
	}
	mode, err := models.ResolveFinalMode(cfg.Model, parsed)
	if err != nil {
		return false, err.Error()
	}
	sel, err := models.Select(cfg.Model, cfg.Advanced.Placement, cfg.Advanced.Server)
	if err != nil {
		return false, err.Error()
	}
	// The same downgrade the daemon applies, so this line reports the
	// placement that will actually be used rather than the derived one.
	sel = speech.AdjustForEnvironment(sel)

	msg := fmt.Sprintf("%s, %s — %s; final mode: %s", sel.Runtime, sel.Placement, sel.Reason, mode)
	for _, w := range sel.Warnings {
		msg += "; " + w
	}

	switch sel.Placement {
	case models.PlacementRemote:
		return true, msg + fmt.Sprintf(" (%s)", sel.Server)
	case models.PlacementLocalServer:
		if sel.Runtime == models.RuntimeLlama {
			if _, err := exec.LookPath("llama-server"); err != nil {
				return false, msg + " — llama-server is not in $PATH (fix: install llama.cpp / llama-cpp-vulkan, or set advanced.server)"
			}
		} else if sel.Runtime == models.RuntimeCrisp {
			if _, err := speech.ResolveCrispBinary(); err != nil {
				return false, msg + " — crispasr was not found in $PATH or ~/.local/bin (fix: run 'mavor setup' or 'mavor doctor --fix', or set advanced.server)"
			}
		} else if _, err := exec.LookPath("whisper-server"); err != nil {
			return false, msg + " — whisper-server is not in $PATH (fix: install whisper.cpp, or set advanced.placement = \"subprocess\")"
		}
	case models.PlacementSubprocess:
		if _, err := exec.LookPath("whisper-cli"); err != nil {
			return false, msg + " — whisper-cli is not in $PATH (fix: run 'mavor doctor --fix')"
		}
	}
	return true, msg
}

// checkThreads reports the inference thread count and where it came from,
// because the default is computed from this machine and a user who never set
// the key has no other way to see what it decided.
func checkThreads() (bool, string) {
	f, _ := config.LoadFile("")
	detected := config.PhysicalCores()
	logical := runtime.NumCPU()

	if f.Advanced.Threads == detected {
		return true, fmt.Sprintf("%d (this machine's physical core count; %d logical)", detected, logical)
	}
	if f.Advanced.Threads > logical {
		return true, fmt.Sprintf("%d, set by advanced.threads — above this machine's %d logical CPUs, which usually costs speed rather than buying it",
			f.Advanced.Threads, logical)
	}
	return true, fmt.Sprintf("%d, set by advanced.threads (this machine has %d physical cores, %d logical)",
		f.Advanced.Threads, detected, logical)
}

func checkConfig() (bool, string) {
	f, err := config.LoadFile("")
	if err != nil {
		return false, fmt.Sprintf("error parsing %s: %v", config.Path(), err)
	}
	if !f.Exists {
		return true, fmt.Sprintf("no config file at %s (using defaults; run 'mavor doctor --fix' to create)", f.Path)
	}

	// A file in which nothing at all is recognized is a file written against
	// the old schema. Saying "3 unknown keys" about it would bury the fact
	// that it is contributing nothing.
	if f.SchemaLooksStale() {
		return false, fmt.Sprintf(
			"%s uses the old configuration schema — none of its %d keys exist any more, so every setting in it is being ignored and mavor is running on defaults. `mavor config init --force` scaffolds the current file (%s)",
			f.Path, len(f.UnknownKeys), strings.Join(f.UnknownKeys, ", "))
	}
	if len(f.UnknownKeys) > 0 {
		msg := fmt.Sprintf("%s has %d key(s) mavor does not know, which are ignored: %s (`mavor config init --force` scaffolds the current file)",
			f.Path, len(f.UnknownKeys), strings.Join(f.UnknownKeys, ", "))
		// The output keys deleted in favor of output.mode get named
		// replacements, so the fix is stated where the problem is reported.
		for _, legacy := range []string{"output.driver", "output.clipboard", "output.restore_selection"} {
			for _, k := range f.UnknownKeys {
				if k == legacy {
					msg += fmt.Sprintf("; %s was replaced by output.mode (one of %s)", legacy, strings.Join(config.OutputModes, ", "))
				}
			}
		}
		return false, msg
	}
	return true, fmt.Sprintf("valid config (model=%s, preview=%s)", f.Model, previewDescription(f.Config))
}

// previewDescription says in a phrase what the overlay will show.
func previewDescription(cfg config.Config) string {
	if !cfg.Preview.Enabled {
		return "off"
	}
	return cfg.Preview.Source
}

func checkModel() (bool, string) {
	cfg, _ := config.Load("")
	res, err := speech.Resolve(cfg)
	if err != nil {
		return false, err.Error()
	}
	if res.ModelDir != "" {
		return true, fmt.Sprintf("%s found at %s", cfg.Model, res.ModelDir)
	}
	if res.Placement == models.PlacementRemote {
		return true, fmt.Sprintf("%s runs on the server at %s, so there is nothing to install here", cfg.Model, res.Server)
	}
	return true, fmt.Sprintf("%s found at %s", cfg.Model, res.ModelPath)
}

// checkPreview reports where the overlay's text will come from, which is a
// derived fact: `preview.source = "auto"` reads the main model's partials, or
// loads a companion, or falls back to phrase mode, depending on the catalog
// and on what is installed. A model named in the config and missing is
// reported as the failure it will be at daemon start.
//
// A companion that is merely absent is a failure here too, though the daemon
// starts anyway. Phrase mode re-transcribes with a model that hallucinates on
// short clips, so the preview a user gets is materially worse than the one
// their config asked for, and nothing at runtime says so louder than a line
// in the log. Doctor is where an install is checked, and `mavor setup` — or
// `mavor doctor --fix`, which runs it — downloads what is missing.
func checkPreview() (bool, string) {
	cfg, _ := config.Load("")
	return previewVerdict(speech.ResolvePreview(cfg))
}

// previewVerdict is checkPreview minus the config file, so the wording of
// each outcome can be tested without one.
func previewVerdict(plan speech.PreviewPlan, err error) (bool, string) {
	if err != nil {
		return false, err.Error()
	}
	msg := fmt.Sprintf("%s — %s", plan.Mode, plan.Reason)
	if plan.Companion != "" {
		msg = fmt.Sprintf("%s (%s) — %s", plan.Mode, plan.Companion, plan.Reason)
	}
	if len(plan.Missing) > 0 {
		return false, fmt.Sprintf("%s; run 'mavor setup' to download %s",
			msg, strings.Join(plan.Missing, " and "))
	}
	return true, msg
}

// checkOSCDucking reports whether the OSC device is actually reachable, and
// what it says the configured parameters are set to.
//
// It is the check this feature most needs. OSC is UDP and mavor never waits
// for an acknowledgement when it mutes, so a wrong address, a device on
// another subnet or one that is simply powered off all look exactly like a
// working setup from the daemon's side. This is the one place that asks the
// device a question and waits for the answer.
func checkOSCDucking() (bool, string) {
	cfg, _ := config.Load("")
	o := cfg.Ducking.OSC
	if !o.Enabled {
		return true, "not enabled (set ducking.osc.enabled = true to mute a networked mixer while recording)"
	}
	d, err := audio.NewOSCDucker(o.Address, o.Port, o.Paths, o.MutedValue,
		time.Duration(o.TimeoutMS)*time.Millisecond)
	if err != nil {
		return false, err.Error()
	}
	defer func() { _ = d.Close() }()

	values, missing, err := d.Probe()
	if err != nil {
		return false, fmt.Sprintf("%s: %v", d.Addr(), err)
	}
	if len(missing) == len(d.Paths()) {
		return false, fmt.Sprintf(
			"no answer from %s for %v — check the device is powered on and reachable "+
				"(`ping %s`), and that ducking.osc.port is right (10024 for an X Air, 10023 for an X32)",
			d.Addr(), d.Paths(), o.Address)
	}

	var parts []string
	for _, p := range d.Paths() {
		v, ok := values[p]
		switch {
		case !ok:
			parts = append(parts, p+" no answer")
		case v == d.MutedValue():
			parts = append(parts, fmt.Sprintf("%s = %d (muted)", p, v))
		default:
			parts = append(parts, fmt.Sprintf("%s = %d", p, v))
		}
	}
	msg := fmt.Sprintf("%s answered — %s", d.Addr(), strings.Join(parts, ", "))
	if len(missing) > 0 {
		return false, msg + fmt.Sprintf("; %v did not answer and will be left alone", missing)
	}
	return true, msg + fmt.Sprintf("; muted with %d while recording", d.MutedValue())
}

// checkResidency reports where the running daemon's main model currently lives,
// and how much of it is in each kind of memory.
//
// It is a report, not a gate. A model that has been pushed into system RAM
// still transcribes; it is slower than the configuration promised, which is
// what the overlay warns about during a dictation, and nothing in the config
// can undo an eviction. So no outcome here fails the run — the checks that
// fail are the ones with something to fix.
func checkResidency() (bool, string) {
	cfg, _ := config.Load("")
	resp, err := ipc.Send(cfg.Paths.Socket, ipc.Request{Action: "status"}, 500*time.Millisecond)
	if err != nil {
		return true, "unknown — the daemon is not running, so no model is loaded"
	}
	return residencyVerdict(resp)
}

// residencyVerdict is checkResidency minus the socket, so the wording of each
// outcome can be tested without a daemon.
//
// The footprint is printed beside the verdict because the verdict is one word
// about the weights and the numbers are about the whole allocation: a model
// whose weights still fit on the card reads "vram" while its working set sits
// in system RAM, which is slower for the same reason an eviction is. When the
// daemon reports no bytes — an older daemon, a kernel without the counters —
// the verdict is printed on its own rather than with invented zeros.
func residencyVerdict(resp ipc.Response) (bool, string) {
	footprint := residencyFootprint(resp)
	withFootprint := func(msg string) string {
		if footprint == "" {
			return msg
		}
		return msg + " — " + footprint
	}
	switch resp.Residency {
	case "vram":
		return true, withFootprint("the model the daemon loaded is resident in VRAM")
	case "gtt":
		return true, withFootprint("the model the daemon loaded is in system RAM (GTT), not VRAM — GPU acceleration is degraded, and the overlay says so while recording (close what else is using the card, or run a smaller model)")
	}
	return true, "unknown — there is no GPU-resident model to report on (no daemon, no amdgpu, or a runtime that runs in-process on the CPU)"
}

// residencyFootprint describes one residency reading in human units: device
// memory, system memory, and — when the kernel reports it — how much of the
// device memory the driver pushed out. Empty when there is nothing to say.
func residencyFootprint(resp ipc.Response) string {
	if resp.ResidencyVRAM == 0 && resp.ResidencyGTT == 0 {
		return ""
	}
	parts := []string{
		formatFileSize(int64(resp.ResidencyVRAM)) + " in device memory",
		formatFileSize(int64(resp.ResidencyGTT)) + " in system RAM",
	}
	if resp.ResidencyEvicted > 0 {
		parts = append(parts, formatFileSize(int64(resp.ResidencyEvicted))+" of it evicted")
	}
	return strings.Join(parts, ", ")
}

func checkDaemon() (bool, string) {
	cfg, _ := config.Load("")
	resp, err := ipc.Send(cfg.Paths.Socket, ipc.Request{Action: "status"}, 500*time.Millisecond)
	if err != nil {
		return false, fmt.Sprintf("daemon is not running at %s (run 'mavor daemon' or 'mavor service start')", cfg.Paths.Socket)
	}
	return daemonVerdict(resp)
}

func daemonVerdict(resp ipc.Response) (bool, string) {
	if resp.State == "failed" {
		if resp.Error != "" {
			return false, fmt.Sprintf("daemon failed to initialize: %s (run 'mavor logs' for details)", resp.Error)
		}
		return false, "daemon is in failed state (run 'mavor logs' for details)"
	}
	return true, fmt.Sprintf("daemon is active (state: %s)", resp.State)
}

func checkServiceUnit() (bool, string) {
	unitPath := getServicePath()
	unit, err := os.ReadFile(unitPath)
	if err != nil {
		return true, "systemd unit not installed (optional; run 'mavor service install' to enable)"
	}

	cmd := exec.Command("systemctl", "--user", "is-active", "mavor")
	out, _ := cmd.Output()
	status := strings.TrimSuffix(string(out), "\n")
	msg := fmt.Sprintf("systemd unit installed (%s)", status)
	if status == "active" {
		msg = fmt.Sprintf("systemd unit installed and active (%s)", status)
	}

	ok, note := execStartVerdict(string(unit), getBinaryPath(), fileExists)
	if note != "" {
		msg += "; " + note
	}
	return ok, msg
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// execStartBinary is the program an installed unit runs — the first field of
// its first ExecStart line, minus systemd's modifier prefixes. It does not
// handle quoted or escaped paths, which `mavor service install` never writes
// and which a path holding a space would need.
func execStartBinary(unit string) string {
	for line := range strings.Lines(unit) {
		value, ok := strings.CutPrefix(strings.TrimSpace(line), "ExecStart=")
		if !ok {
			continue
		}
		value = strings.TrimLeft(value, "@-+!:")
		fields := strings.Fields(value)
		if len(fields) == 0 {
			// `ExecStart=` with nothing after it. systemd reads that as
			// resetting the list, and it names no binary either way.
			continue
		}
		return fields[0]
	}
	return ""
}

// execStartVerdict reports whether the installed unit still names a working
// binary, given the path `mavor service install` would write today.
//
// The case worth the code is a unit left behind by a Homebrew upgrade. Older
// installs baked in the versioned keg path, which keeps working right up
// until `brew cleanup` removes that directory — and then the service fails at
// the next login, with nothing but 203/EXEC to say why. Doctor is where a
// user can find that out before their machine reboots.
func execStartVerdict(unit, want string, exists func(string) bool) (bool, string) {
	got := execStartBinary(unit)
	switch {
	case got == "":
		return false, "the unit file has no ExecStart line; run 'mavor service install' to rewrite it"
	case stableBinaryPath(got) != got:
		return false, fmt.Sprintf("ExecStart names the Homebrew keg %s, which 'brew cleanup' deletes; run 'mavor service install' to re-pin it to %s", got, stableBinaryPath(got))
	case !exists(got):
		return false, fmt.Sprintf("ExecStart names %s, which no longer exists; run 'mavor service install' to re-pin it", got)
	case got != want:
		return true, fmt.Sprintf("ExecStart runs %s, not this %s", got, want)
	}
	return true, ""
}

// Availability only: never reads or overwrites either selection. An auth file
// does not prove the server accepts its cookies; live transfer is a separate test.
func checkX11Clipboard() (bool, string) {
	if _, err := exec.LookPath("xclip"); err != nil {
		return false, "x11 clipboard requires xclip"
	}
	if os.Getenv("DISPLAY") == "" {
		return false, "x11 clipboard requires DISPLAY from the desktop session"
	}
	auth := os.Getenv("XAUTHORITY")
	if auth == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return false, err.Error()
		}
		auth = filepath.Join(home, ".Xauthority")
	}
	f, err := os.Open(auth)
	if err != nil {
		return false, "x11 clipboard requires readable XAUTHORITY (or ~/.Xauthority); server authorization is not verified"
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
		return false, "x11 clipboard authorization file is empty or not regular"
	}
	return true, "Copy-only x11 output (xclip/XWayland); paste manually. DISPLAY and authorization file present; this does not verify server authorization or clipboard transfer. No virtual keyboard required."
}

// Capability probing is independent of clipboard delivery or displayed pixels.
func checkHUD() (bool, string) {
	backend := overlay.SelectedBackend(os.Getenv("XDG_CURRENT_DESKTOP"))
	if backend != "x11" {
		return true, "Selected layer-shell HUD; compositor capability is checked at daemon startup"
	}
	if err := overlay.ProbeX11(); err != nil {
		return false, fmt.Sprintf("Selected GNOME XWayland HUD unavailable: %v", err)
	}
	return true, "Selected GNOME XWayland HUD: authorization, alpha, empty input region and matched monitor geometry verified; not proof of displayed pixels"
}
