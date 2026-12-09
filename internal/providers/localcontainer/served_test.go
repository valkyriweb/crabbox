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
	cacheChownIdx := strings.Index(script, `user_uid="$(id -u "$user")"`)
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
	tmp := t.TempDir()
	homeDir := filepath.Join(tmp, "home")
	outsideDir := filepath.Join(tmp, "outside")
	pnpmCache := filepath.Join(homeDir, ".local", "share", "pnpm", "store")
	pnpmTmp := filepath.Join(pnpmCache, "v11", ".tmp")
	localBin := filepath.Join(homeDir, ".local", "bin")
	npmCache := filepath.Join(homeDir, ".npm")
	if err := os.MkdirAll(pnpmTmp, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(localBin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(localBin, "tool"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(npmCache, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(outsideDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outsideDir, "shared.txt"), []byte("keep"), 0o644); err != nil {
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

	// Extract the exact managed-home and cache-volume ownership snippets from bootstrapScript.
	managedStart := strings.Index(bootstrapScript, `if [ "${CRABBOX_MANAGED_HOME:-0}" = "1" ]; then`)
	managedEnd := strings.Index(bootstrapScript, `if [ "${CRABBOX_DOCKER_SOCKET:-0}" = "1" ] && [ -S /var/run/docker.sock ]; then`)
	cacheStart := strings.Index(bootstrapScript, `user_uid="$(id -u "$user")"`)
	cacheEnd := strings.Index(bootstrapScript, "if command -v sudo >/dev/null 2>&1; then")
	if managedStart < 0 || managedEnd <= managedStart || cacheStart < 0 || cacheEnd <= cacheStart {
		t.Fatalf("could not slice bootstrap ownership blocks: managed=%d..%d cache=%d..%d", managedStart, managedEnd, cacheStart, cacheEnd)
	}

	// Pre-populate a root-owned marker in pnpmCache (already initialized live shared volume),
	// leave npmCache without a marker (fresh/image-seeded volume needing first-use init),
	// and pre-populate a non-root marker in a third cache (goCache) to verify spoofing is ignored.
	goCache := filepath.Join(homeDir, ".cache", "go-build")
	if err := os.MkdirAll(goCache, 0o755); err != nil {
		t.Fatal(err)
	}
	pnpmMarker := filepath.Join(pnpmCache, ".crabbox-cache-owned-1000")
	goMarker := filepath.Join(goCache, ".crabbox-cache-owned-1000")
	if err := os.WriteFile(pnpmMarker, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(goMarker, nil, 0o644); err != nil {
		t.Fatal(err)
	}

	// Shim chown, id, and stat: simulate user UID 1000, pnpmMarker owned by root (0),
	// and goMarker owned by non-root (1000).
	logFile := filepath.Join(tmp, "chown.log")
	binDir := filepath.Join(tmp, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	chownShim := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> '" + logFile + "'\n"
	idShim := "#!/bin/sh\necho 1000\n"
	statShim := "#!/bin/sh\nfor a in \"$@\"; do target=\"$a\"; done\nif [ \"$target\" = '" + pnpmMarker + "' ]; then echo 0; else echo 1000; fi\n"
	for name, body := range map[string]string{"chown": chownShim, "id": idShim, "stat": statShim} {
		if err := os.WriteFile(filepath.Join(binDir, name), []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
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
		"CRABBOX_CACHE_VOLUME_PATH_2=" + goCache,
	}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("ownership harness failed: %v\n%s", err, out)
	}
	raw, err := os.ReadFile(logFile)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	joined := strings.Join(lines, "\n")
	for _, want := range []string{
		"-h crabbox " + homeDir,
		"-h crabbox " + filepath.Join(homeDir, ".local"),
		"-h crabbox " + localBin,
		"-h crabbox " + filepath.Join(localBin, "tool"),
		"-h crabbox " + filepath.Join(homeDir, ".local", "share"),
		"-h crabbox " + filepath.Join(homeDir, ".local", "share", "pnpm"),
		"-h crabbox " + filepath.Join(homeDir, ".bashrc"),
		"-h crabbox " + filepath.Join(homeDir, ".linked"),
		"-hR crabbox " + npmCache,
		"0:0 " + filepath.Join(npmCache, ".crabbox-cache-owned-1000"),
		"-hR crabbox " + goCache,
		"0:0 " + goMarker,
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing expected chown invocation %q in:\n%s", want, joined)
		}
	}
	if _, err := os.Stat(filepath.Join(npmCache, ".crabbox-cache-owned-1000")); err != nil {
		t.Fatalf("expected completion marker in initialized cache: %v", err)
	}
	for _, line := range lines {
		if strings.Contains(line, pnpmCache) {
			t.Errorf("initialized live shared cache volume must not be chowned: %q", line)
		}
		if strings.Contains(line, outsideDir) || strings.Contains(line, "shared.txt") {
			t.Errorf("symlinked directory target outside home must not be touched: %q", line)
		}
	}

	// Verify partial failure fallback: if chown -hR fails, root-only chown runs and NO completion marker is written.
	partialCache := filepath.Join(homeDir, ".cache", "partial")
	if err := os.MkdirAll(partialCache, 0o755); err != nil {
		t.Fatal(err)
	}
	partialLog := filepath.Join(tmp, "partial.log")
	failRecursiveChown := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> '" + partialLog + "'\nif [ \"$1\" = \"-hR\" ]; then exit 1; fi\n"
	if err := os.WriteFile(filepath.Join(binDir, "chown"), []byte(failRecursiveChown), 0o755); err != nil {
		t.Fatal(err)
	}
	cmd2 := exec.CommandContext(t.Context(), "/bin/sh", "-c", harness)
	cmd2.Env = []string{
		"PATH=" + binDir + ":" + os.Getenv("PATH"),
		"CRABBOX_MANAGED_HOME=1",
		"CRABBOX_CACHE_VOLUME_PATH_0=" + partialCache,
	}
	if out, err := cmd2.CombinedOutput(); err != nil {
		t.Fatalf("partial-fallback harness failed: %v\n%s", err, out)
	}
	if _, err := os.Stat(filepath.Join(partialCache, ".crabbox-cache-owned-1000")); !os.IsNotExist(err) {
		t.Fatalf("partial chown failure must not write completion marker (err=%v)", err)
	}
	partialRaw, err := os.ReadFile(partialLog)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(partialRaw), "-h crabbox "+partialCache) {
		t.Fatalf("expected root-only fallback chown on partial failure:\n%s", partialRaw)
	}
}
