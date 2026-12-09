package localcontainer

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	core "github.com/openclaw/crabbox/internal/cli"
)

type servedRecordingRunner struct{ args []string }

func TestServedHostKeyWaitsForNodeToolchain(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("container readiness script requires a POSIX shell")
	}
	for _, fixture := range []struct {
		name        string
		nodeVersion string
		npm         bool
		brokenNPM   bool
		ready       bool
	}{
		{name: "missing-node", npm: true},
		{name: "wrong-node", nodeVersion: "v22.0.0", npm: true},
		{name: "missing-npm", nodeVersion: servedNodeVersion},
		{name: "broken-npm", nodeVersion: servedNodeVersion, npm: true, brokenNPM: true},
		{name: "ready", nodeVersion: servedNodeVersion, npm: true, ready: true},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			bin := t.TempDir()
			tools := map[string]string{"cat": "printf '%s\\n' 'ssh-ed25519 AAAA fixture'"}
			if fixture.nodeVersion != "" {
				tools["node"] = "printf '%s\\n' '" + fixture.nodeVersion + "'"
			}
			if fixture.npm {
				tools["npm"] = "exit 0"
				if fixture.brokenNPM {
					tools["npm"] = "exit 1"
				}
			}
			for name, script := range tools {
				if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"+script+"\n"), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			runner := servedRuntimeFunc(func(ctx context.Context, req core.LocalCommandRequest) (core.LocalCommandResult, error) {
				if len(req.Args) < 3 || req.Args[0] != "exec" || req.Args[1] != "container" {
					t.Fatalf("unexpected command: %v", req.Args)
				}
				command := exec.CommandContext(ctx, "/bin/sh", append([]string{"-c", `exec "$@"`, "fixture"}, req.Args[2:]...)...)
				command.Env = []string{"PATH=" + bin}
				output, err := command.Output()
				return core.LocalCommandResult{Stdout: string(output)}, err
			})
			runtime := NewServedRuntime(core.Config{}, core.Runtime{Exec: runner})
			key, err := runtime.HostKey(t.Context(), ServedContainer{ID: "container"})
			if fixture.ready {
				if err != nil || key != "ssh-ed25519 AAAA fixture" {
					t.Fatalf("key=%q error=%v", key, err)
				}
			} else if err == nil || key != "" {
				t.Fatalf("toolchain is not ready: key=%q error=%v", key, err)
			}
		})
	}
}

func (r *servedRecordingRunner) Run(_ context.Context, req core.LocalCommandRequest) (core.LocalCommandResult, error) {
	r.args = append([]string(nil), req.Args...)
	return core.LocalCommandResult{Stdout: "container-id\n"}, nil
}
func TestServedCreationUsesSharedBootstrapWithoutHostMounts(t *testing.T) {
	runner := &servedRecordingRunner{}
	cfg := core.Config{LocalContainer: core.LocalContainerConfig{Runtime: "docker", Image: "example:stable", CPUs: 3, Memory: "6g", Network: "host", DockerSocket: true, Volumes: []string{"/:/host"}}, TTL: time.Hour, IdleTimeout: time.Minute}
	r := NewServedRuntime(cfg, core.Runtime{Exec: runner})
	if r.b.cfg.LocalContainer.Network != "bridge" || r.b.cfg.LocalContainer.DockerSocket || len(r.b.cfg.LocalContainer.Volumes) != 0 {
		t.Fatal("served policy inherited unsafe local-container options")
	}
	_, _, err := r.b.createContainerWithOptions(context.Background(), r.b.cfg, "name", "cbx_123456abcdef", "", "ssh-ed25519 AAAA", "", false, &ServedContainerOptions{Deadline: 123, Labels: map[string]string{"provider": "serve", "crabbox.serve": "true", "crabbox.serve.machine": "machine"}})
	if err != nil {
		t.Fatal(err)
	}
	args := strings.Join(runner.args, "\n")
	for _, expected := range []string{"CRABBOX_MANAGED_HOME=1", "--rm", "--cpu-shares\n2", "--cpus\n3", "--memory\n6g", "127.0.0.1::2222", "provider=serve", "crabbox.serve.machine=machine", servedNodeInstallScript, "umask 022", "CRABBOX_SERVE_DEADLINE=123"} {
		if !strings.Contains(args, expected) {
			t.Errorf("missing %q", expected)
		}
	}
	for _, arg := range runner.args {
		if arg == "-v" || arg == "--privileged" || arg == "host" {
			t.Errorf("unsafe argument %q", arg)
		}
	}
}

func TestServedRuntimeRejectsForeignImageBeforeExecution(t *testing.T) {
	runner := &servedRecordingRunner{}
	r := NewServedRuntime(core.Config{LocalContainer: core.LocalContainerConfig{Runtime: "docker", Image: "configured:stable"}}, core.Runtime{Exec: runner})
	r.preparedImageID = "sha256:prepared"
	_, err := r.Create(context.Background(), "cbx_123456abcdef", "ssh-ed25519 AAAA", 1, 1024, "foreign:latest", nil, ServedContainerOptions{})
	if err == nil || !strings.Contains(err.Error(), "serve_image_mismatch") {
		t.Fatal(err)
	}
	if len(runner.args) != 0 {
		t.Fatal("foreign image reached runtime", runner.args)
	}
}

// Served leases regenerate host keys per lease; ordinary local-container leases must keep the shared bootstrap unchanged.
func TestServedHostKeyPolicyStaysOutOfOrdinaryBootstrap(t *testing.T) {
	for _, served := range []string{"ssh-keygen -A", "rm -f /etc/ssh/ssh_host_*"} {
		if strings.Contains(bootstrapScript, served) {
			t.Fatalf("served host-key policy %q leaked into ordinary local-container bootstrap", served)
		}
	}
}

func TestServedBootstrapGeneratesHostKeyAfterBootstrapAndBeforeSSHD(t *testing.T) {
	runner := &servedRecordingRunner{}
	cfg := core.Config{LocalContainer: core.LocalContainerConfig{Runtime: "docker", Image: "example:stable", CPUs: 2, Memory: "4g"}}
	r := NewServedRuntime(cfg, core.Runtime{Exec: runner})
	_, _, err := r.b.createContainerWithOptions(context.Background(), r.b.cfg, "name", "cbx_123456abcdef", "", "ssh-ed25519 AAAA", "", false, &ServedContainerOptions{
		Deadline: 123,
		Labels:   map[string]string{"provider": "serve", "crabbox.serve": "true", "crabbox.serve.machine": "machine"},
	})
	if err != nil {
		t.Fatal(err)
	}
	script := runner.args[len(runner.args)-1]
	rmIdx := strings.Index(script, "rm -f /etc/ssh/ssh_host_*")
	homeChownIdx := strings.Index(script, `if [ "${CRABBOX_MANAGED_HOME:-0}" = "1" ]; then`)
	cacheChownIdx := strings.Index(script, `marker_name = f".crabbox-cache-owned-{uid}"`)
	nodeIdx := strings.Index(script, servedNodeInstallScript)
	keygenIdx := strings.Index(script, "ssh-keygen -A")
	sshdIdx := strings.Index(script, `exec /usr/sbin/sshd -D -e -p "$ssh_port"`)
	if rmIdx < 0 || homeChownIdx < 0 || cacheChownIdx < 0 || nodeIdx < 0 || keygenIdx < 0 || sshdIdx < 0 {
		t.Fatalf("missing expected bootstrap markers: rm=%d home=%d cache=%d node=%d keygen=%d sshd=%d", rmIdx, homeChownIdx, cacheChownIdx, nodeIdx, keygenIdx, sshdIdx)
	}
	if !(rmIdx < homeChownIdx && homeChownIdx < cacheChownIdx && cacheChownIdx < nodeIdx && nodeIdx < keygenIdx && keygenIdx < sshdIdx) {
		t.Fatalf("unexpected served bootstrap ordering: rm=%d home=%d cache=%d node=%d keygen=%d sshd=%d", rmIdx, homeChownIdx, cacheChownIdx, nodeIdx, keygenIdx, sshdIdx)
	}
	if strings.Contains(script, `chown -R "$user" "$home_dir"`) || strings.Contains(script, `chown -R "$user" "$cache_path"`) {
		t.Fatal("served bootstrap must not unconditionally recursively chown home_dir or shared cache volumes")
	}
}

func TestBootstrapOwnershipSkipsLiveSharedCacheVolumes(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("container bootstrap ownership script requires a POSIX shell")
	}
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 not installed")
	}
	tmp := t.TempDir()
	homeDir := filepath.Join(tmp, "home")
	outsideDir := filepath.Join(tmp, "outside")
	pnpmCache := filepath.Join(homeDir, ".local", "share", "pnpm", "store")
	pnpmTmp := filepath.Join(pnpmCache, "v11", ".tmp")
	localBin := filepath.Join(homeDir, ".local", "bin")
	npmCache := filepath.Join(homeDir, ".npm")
	nestedCache := filepath.Join(npmCache, "nested-cache")
	if err := os.MkdirAll(pnpmTmp, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(localBin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(localBin, "tool"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(nestedCache, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(outsideDir, 0o755); err != nil {
		t.Fatal(err)
	}
	victimPath := filepath.Join(outsideDir, "victim.txt")
	if err := os.WriteFile(victimPath, []byte("keep-intact"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outsideDir, filepath.Join(homeDir, ".linked")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(homeDir, ".bashrc"), []byte("# ok\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pnpmTmp, "nested-item"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Extract the exact managed-home and cache-volume ownership blocks from bootstrapScript.
	managedStart := strings.Index(bootstrapScript, `if [ "${CRABBOX_MANAGED_HOME:-0}" = "1" ]; then`)
	managedEnd := strings.Index(bootstrapScript, `if [ "${CRABBOX_DOCKER_SOCKET:-0}" = "1" ] && [ -S /var/run/docker.sock ]; then`)
	cacheStart := strings.Index(bootstrapScript, `python3 - "$(id -u "$user")" <<'PY'
import errno, fcntl, os, re, secrets, stat, sys`)
	cacheEnd := strings.Index(bootstrapScript, "if command -v sudo >/dev/null 2>&1; then")
	if managedStart < 0 || managedEnd <= managedStart || cacheStart < 0 || cacheEnd <= cacheStart {
		t.Fatalf("could not slice bootstrap ownership blocks: managed=%d..%d cache=%d..%d", managedStart, managedEnd, cacheStart, cacheEnd)
	}

	// Pre-populate a valid marker in pnpmCache (already initialized live shared volume),
	// and plant an attacker symlink at npmCache's marker pointing to victimPath outside the cache.
	uidStr := strings.TrimSpace(func() string {
		out, err := exec.Command("id", "-u").Output()
		if err != nil {
			t.Fatal(err)
		}
		return string(out)
	}())
	markerName := ".crabbox-cache-owned-" + uidStr
	if err := os.WriteFile(filepath.Join(pnpmCache, markerName), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(victimPath, filepath.Join(npmCache, markerName)); err != nil {
		t.Fatal(err)
	}

	// Shim `id` to return our current UID so real fchown/lchown/flock/O_NOFOLLOW/replace syscalls run without root.
	binDir := filepath.Join(tmp, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(binDir, "id"), []byte("#!/bin/sh\necho "+uidStr+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	harness := strings.Join([]string{
		"set -eu",
		`user="crabbox"`,
		`home_dir="` + homeDir + `"`,
		bootstrapScript[managedStart:managedEnd],
		bootstrapScript[cacheStart:cacheEnd],
	}, "\n")

	cmd := exec.CommandContext(t.Context(), "/bin/sh", "-c", harness)
	cmd.Env = []string{
		"PATH=" + binDir + ":" + os.Getenv("PATH"),
		"CRABBOX_MANAGED_HOME=1",
		"CRABBOX_CACHE_VOLUME_PATH_0=" + pnpmCache,
		"CRABBOX_CACHE_VOLUME_PATH_1=" + npmCache,
		"CRABBOX_CACHE_VOLUME_PATH_2=" + nestedCache,
	}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("ownership harness failed: %v\n%s", err, out)
	}

	// Verify attacker symlink at npmCache marker was atomically replaced with a regular file
	// and outside victimPath was NOT truncated or modified.
	npmMarkerInfo, err := os.Lstat(filepath.Join(npmCache, markerName))
	if err != nil {
		t.Fatalf("expected npm cache marker: %v", err)
	}
	if !npmMarkerInfo.Mode().IsRegular() {
		t.Fatalf("npm cache marker must be a regular file after replacing symlink, got mode %v", npmMarkerInfo.Mode())
	}
	victimBytes, err := os.ReadFile(victimPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(victimBytes) != "keep-intact" {
		t.Fatalf("outside symlink target was modified: %q", string(victimBytes))
	}
	victimInfo, err := os.Stat(victimPath)
	if err != nil {
		t.Fatal(err)
	}
	if victimInfo.Mode().Perm() != 0o600 {
		t.Fatalf("outside symlink target permissions changed: got %o want 600", victimInfo.Mode().Perm())
	}
	nestedMarkerInfo, err := os.Lstat(filepath.Join(nestedCache, markerName))
	if err != nil {
		t.Fatalf("expected nested cache marker: %v", err)
	}
	if !nestedMarkerInfo.Mode().IsRegular() {
		t.Fatalf("nested cache marker must be a regular file, got mode %v", nestedMarkerInfo.Mode())
	}
}
