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

	"github.com/openclaw/crabbox/internal/runtimeartifact"
)

func TestNativeRuntimeCachePinsVerifiedInodes(t *testing.T) {
	root := t.TempDir()
	t.Setenv("HOME", root)
	cache := filepath.Join(root, "cache")
	run := func(script string) (string, error) {
		t.Helper()
		script = strings.ReplaceAll(script, `cache="/tmp/crabbox-runtime-cache-$(id -u)"`, "cache="+shellQuote(cache))
		out, err := exec.Command("/bin/sh", "-c", script).CombinedOutput()
		return string(out), err
	}
	newRuntime := func(body string) *remoteNativeRuntime {
		t.Helper()
		nonce, err := randomHex(16)
		if err != nil {
			t.Fatal(err)
		}
		r := &remoteNativeRuntime{nonce: nonce, path: "/tmp/crabbox-runtime-" + nonce + "/crabbox"}
		t.Cleanup(func() { _ = os.RemoveAll(filepath.Dir(r.path)) })
		if body != "" {
			if err := os.Mkdir(filepath.Dir(r.path), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(filepath.Dir(r.path), ".nonce"), []byte(nonce), 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(r.path, []byte(body), 0500); err != nil {
				t.Fatal(err)
			}
			r.identity = runtimeartifact.Identity{SHA256: fmt.Sprintf("%x", sha256.Sum256([]byte(body)))}
		}
		return r
	}
	first := newRuntime("#!/bin/sh\nprintf first\n")
	if out, err := run(nativeRuntimeCachePublishScript(first)); err != nil {
		t.Fatalf("publish: %v: %s", err, out)
	}
	pin := newRuntime("")
	pin.identity = first.identity
	if out, err := run(nativeRuntimeCacheProbeScript(pin)); err != nil || out != "first" {
		t.Fatalf("hit: %v: %q", err, out)
	}
	second := newRuntime("#!/bin/sh\nprintf second\n")
	if out, err := run(nativeRuntimeCachePublishScript(second)); err != nil {
		t.Fatalf("replacement: %v: %s", err, out)
	}
	if out, err := exec.Command(pin.path).Output(); err != nil || string(out) != "first" {
		t.Fatalf("replacement changed active pin: %v: %s", err, out)
	}
	for _, invalid := range []string{"wrong digest", "partial", "symlink"} {
		t.Run(invalid, func(t *testing.T) {
			candidate := newRuntime("")
			candidate.identity = first.identity
			if invalid != "wrong digest" {
				if err := os.Remove(filepath.Join(cache, "artifact")); err != nil {
					t.Fatal(err)
				}
				var err error
				if invalid == "partial" {
					err = os.WriteFile(filepath.Join(cache, "artifact"), nil, 0500)
				} else {
					err = os.Symlink(first.path, filepath.Join(cache, "artifact"))
				}
				if err != nil {
					t.Fatal(err)
				}
			}
			if out, err := run(nativeRuntimeCacheProbeScript(candidate)); err != nil || out != "CBX-CACHE-MISS\n" {
				t.Fatalf("invalid cache executed: %v: %q", err, out)
			}
			if _, err := os.Lstat(filepath.Dir(candidate.path)); !os.IsNotExist(err) {
				t.Fatalf("invalid pin retained: %v", err)
			}
		})
	}
	if err := os.Chmod(cache, 0777); err != nil {
		t.Fatal(err)
	}
	if out, err := run(nativeRuntimeCacheProbeScript(newRuntime(""))); err == nil {
		t.Fatalf("unsafe cache directory accepted: %s", out)
	}
}

func TestNativeRuntimeCachePersistsAcrossEphemeralTmpInToolsVolume(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 not available")
	}
	root := t.TempDir()
	home := filepath.Join(root, "home")
	toolsRoot := filepath.Join(home, ".cache", "crabbox-tools")
	if err := os.MkdirAll(toolsRoot, 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)

	runWithTmpCache := func(tmpCache, script string) (string, error) {
		t.Helper()
		script = strings.ReplaceAll(script, `cache="/tmp/crabbox-runtime-cache-$(id -u)"`, "cache="+shellQuote(tmpCache))
		out, err := exec.Command("/bin/sh", "-c", script).CombinedOutput()
		return string(out), err
	}
	newRuntime := func(body string) *remoteNativeRuntime {
		t.Helper()
		nonce, err := randomHex(16)
		if err != nil {
			t.Fatal(err)
		}
		r := &remoteNativeRuntime{nonce: nonce, path: "/tmp/crabbox-runtime-" + nonce + "/crabbox"}
		t.Cleanup(func() { _ = os.RemoveAll(filepath.Dir(r.path)) })
		if body != "" {
			if err := os.Mkdir(filepath.Dir(r.path), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(filepath.Dir(r.path), ".nonce"), []byte(nonce), 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(r.path, []byte(body), 0500); err != nil {
				t.Fatal(err)
			}
			r.identity = runtimeartifact.Identity{
				SHA256: fmt.Sprintf("%x", sha256.Sum256([]byte(body))),
				Size:   int64(len(body)),
			}
		}
		return r
	}

	// Lease 1 publishes to both /tmp cache and persistent tools volume.
	lease1Cache := filepath.Join(root, "tmp-lease-1")
	first := newRuntime("#!/bin/sh\nprintf persistent-hit\n")
	if out, err := runWithTmpCache(lease1Cache, nativeRuntimeCachePublishScript(first)); err != nil {
		t.Fatalf("lease 1 publish: %v: %s", err, out)
	}
	toolsArt := filepath.Join(toolsRoot, "crabbox-runtime", first.identity.SHA256)
	if _, err := os.Stat(toolsArt); err != nil {
		t.Fatalf("expected persistent artifact at %s: %v", toolsArt, err)
	}

	// Lease 2 starts with a brand-new empty /tmp cache and hits via the persistent tools volume,
	// copying into a private inode in /tmp and repopulating /tmp cache.
	lease2Cache := filepath.Join(root, "tmp-lease-2")
	pin := newRuntime("")
	pin.identity = first.identity
	if out, err := runWithTmpCache(lease2Cache, nativeRuntimeCacheProbeScript(pin)); err != nil || out != "persistent-hit" {
		t.Fatalf("lease 2 persistent hit: %v: %q", err, out)
	}
	if _, err := os.Stat(filepath.Join(lease2Cache, "artifact")); err != nil {
		t.Fatalf("expected lease 2 /tmp cache populated after tools hit: %v", err)
	}

	// Mutating or replacing the shared tools artifact after lease 2 pinned it must not affect lease 2's private copy.
	if err := os.Chmod(toolsArt, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(toolsArt, []byte("#!/bin/sh\nprintf tampered-content\n"), 0500); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command(pin.path).Output(); err != nil || string(out) != "persistent-hit" {
		t.Fatalf("shared tools mutation affected private pin: %v: %q", err, out)
	}

	// Lease 3 probing the tampered tools artifact must miss (size or digest mismatch) and leave no pin behind.
	lease3Cache := filepath.Join(root, "tmp-lease-3")
	tampered := newRuntime("")
	tampered.identity = first.identity
	if out, err := runWithTmpCache(lease3Cache, nativeRuntimeCacheProbeScript(tampered)); err != nil || out != "CBX-CACHE-MISS\n" {
		t.Fatalf("tampered tools artifact accepted: %v: %q", err, out)
	}
	if _, err := os.Lstat(filepath.Dir(tampered.path)); !os.IsNotExist(err) {
		t.Fatalf("tampered pin retained: %v", err)
	}

	// Symlinked tools artifact must be rejected and miss cleanly.
	if err := os.Remove(toolsArt); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(first.path, toolsArt); err != nil {
		t.Fatal(err)
	}
	symlinkProbe := newRuntime("")
	symlinkProbe.identity = first.identity
	if out, err := runWithTmpCache(lease3Cache, nativeRuntimeCacheProbeScript(symlinkProbe)); err != nil || out != "CBX-CACHE-MISS\n" {
		t.Fatalf("symlinked tools artifact accepted: %v: %q", err, out)
	}

	// FIFO in shared tools cache must not block the probe and must miss cleanly.
	if err := os.Remove(toolsArt); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(toolsArt, 0600); err != nil {
		t.Fatal(err)
	}
	fifoProbe := newRuntime("")
	fifoProbe.identity = first.identity
	if out, err := runWithTmpCache(lease3Cache, nativeRuntimeCacheProbeScript(fifoProbe)); err != nil || out != "CBX-CACHE-MISS\n" {
		t.Fatalf("FIFO tools artifact accepted or blocked: %v: %q", err, out)
	}
	if _, err := os.Lstat(filepath.Dir(fifoProbe.path)); !os.IsNotExist(err) {
		t.Fatalf("FIFO pin retained: %v", err)
	}

	// World-writable tools/crabbox-runtime directory must be ignored (miss cleanly, never exec).
	if err := os.Remove(toolsArt); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(toolsArt, []byte("#!/bin/sh\nprintf persistent-hit\n"), 0500); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(toolsRoot, "crabbox-runtime"), 0777); err != nil {
		t.Fatal(err)
	}
	unsafeProbe := newRuntime("")
	unsafeProbe.identity = first.identity
	if out, err := runWithTmpCache(lease3Cache, nativeRuntimeCacheProbeScript(unsafeProbe)); err != nil || out != "CBX-CACHE-MISS\n" {
		t.Fatalf("world-writable tools cache accepted: %v: %q", err, out)
	}
}
