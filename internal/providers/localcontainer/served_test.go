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
	cacheChownIdx := strings.Index(script, `marker_name = ".crabbox-cache-owned"`)
	nodeIdx := strings.Index(script, servedNodeInstallScript)
	keygenIdx := strings.Index(script, "ssh-keygen -A")
	sshdIdx := strings.Index(script, `exec /usr/sbin/sshd -D -e -p "$ssh_port"`)
	if rmIdx < 0 || homeChownIdx < 0 || cacheChownIdx < 0 || nodeIdx < 0 || keygenIdx < 0 || sshdIdx < 0 {
		t.Fatalf("missing expected bootstrap markers: rm=%d home=%d cache=%d node=%d keygen=%d sshd=%d", rmIdx, homeChownIdx, cacheChownIdx, nodeIdx, keygenIdx, sshdIdx)
	}
	if !(rmIdx < homeChownIdx && homeChownIdx < cacheChownIdx && cacheChownIdx < nodeIdx && nodeIdx < keygenIdx && keygenIdx < sshdIdx) {
		t.Fatalf("unexpected served bootstrap ordering: rm=%d home=%d cache=%d node=%d keygen=%d sshd=%d", rmIdx, homeChownIdx, cacheChownIdx, nodeIdx, keygenIdx, sshdIdx)
	}
	if strings.Contains(script, `chown -R "$user" "$home_dir"`) || strings.Contains(script, `chown -R "$user" "$cache_path"`) || strings.Contains(script, `chown -R "$user" /var/cache/crabbox`) {
		t.Fatal("served bootstrap must not unconditionally recursively chown home_dir, /var/cache/crabbox, or shared cache volumes")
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
	cacheRoot := filepath.Join(tmp, "var-cache-crabbox")
	varCachePnpm := filepath.Join(cacheRoot, "pnpm")
	varCacheNpm := filepath.Join(cacheRoot, "npm")
	outsideDir := filepath.Join(tmp, "outside")
	pnpmCache := filepath.Join(homeDir, ".local", "share", "pnpm", "store")
	pnpmTmp := filepath.Join(pnpmCache, "v11", ".tmp")
	localBin := filepath.Join(homeDir, ".local", "bin")
	npmCache := filepath.Join(homeDir, ".npm")
	nestedCache := filepath.Join(npmCache, "nested-cache")
	if err := os.MkdirAll(varCachePnpm, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(varCacheNpm, 0o755); err != nil {
		t.Fatal(err)
	}
	varCachePnpmFile := filepath.Join(varCachePnpm, "store-entry")
	if err := os.WriteFile(varCachePnpmFile, []byte("pnpm"), 0o644); err != nil {
		t.Fatal(err)
	}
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
	nestedFile := filepath.Join(nestedCache, "hidden.txt")
	if err := os.WriteFile(nestedFile, []byte("nested"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Extract the exact managed-home and cache-volume ownership blocks from bootstrapScript.
	managedStart := strings.Index(bootstrapScript, `if [ "${CRABBOX_MANAGED_HOME:-0}" = "1" ]; then`)
	managedEnd := strings.Index(bootstrapScript, `if [ "${CRABBOX_DOCKER_SOCKET:-0}" = "1" ] && [ -S /var/run/docker.sock ]; then`)
	cacheStart := strings.Index(bootstrapScript, `python3 - "$(id -u "$user")" /var/cache/crabbox <<'PY'
import errno, fcntl, os, re, secrets, stat, sys, time`)
	cacheEnd := strings.Index(bootstrapScript, "if command -v sudo >/dev/null 2>&1; then")
	if managedStart < 0 || managedEnd <= managedStart || cacheStart < 0 || cacheEnd <= cacheStart {
		t.Fatalf("could not slice bootstrap ownership blocks: managed=%d..%d cache=%d..%d", managedStart, managedEnd, cacheStart, cacheEnd)
	}

	// Pre-populate valid markers in pnpmCache and nestedCache (already initialized shared volumes),
	// and plant an attacker symlink at npmCache's marker pointing to victimPath outside the cache.
	uidStr := strings.TrimSpace(func() string {
		out, err := exec.Command("id", "-u").Output()
		if err != nil {
			t.Fatal(err)
		}
		return string(out)
	}())
	markerName := ".crabbox-cache-owned"
	if err := os.WriteFile(filepath.Join(pnpmCache, markerName), []byte(uidStr), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(varCachePnpm, markerName), []byte(uidStr), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(nestedCache, markerName), []byte(uidStr), 0o644); err != nil {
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

	// Instrument Python's os.fchown/os.chown/os.scandir via sitecustomize.py so tests verify exact
	// traversal and chown calls by inode even when running as root.
	pyHookDir := filepath.Join(tmp, "pyhook")
	if err := os.MkdirAll(pyHookDir, 0o755); err != nil {
		t.Fatal(err)
	}
	siteCustomize := `import fcntl, os
_log_path = os.environ.get("CRABBOX_TEST_TRACE_LOG")
_tracked = {}
for _line in os.environ.get("CRABBOX_TEST_TRACE_PATHS", "").splitlines():
    if "=" in _line:
        _label, _path = _line.split("=", 1)
        try:
            _st = os.lstat(_path)
            _tracked[(_st.st_dev, _st.st_ino)] = _label
        except OSError:
            pass
def _record(op, st):
    if not _log_path or st is None:
        return
    label = _tracked.get((st.st_dev, st.st_ino))
    if label:
        with open(_log_path, "a", encoding="utf-8") as fh:
            fh.write(f"{op}:{label}\n")
_orig_fchown = os.fchown
_orig_chown = os.chown
_orig_scandir = os.scandir
_orig_flock = fcntl.flock
def _fchown(fd, uid, gid):
    _record("fchown", os.fstat(fd))
    return _orig_fchown(fd, uid, gid)
def _chown(path, uid, gid, *, dir_fd=None, follow_symlinks=True):
    _record("chown", os.stat(path, dir_fd=dir_fd, follow_symlinks=follow_symlinks))
    return _orig_chown(path, uid, gid, dir_fd=dir_fd, follow_symlinks=follow_symlinks)
def _scandir(path="."):
    _record("scandir", os.fstat(path) if isinstance(path, int) else os.lstat(path))
    return _orig_scandir(path)
def _flock(fd, op):
    _record("flock", os.fstat(fd if isinstance(fd, int) else fd.fileno()))
    return _orig_flock(fd, op)
os.fchown = _fchown
os.chown = _chown
os.scandir = _scandir
fcntl.flock = _flock
`
	if err := os.WriteFile(filepath.Join(pyHookDir, "sitecustomize.py"), []byte(siteCustomize), 0o644); err != nil {
		t.Fatal(err)
	}

	tracePaths := strings.Join([]string{
		"cacheRoot=" + cacheRoot,
		"varCacheNpm=" + varCacheNpm,
		"varCachePnpm=" + varCachePnpm,
		"varCachePnpmFile=" + varCachePnpmFile,
		"pnpmCache=" + pnpmCache,
		"pnpmTmp=" + pnpmTmp,
		"pnpmNestedItem=" + filepath.Join(pnpmTmp, "nested-item"),
		"localBin=" + localBin,
		"localBinTool=" + filepath.Join(localBin, "tool"),
		"bashrc=" + filepath.Join(homeDir, ".bashrc"),
		"outsideDir=" + outsideDir,
		"victimPath=" + victimPath,
		"npmCache=" + npmCache,
		"nestedCache=" + nestedCache,
		"nestedFile=" + nestedFile,
	}, "\n")

	harness := strings.Join([]string{
		"set -eu",
		`user="crabbox"`,
		`home_dir="` + homeDir + `"`,
		bootstrapScript[managedStart:managedEnd],
		strings.ReplaceAll(bootstrapScript[cacheStart:cacheEnd], "/var/cache/crabbox", cacheRoot),
	}, "\n")

	runHarness := func(traceLog string, cacheEnv ...string) string {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), "/bin/sh", "-c", harness)
		env := []string{
			"PATH=" + binDir + ":" + os.Getenv("PATH"),
			"PYTHONPATH=" + pyHookDir,
			"CRABBOX_TEST_TRACE_LOG=" + traceLog,
			"CRABBOX_TEST_TRACE_PATHS=" + tracePaths,
			"CRABBOX_MANAGED_HOME=1",
		}
		env = append(env, cacheEnv...)
		cmd.Env = env
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("ownership harness failed: %v\n%s", err, out)
		}
		b, err := os.ReadFile(traceLog)
		if err != nil {
			t.Fatalf("read trace log: %v", err)
		}
		return string(b)
	}

	// Run 1: pnpmCache, varCachePnpm (under /var/cache/crabbox), and nestedCache are pre-marked;
	// npmCache has a hostile symlink marker; varCacheNpm is an unmounted sibling under /var/cache/crabbox.
	trace1 := runHarness(
		filepath.Join(tmp, "trace1.log"),
		"CRABBOX_CACHE_VOLUME_PATH_0="+pnpmCache,
		"CRABBOX_CACHE_VOLUME_PATH_1="+npmCache,
		"CRABBOX_CACHE_VOLUME_PATH_2="+nestedCache,
		"CRABBOX_CACHE_VOLUME_PATH_3="+varCachePnpm,
	)
	for _, want := range []string{"fchown:cacheRoot\n", "fchown:varCacheNpm\n", "fchown:localBin\n", "chown:localBinTool\n", "chown:bashrc\n", "fchown:npmCache\n", "scandir:npmCache\n"} {
		if !strings.Contains(trace1, want) {
			t.Fatalf("run 1 missing expected operation %q in trace:\n%s", strings.TrimSpace(want), trace1)
		}
	}
	for _, forbidden := range []string{":varCachePnpm\n", ":varCachePnpmFile\n", ":pnpmCache\n", ":pnpmTmp\n", ":pnpmNestedItem\n", ":outsideDir\n", ":victimPath\n", ":nestedCache\n", ":nestedFile\n"} {
		if strings.Contains(trace1, forbidden) {
			t.Fatalf("run 1 must not traverse or chown %q; trace:\n%s", strings.TrimSpace(forbidden), trace1)
		}
	}

	// Verify attacker symlink at npmCache marker was atomically replaced with a regular file
	// recording the excluded nested cache, and outside victimPath was NOT truncated or modified.
	npmMarkerPath := filepath.Join(npmCache, markerName)
	npmMarkerInfo, err := os.Lstat(npmMarkerPath)
	if err != nil {
		t.Fatalf("expected npm cache marker: %v", err)
	}
	if !npmMarkerInfo.Mode().IsRegular() {
		t.Fatalf("npm cache marker must be a regular file after replacing symlink, got mode %v", npmMarkerInfo.Mode())
	}
	npmMarkerBytes, err := os.ReadFile(npmMarkerPath)
	if err != nil {
		t.Fatal(err)
	}
	wantRun1Marker := uidStr + "\x00nested-cache"
	if string(npmMarkerBytes) != wantRun1Marker {
		t.Fatalf("npm cache marker recorded %q, want %q", string(npmMarkerBytes), wantRun1Marker)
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

	// Run 2: nestedCache mount is removed. npmCache's marker excluded nested-cache, so npmCache
	// must re-walk to repair the newly visible subtree and update its marker to full coverage.
	trace2 := runHarness(
		filepath.Join(tmp, "trace2.log"),
		"CRABBOX_CACHE_VOLUME_PATH_0="+pnpmCache,
		"CRABBOX_CACHE_VOLUME_PATH_1="+npmCache,
	)
	for _, want := range []string{"fchown:npmCache\n", "fchown:nestedCache\n", "chown:nestedFile\n"} {
		if !strings.Contains(trace2, want) {
			t.Fatalf("run 2 missing expected re-walk operation %q in trace:\n%s", strings.TrimSpace(want), trace2)
		}
	}
	for _, forbidden := range []string{":pnpmCache\n", ":pnpmTmp\n", ":pnpmNestedItem\n", ":outsideDir\n", ":victimPath\n"} {
		if strings.Contains(trace2, forbidden) {
			t.Fatalf("run 2 must not traverse or chown %q; trace:\n%s", strings.TrimSpace(forbidden), trace2)
		}
	}
	npmMarkerBytes, err = os.ReadFile(npmMarkerPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(npmMarkerBytes) != uidStr {
		t.Fatalf("npm cache marker after full walk should be %q, got %q", uidStr, string(npmMarkerBytes))
	}

	// Run 3: both pnpmCache and npmCache now have full-coverage markers; neither is locked or traversed.
	trace3 := runHarness(
		filepath.Join(tmp, "trace3.log"),
		"CRABBOX_CACHE_VOLUME_PATH_0="+pnpmCache,
		"CRABBOX_CACHE_VOLUME_PATH_1="+npmCache,
	)
	for _, forbidden := range []string{":pnpmCache\n", ":pnpmTmp\n", ":pnpmNestedItem\n", ":npmCache\n", ":nestedCache\n", ":nestedFile\n"} {
		if strings.Contains(trace3, forbidden) {
			t.Fatalf("run 3 must skip and not lock initialized caches (%q); trace:\n%s", strings.TrimSpace(forbidden), trace3)
		}
	}

	// Run 4: adding a deeper nested cache under an already-marked parent repairs intermediate
	// ancestor directories and records the newly excluded path without re-walking the parent volume.
	deepNestedParent := filepath.Join(npmCache, "sub")
	deepNestedCache := filepath.Join(deepNestedParent, "deep-nested")
	if err := os.MkdirAll(deepNestedCache, 0o755); err != nil {
		t.Fatal(err)
	}
	tracePaths += "\ndeepNestedParent=" + deepNestedParent + "\ndeepNestedCache=" + deepNestedCache
	trace4 := runHarness(
		filepath.Join(tmp, "trace4.log"),
		"CRABBOX_CACHE_VOLUME_PATH_0="+pnpmCache,
		"CRABBOX_CACHE_VOLUME_PATH_1="+npmCache,
		"CRABBOX_CACHE_VOLUME_PATH_2="+deepNestedCache,
	)
	for _, want := range []string{"fchown:deepNestedParent\n", "fchown:deepNestedCache\n"} {
		if !strings.Contains(trace4, want) {
			t.Fatalf("run 4 missing expected operation %q in trace:\n%s", strings.TrimSpace(want), trace4)
		}
	}
	for _, forbidden := range []string{":pnpmCache\n", ":npmCache\n", ":nestedCache\n", ":nestedFile\n"} {
		if strings.Contains(trace4, forbidden) {
			t.Fatalf("run 4 must not re-walk already-marked parent caches (%q); trace:\n%s", strings.TrimSpace(forbidden), trace4)
		}
	}
	npmMarkerBytes, err = os.ReadFile(npmMarkerPath)
	if err != nil {
		t.Fatal(err)
	}
	wantRun4Marker := uidStr + "\x00sub/deep-nested"
	if string(npmMarkerBytes) != wantRun4Marker {
		t.Fatalf("run 4 must record newly excluded nested path %q, got %q", wantRun4Marker, string(npmMarkerBytes))
	}
	lockInfo, err := os.Lstat(filepath.Join(npmCache, markerName+".lock"))
	if err != nil {
		t.Fatalf("expected dedicated init lock file: %v", err)
	}
	if !lockInfo.Mode().IsRegular() || lockInfo.Mode().Perm() != 0o600 {
		t.Fatalf("init lock file must be a 0600 regular file, got %v", lockInfo.Mode())
	}
	if strings.Contains(trace1, "flock:npmCache\n") {
		t.Fatalf("cache init must lock dedicated 0600 lock file, not cache directory:\n%s", trace1)
	}

	// Run 5: removing deepNestedCache triggers repair of the newly visible mountpoint directory.
	trace5 := runHarness(
		filepath.Join(tmp, "trace5.log"),
		"CRABBOX_CACHE_VOLUME_PATH_0="+pnpmCache,
		"CRABBOX_CACHE_VOLUME_PATH_1="+npmCache,
	)
	for _, want := range []string{"fchown:npmCache\n", "fchown:deepNestedCache\n"} {
		if !strings.Contains(trace5, want) {
			t.Fatalf("run 5 must re-walk parent after nested mount removal (%q):\n%s", strings.TrimSpace(want), trace5)
		}
	}
	npmMarkerBytes, err = os.ReadFile(npmMarkerPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(npmMarkerBytes) != uidStr {
		t.Fatalf("run 5 must restore full-coverage marker %q, got %q", uidStr, string(npmMarkerBytes))
	}

	// Run 6: an oversized marker file is rejected by size bound and replaced cleanly.
	if err := os.WriteFile(npmMarkerPath, []byte(strings.Repeat("x", 4096)), 0o644); err != nil {
		t.Fatal(err)
	}
	trace6 := runHarness(
		filepath.Join(tmp, "trace6.log"),
		"CRABBOX_CACHE_VOLUME_PATH_0="+pnpmCache,
		"CRABBOX_CACHE_VOLUME_PATH_1="+npmCache,
	)
	if !strings.Contains(trace6, "fchown:npmCache\n") {
		t.Fatalf("run 6 must re-initialize cache when marker exceeds valid payload size:\n%s", trace6)
	}
	npmMarkerBytes, err = os.ReadFile(npmMarkerPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(npmMarkerBytes) != uidStr {
		t.Fatalf("run 6 must replace oversized marker with %q, got %q", uidStr, string(npmMarkerBytes))
	}

	// Run 7: symlinked home_dir and /var/cache/crabbox roots do not abort bootstrap or traverse outside targets.
	symlinkHome := filepath.Join(tmp, "symlink-home")
	symlinkCacheRoot := filepath.Join(tmp, "symlink-cache-root")
	if err := os.Symlink(outsideDir, symlinkHome); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outsideDir, symlinkCacheRoot); err != nil {
		t.Fatal(err)
	}
	symlinkHarness := strings.Join([]string{
		"set -eu",
		`user="crabbox"`,
		`home_dir="` + symlinkHome + `"`,
		bootstrapScript[managedStart:managedEnd],
		strings.ReplaceAll(bootstrapScript[cacheStart:cacheEnd], "/var/cache/crabbox", symlinkCacheRoot),
	}, "\n")
	trace7Log := filepath.Join(tmp, "trace7.log")
	cmd7 := exec.CommandContext(t.Context(), "/bin/sh", "-c", symlinkHarness)
	cmd7.Env = []string{
		"PATH=" + binDir + ":" + os.Getenv("PATH"),
		"PYTHONPATH=" + pyHookDir,
		"CRABBOX_TEST_TRACE_LOG=" + trace7Log,
		"CRABBOX_TEST_TRACE_PATHS=" + tracePaths,
		"CRABBOX_MANAGED_HOME=1",
	}
	if out, err := cmd7.CombinedOutput(); err != nil {
		t.Fatalf("symlinked roots must not abort bootstrap: %v\n%s", err, out)
	}
	if b, err := os.ReadFile(trace7Log); err == nil {
		if strings.Contains(string(b), ":outsideDir\n") || strings.Contains(string(b), ":victimPath\n") {
			t.Fatalf("symlinked roots must not traverse outside target:\n%s", string(b))
		}
	}

	// Run 8: a named cache mounted above /var/cache/crabbox or home_dir skips both preliminary walks.
	parentVol := filepath.Join(tmp, "parent-vol")
	nestedHome := filepath.Join(parentVol, "home")
	nestedVarCache := filepath.Join(parentVol, "crabbox")
	if err := os.MkdirAll(nestedHome, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(nestedVarCache, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(parentVol, markerName), []byte(uidStr), 0o644); err != nil {
		t.Fatal(err)
	}
	parentVolHarness := strings.Join([]string{
		"set -eu",
		`user="crabbox"`,
		`home_dir="` + nestedHome + `"`,
		bootstrapScript[managedStart:managedEnd],
		strings.ReplaceAll(bootstrapScript[cacheStart:cacheEnd], "/var/cache/crabbox", nestedVarCache),
	}, "\n")
	trace8Log := filepath.Join(tmp, "trace8.log")
	cmd8 := exec.CommandContext(t.Context(), "/bin/sh", "-c", parentVolHarness)
	cmd8.Env = []string{
		"PATH=" + binDir + ":" + os.Getenv("PATH"),
		"PYTHONPATH=" + pyHookDir,
		"CRABBOX_TEST_TRACE_LOG=" + trace8Log,
		"CRABBOX_TEST_TRACE_PATHS=parentVol=" + parentVol + "\nnestedHome=" + nestedHome + "\nnestedVarCache=" + nestedVarCache,
		"CRABBOX_MANAGED_HOME=1",
		"CRABBOX_CACHE_VOLUME_PATH_0=" + parentVol,
	}
	if out, err := cmd8.CombinedOutput(); err != nil {
		t.Fatalf("parent-mounted cache harness failed: %v\n%s", err, out)
	}
	if b, err := os.ReadFile(trace8Log); err == nil && len(b) > 0 {
		t.Fatalf("cache mounted above home_dir/cache_root must skip all walks; trace:\n%s", string(b))
	}
}
