package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/mschulkind-oss/mavor/internal/config"
)

func TestNeedsWhisperCpp(t *testing.T) {
	tests := []struct {
		name string
		cfg  config.Config
		want bool
	}{
		{
			name: "whisper main model",
			cfg:  config.Config{Model: "whisper-base.en"},
			want: true,
		},
		{
			name: "remote server bypasses local build",
			cfg: config.Config{
				Model:    "whisper-base.en",
				Advanced: config.Advanced{Server: "http://127.0.0.1:8080"},
			},
			want: false,
		},
		{
			name: "crisp model does not need whisper.cpp",
			cfg:  config.Config{Model: "cohere-transcribe-2.0-nano"},
			want: false,
		},
		{
			name: "whisper preview companion triggers whisper.cpp",
			cfg: config.Config{
				Model: "cohere-transcribe-2.0-nano",
				Preview: config.Preview{
					Enabled: true,
					Source:  "whisper-tiny.en",
				},
			},
			want: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := needsWhisperCpp(tc.cfg); got != tc.want {
				t.Errorf("needsWhisperCpp() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestWhisperVulkanBuildPrereqs(t *testing.T) {
	for _, distro := range []string{"arch", "ubuntu", "debian", "fedora"} {
		pkgs := whisperVulkanBuildPrereqs(distro)
		if len(pkgs) == 0 {
			t.Errorf("whisperVulkanBuildPrereqs(%q) returned empty slice", distro)
		}
	}
	if pkgs := whisperVulkanBuildPrereqs("unknown"); pkgs != nil {
		t.Errorf("whisperVulkanBuildPrereqs(unknown) = %v, want nil", pkgs)
	}
}

func TestWhisperCMakeArgs(t *testing.T) {
	args := whisperCMakeArgs("/tmp/src", "/tmp/build", true, "")
	want := []string{
		"-S", "/tmp/src",
		"-B", "/tmp/build",
		"-G", "Ninja",
		"-DCMAKE_BUILD_TYPE=Release",
		"-DBUILD_SHARED_LIBS=OFF",
		"-DGGML_VULKAN=ON",
		"-DWHISPER_BUILD_TESTS=OFF",
		"-DWHISPER_BUILD_EXAMPLES=ON",
	}
	if !reflect.DeepEqual(args, want) {
		t.Errorf("whisperCMakeArgs(ninja) =\n  %v\nwant:\n  %v", args, want)
	}

	noNinja := whisperCMakeArgs("/tmp/src", "/tmp/build", false, "/nix/store/abc-spirv-headers-1")
	if slices.Contains(noNinja, "Ninja") {
		t.Errorf("whisperCMakeArgs(no ninja) unexpectedly included Ninja: %v", noNinja)
	}
	if !slices.Contains(noNinja, "-DCMAKE_PREFIX_PATH=/nix/store/abc-spirv-headers-1") {
		t.Errorf("whisperCMakeArgs(spirv) missing CMAKE_PREFIX_PATH: %v", noNinja)
	}
	if !slices.Contains(noNinja, "-DCMAKE_CXX_FLAGS=-I/nix/store/abc-spirv-headers-1/include") {
		t.Errorf("whisperCMakeArgs(spirv) missing CMAKE_CXX_FLAGS: %v", noNinja)
	}
}

func TestCheckWhisperBuildPrereqs(t *testing.T) {
	allCmds := func(name string) (string, error) { return "/usr/bin/" + name, nil }
	allHeaders := func(path string) bool {
		return path == "/usr/include/vulkan/vulkan.h" || path == "/usr/include/spirv/unified1/spirv.hpp"
	}

	if missing := checkWhisperBuildPrereqs(allCmds, allHeaders, ""); len(missing) != 0 {
		t.Errorf("all present: got missing=%v, want empty", missing)
	}

	missingGlslc := checkWhisperBuildPrereqs(
		func(name string) (string, error) {
			if name == "glslc" {
				return "", exec.ErrNotFound
			}
			return "/usr/bin/" + name, nil
		},
		allHeaders,
		"",
	)
	if !slices.Contains(missingGlslc, "glslc") {
		t.Errorf("expected glslc in missing=%v", missingGlslc)
	}

	missingHeaders := checkWhisperBuildPrereqs(
		allCmds,
		func(string) bool { return false },
		"",
	)
	if len(missingHeaders) != 2 {
		t.Errorf("expected 2 missing headers, got %v", missingHeaders)
	}

	sdkHeaders := checkWhisperBuildPrereqs(
		allCmds,
		func(path string) bool {
			return path == "/opt/vulkan/include/vulkan/vulkan.h" ||
				path == "/opt/vulkan/include/spirv/unified1/spirv.h"
		},
		"/opt/vulkan",
	)
	if len(sdkHeaders) != 0 {
		t.Errorf("VULKAN_SDK fallback: got missing=%v, want empty", sdkHeaders)
	}
}

func TestWhisperInstallerEnsure(t *testing.T) {
	t.Run("skips when whisper.cpp not needed", func(t *testing.T) {
		w := &whisperInstaller{
			runCmd: func(string, ...string) error {
				t.Fatal("runCmd should not be called")
				return nil
			},
		}
		installed, err := w.ensure(config.Config{Model: "cohere-transcribe-2.0-nano"}, false)
		if err != nil || installed {
			t.Fatalf("ensure() = (%v, %v), want (false, nil)", installed, err)
		}
	})

	t.Run("preserves existing binaries when not forced", func(t *testing.T) {
		w := &whisperInstaller{
			resolve: func(name string) (string, error) { return "/usr/local/bin/" + name, nil },
			runCmd: func(string, ...string) error {
				t.Fatal("runCmd should not be called when already installed")
				return nil
			},
		}
		installed, err := w.ensure(config.Config{Model: "whisper-base.en"}, false)
		if err != nil || installed {
			t.Fatalf("ensure() = (%v, %v), want (false, nil)", installed, err)
		}
	})

	t.Run("fails fast on missing prereqs without cloning", func(t *testing.T) {
		w := &whisperInstaller{
			distro:     "ubuntu",
			resolve:    func(string) (string, error) { return "", exec.ErrNotFound },
			lookPath:   func(string) (string, error) { return "", exec.ErrNotFound },
			fileExists: func(string) bool { return false },
			runCmd: func(string, ...string) error {
				t.Fatal("runCmd should not be called when prereqs are missing")
				return nil
			},
		}
		installed, err := w.ensure(config.Config{Model: "whisper-base.en"}, false)
		if installed || err == nil {
			t.Fatalf("ensure() = (%v, %v), want (false, error)", installed, err)
		}
		if !strings.Contains(err.Error(), "glslc") || !strings.Contains(err.Error(), "sudo apt install") {
			t.Errorf("unexpected error message: %v", err)
		}
	})

	t.Run("builds pinned v1.9.2 and installs symlinks", func(t *testing.T) {
		root := t.TempDir()
		installDir := filepath.Join(root, "share", "mavor", "whisper")
		binDir := filepath.Join(root, "bin")

		var calls [][]string
		w := &whisperInstaller{
			version:     whisperCppVersion,
			repoURL:     whisperCppRepoURL,
			distro:      "ubuntu",
			installDir:  installDir,
			localBinDir: binDir,
			resolve:     func(string) (string, error) { return "", exec.ErrNotFound },
			lookPath:    func(name string) (string, error) { return "/usr/bin/" + name, nil },
			fileExists:  func(string) bool { return true },
			verify:      func(string) error { return nil },
			runCmd: func(name string, args ...string) error {
				calls = append(calls, append([]string{name}, args...))
				if name == "cmake" && len(args) >= 2 && args[0] == "--build" {
					buildBin := filepath.Join(args[1], "bin")
					if err := os.MkdirAll(buildBin, 0o755); err != nil {
						return err
					}
					for _, b := range []string{"whisper-cli", "whisper-server"} {
						if err := os.WriteFile(filepath.Join(buildBin, b), []byte("#!/bin/sh\n"), 0o755); err != nil {
							return err
						}
					}
				}
				return nil
			},
		}

		installed, err := w.ensure(config.Config{Model: "whisper-base.en"}, true)
		if err != nil {
			t.Fatalf("ensure() error = %v", err)
		}
		if !installed {
			t.Fatal("ensure() = false, want true")
		}
		if len(calls) != 3 {
			t.Fatalf("got %d commands, want 3 (git clone, cmake configure, cmake build): %v", len(calls), calls)
		}
		if !slices.Contains(calls[0], whisperCppVersion) {
			t.Errorf("git clone did not pin %s: %v", whisperCppVersion, calls[0])
		}
		if !slices.Contains(calls[1], "-DBUILD_SHARED_LIBS=OFF") || !slices.Contains(calls[1], "-DGGML_VULKAN=ON") {
			t.Errorf("cmake configure missing static Vulkan flags: %v", calls[1])
		}

		for _, b := range []string{"whisper-cli", "whisper-server"} {
			installedBin := filepath.Join(installDir, b)
			if _, err := os.Stat(installedBin); err != nil {
				t.Errorf("missing installed binary %s: %v", installedBin, err)
			}
			linkTarget, err := os.Readlink(filepath.Join(binDir, b))
			if err != nil {
				t.Errorf("missing symlink for %s: %v", b, err)
			} else if linkTarget != installedBin {
				t.Errorf("symlink %s -> %q, want %q", b, linkTarget, installedBin)
			}
		}
	})

	t.Run("verification failure aborts activation", func(t *testing.T) {
		root := t.TempDir()
		installDir := filepath.Join(root, "share", "mavor", "whisper")
		binDir := filepath.Join(root, "bin")

		w := &whisperInstaller{
			version:     whisperCppVersion,
			repoURL:     whisperCppRepoURL,
			distro:      "ubuntu",
			installDir:  installDir,
			localBinDir: binDir,
			resolve:     func(string) (string, error) { return "", exec.ErrNotFound },
			lookPath:    func(name string) (string, error) { return "/usr/bin/" + name, nil },
			fileExists:  func(string) bool { return true },
			verify:      func(string) error { return errors.New("bad binary") },
			runCmd: func(name string, args ...string) error {
				if name == "cmake" && len(args) >= 2 && args[0] == "--build" {
					buildBin := filepath.Join(args[1], "bin")
					if err := os.MkdirAll(buildBin, 0o755); err != nil {
						return err
					}
					for _, b := range []string{"whisper-cli", "whisper-server"} {
						if err := os.WriteFile(filepath.Join(buildBin, b), []byte("#!/bin/sh\n"), 0o755); err != nil {
							return err
						}
					}
				}
				return nil
			},
		}

		installed, err := w.ensure(config.Config{Model: "whisper-base.en"}, false)
		if installed || err == nil {
			t.Fatalf("ensure() = (%v, %v), want (false, error)", installed, err)
		}
		if _, statErr := os.Stat(installDir); !os.IsNotExist(statErr) {
			t.Errorf("installDir %s should not exist after verification failure", installDir)
		}
	})
}
