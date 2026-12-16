//go:build darwin || linux

package cli

import (
	"crypto/sha256"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func TestNativeRuntimeToolsHelperSafetyPOSIX(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 not available")
	}
	root := t.TempDir()
	home := filepath.Join(root, "home")
	toolsRoot := filepath.Join(home, ".cache", "crabbox-tools")
	if err := os.MkdirAll(toolsRoot, 0755); err != nil {
		t.Fatal(err)
	}
	body := []byte("#!/bin/sh\nprintf ok\n")
	sha := fmt.Sprintf("%x", sha256.Sum256(body))
	src := filepath.Join(root, "src-crabbox")
	if err := os.WriteFile(src, body, 0500); err != nil {
		t.Fatal(err)
	}
	runHelper := func(args ...string) error {
		cmd := exec.Command("python3", append([]string{"-I", "-"}, args...)...)
		cmd.Stdin = strings.NewReader(nativeRuntimeToolsHelperPython)
		out, err := cmd.CombinedOutput()
		if err != nil {
			return fmt.Errorf("%w: %s", err, string(out))
		}
		return nil
	}

	// Publish atomically via FD-based fchmod + dir_fd replace.
	if err := runHelper("publish", home, sha, fmt.Sprintf("%d", len(body)), "nonce1", src); err != nil {
		t.Fatalf("publish: %v", err)
	}
	artPath := filepath.Join(toolsRoot, "crabbox-runtime", sha)
	info, err := os.Lstat(artPath)
	if err != nil || info.Mode().Perm() != 0500 {
		t.Fatalf("published artifact mode=%v err=%v", info, err)
	}

	// Probe copies into private dir and verifies SHA-256 + size.
	dstDir := filepath.Join(root, "dst1")
	if err := os.Mkdir(dstDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := runHelper("probe", home, sha, fmt.Sprintf("%d", len(body)), "nonce2", dstDir); err != nil {
		t.Fatalf("probe hit: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(dstDir, "crabbox"))
	if err != nil || string(got) != string(body) {
		t.Fatalf("probe output mismatch: %q %v", got, err)
	}

	// FIFO in shared tools cache must fail non-blocking without hanging.
	if err := os.Remove(artPath); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(artPath, 0600); err != nil {
		t.Fatal(err)
	}
	dstFifo := filepath.Join(root, "dst-fifo")
	if err := os.Mkdir(dstFifo, 0700); err != nil {
		t.Fatal(err)
	}
	if err := runHelper("probe", home, sha, fmt.Sprintf("%d", len(body)), "nonce3", dstFifo); err == nil {
		t.Fatal("expected FIFO probe to fail without blocking")
	}

	// Publishing 3 distinct artifacts bounds retention to 2 entries (newest + 1 previous).
	_ = os.Remove(artPath)
	for i, content := range []string{"v1", "v2", "v3"} {
		p := filepath.Join(root, fmt.Sprintf("src-%d", i))
		b := []byte("#!/bin/sh\nprintf " + content + "\n")
		if err := os.WriteFile(p, b, 0500); err != nil {
			t.Fatal(err)
		}
		h := fmt.Sprintf("%x", sha256.Sum256(b))
		if err := runHelper("publish", home, h, fmt.Sprintf("%d", len(b)), fmt.Sprintf("ret%d", i), p); err != nil {
			t.Fatalf("publish %s: %v", content, err)
		}
	}
	kept, err := os.ReadDir(filepath.Join(toolsRoot, "crabbox-runtime"))
	if err != nil {
		t.Fatal(err)
	}
	if len(kept) != 2 {
		t.Fatalf("expected retention bound of 2 artifacts, got %d", len(kept))
	}
}
