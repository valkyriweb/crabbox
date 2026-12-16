package cli

import (
	"os/exec"
	"runtime"
	"strings"
	"testing"

	"github.com/openclaw/crabbox/internal/runtimeartifact"
)

func TestNativeRuntimeCacheScriptSyntaxAndHexGuard(t *testing.T) {
	validSHA := strings.Repeat("a1", 32)
	if !isLowerHex64(validSHA) {
		t.Fatalf("expected valid 64-hex digest")
	}
	for _, bad := range []string{"", "short", strings.Repeat("A1", 32), "../" + strings.Repeat("a", 61), strings.Repeat("g", 64)} {
		if isLowerHex64(bad) {
			t.Fatalf("expected invalid digest %q to be rejected", bad)
		}
	}

	r := &remoteNativeRuntime{
		nonce:    "0123456789abcdef0123456789abcdef",
		path:     "/tmp/crabbox-runtime-0123456789abcdef0123456789abcdef/crabbox",
		identity: runtimeartifact.Identity{SHA256: validSHA, Size: 30326944},
	}
	probe := nativeRuntimeCacheProbeScript(r)
	publish := nativeRuntimeCachePublishScript(r)
	for name, script := range map[string]string{"probe": probe, "publish": publish} {
		if !strings.Contains(script, "CBX_TOOLS_CACHE_PY") || !strings.Contains(script, validSHA) {
			t.Fatalf("%s script missing persistent tools cache helper", name)
		}
		if runtime.GOOS != "windows" {
			if out, err := exec.Command("/bin/sh", "-n", "-c", script).CombinedOutput(); err != nil {
				t.Fatalf("%s script syntax error: %v\n%s", name, err, out)
			}
		}
	}

	bad := &remoteNativeRuntime{
		nonce:    "0123456789abcdef0123456789abcdef",
		path:     "/tmp/crabbox-runtime-0123456789abcdef0123456789abcdef/crabbox",
		identity: runtimeartifact.Identity{SHA256: "../escape"},
	}
	if strings.Contains(nativeRuntimeCacheProbeScript(bad), "CBX_TOOLS_CACHE_PY") ||
		strings.Contains(nativeRuntimeCachePublishScript(bad), "CBX_TOOLS_CACHE_PY") {
		t.Fatal("non-hex digest interpolated into persistent tools cache path")
	}
}
