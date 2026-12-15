package cli

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestParseLeaseTelemetry(t *testing.T) {
	telemetry := parseLeaseTelemetry(strings.Join([]string{
		"cpuCount=21",
		"load1=0.12",
		"load5=0.34",
		"load15=0.56",
		"memoryUsedBytes=1073741824",
		"memoryTotalBytes=60297314304",
		"memoryPercent=50.00",
		"diskUsedBytes=3221225472",
		"diskTotalBytes=10737418240",
		"diskPercent=30.00",
		"uptimeSeconds=3661",
		"cgroupVersion=v2",
		"cgroupCpuQuotaCores=2.0000",
		"cgroupMemoryMaxBytes=4294967296",
		"cgroupMemoryUsedBytes=536870912",
		"cgroupPidMax=512",
		"cgroupPidCurrent=14",
	}, "\n"), time.Date(2026, 5, 5, 1, 2, 3, 0, time.UTC), "test")
	if telemetry == nil {
		t.Fatal("telemetry nil")
	}
	if telemetry.CapturedAt != "2026-05-05T01:02:03Z" || telemetry.Source != "test" {
		t.Fatalf("metadata=%#v", telemetry)
	}
	if telemetry.Load1 == nil || *telemetry.Load1 != 0.12 {
		t.Fatalf("load1=%v", telemetry.Load1)
	}
	if telemetry.CPUCount == nil || *telemetry.CPUCount != 21 {
		t.Fatalf("cpuCount=%v", telemetry.CPUCount)
	}
	if telemetry.MemoryUsedBytes == nil || *telemetry.MemoryUsedBytes != 1073741824 {
		t.Fatalf("memoryUsedBytes=%v", telemetry.MemoryUsedBytes)
	}
	if telemetry.DiskPercent == nil || *telemetry.DiskPercent != 30 {
		t.Fatalf("diskPercent=%v", telemetry.DiskPercent)
	}
	if telemetry.UptimeSeconds == nil || *telemetry.UptimeSeconds != 3661 {
		t.Fatalf("uptimeSeconds=%v", telemetry.UptimeSeconds)
	}
	if telemetry.CgroupVersion != "v2" {
		t.Fatalf("cgroupVersion=%q, want v2", telemetry.CgroupVersion)
	}
	if telemetry.CgroupCPUQuotaCores == nil || *telemetry.CgroupCPUQuotaCores != 2 {
		t.Fatalf("cgroupCpuQuotaCores=%v", telemetry.CgroupCPUQuotaCores)
	}
	if telemetry.CgroupMemoryMaxBytes == nil || *telemetry.CgroupMemoryMaxBytes != 4294967296 {
		t.Fatalf("cgroupMemoryMaxBytes=%v", telemetry.CgroupMemoryMaxBytes)
	}
	if telemetry.CgroupMemoryUsedBytes == nil || *telemetry.CgroupMemoryUsedBytes != 536870912 {
		t.Fatalf("cgroupMemoryUsedBytes=%v", telemetry.CgroupMemoryUsedBytes)
	}
	if telemetry.CgroupPIDMax == nil || *telemetry.CgroupPIDMax != 512 {
		t.Fatalf("cgroupPidMax=%v", telemetry.CgroupPIDMax)
	}
	if telemetry.CgroupPIDCurrent == nil || *telemetry.CgroupPIDCurrent != 14 {
		t.Fatalf("cgroupPidCurrent=%v", telemetry.CgroupPIDCurrent)
	}
}

func TestParseLeaseTelemetrySkipsEmptyAndInvalidCgroupMetrics(t *testing.T) {
	if telemetry := parseLeaseTelemetry(strings.Join([]string{
		"noise",
		"load1=-1",
		"load5=NaN",
		"load15=+Inf",
		"cgroupVersion=v3",
		"cgroupCpuQuotaCores=0",
		"cgroupMemoryMaxBytes=max",
		"cgroupMemoryMaxBytes=-1",
		"cgroupPidMax=-5",
	}, "\n"), time.Now(), "test"); telemetry != nil {
		t.Fatalf("telemetry=%#v, want nil", telemetry)
	}
	// Zero memory/PID limits are legal on Linux and must be preserved.
	zero := parseLeaseTelemetry("cgroupVersion=v2\ncgroupMemoryMaxBytes=0\ncgroupPidMax=0\n", time.Now(), "test")
	if zero == nil || zero.CgroupMemoryMaxBytes == nil || *zero.CgroupMemoryMaxBytes != 0 || zero.CgroupPIDMax == nil || *zero.CgroupPIDMax != 0 {
		t.Fatalf("zero limits=%#v", zero)
	}
}

func TestRemoteLeaseTelemetryScriptReadsCgroupLimits(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell script test")
	}

	writeFile := func(t *testing.T, path, content string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("cgroup v2 root mount (cgroupns)", func(t *testing.T) {
		root := t.TempDir()
		procFile := filepath.Join(t.TempDir(), "cgroup")
		mountInfo := filepath.Join(t.TempDir(), "mountinfo")
		writeFile(t, procFile, "0::/\n")
		writeFile(t, mountInfo, "28 22 0:25 /unrelated /mnt/other rw - cgroup2 cgroup2 rw\n29 22 0:26 / /sys/fs/cgroup rw,nosuid - cgroup2 cgroup2 rw\n")
		writeFile(t, filepath.Join(root, "cpu.max"), "200000 100000\n")
		writeFile(t, filepath.Join(root, "memory.max"), "4294967296\n")
		writeFile(t, filepath.Join(root, "memory.current"), "268435456\n")
		writeFile(t, filepath.Join(root, "pids.max"), "max\n")
		writeFile(t, filepath.Join(root, "pids.current"), "12\n")

		cmd := exec.Command("sh", "-c", remoteLeaseTelemetryScript())
		cmd.Env = append(os.Environ(),
			"CRABBOX_TELEMETRY_CGROUP_ROOT="+root,
			"CRABBOX_TELEMETRY_PROC_CGROUP="+procFile,
			"CRABBOX_TELEMETRY_MOUNTINFO="+mountInfo,
		)
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("script failed: %v", err)
		}
		parsed := parseLeaseTelemetry(string(out), time.Now().UTC(), "ssh-linux")
		if parsed == nil {
			t.Fatal("parsed telemetry nil")
		}
		if parsed.CgroupVersion != "v2" {
			t.Fatalf("cgroupVersion=%q, want v2", parsed.CgroupVersion)
		}
		if parsed.CgroupCPUQuotaCores == nil || *parsed.CgroupCPUQuotaCores != 2 {
			t.Fatalf("cgroupCpuQuotaCores=%v, want 2", parsed.CgroupCPUQuotaCores)
		}
		if parsed.CgroupMemoryMaxBytes == nil || *parsed.CgroupMemoryMaxBytes != 4294967296 {
			t.Fatalf("cgroupMemoryMaxBytes=%v, want 4294967296", parsed.CgroupMemoryMaxBytes)
		}
		if parsed.CgroupMemoryUsedBytes == nil || *parsed.CgroupMemoryUsedBytes != 268435456 {
			t.Fatalf("cgroupMemoryUsedBytes=%v, want 268435456", parsed.CgroupMemoryUsedBytes)
		}
		if parsed.CgroupPIDMax != nil {
			t.Fatalf("cgroupPidMax=%v, want nil for max", *parsed.CgroupPIDMax)
		}
		if parsed.CgroupPIDCurrent == nil || *parsed.CgroupPIDCurrent != 12 {
			t.Fatalf("cgroupPidCurrent=%v, want 12", parsed.CgroupPIDCurrent)
		}
	})

	t.Run("cgroup v2 leaf path relative to mount root with colons and double dots", func(t *testing.T) {
		root := t.TempDir()
		procFile := filepath.Join(t.TempDir(), "cgroup")
		mountInfo := filepath.Join(t.TempDir(), "mountinfo")
		writeFile(t, procFile, "0::/docker/a/lease:worker..1\n")
		writeFile(t, mountInfo, "29 22 0:26 /docker/a /sys/fs/cgroup rw,nosuid - cgroup2 cgroup2 rw\n")
		writeFile(t, filepath.Join(root, "cpu.max"), "800000 100000\n")
		writeFile(t, filepath.Join(root, "lease:worker..1/cpu.max"), "400000 100000\n")
		writeFile(t, filepath.Join(root, "lease:worker..1/memory.max"), "8589934592\n")
		writeFile(t, filepath.Join(root, "lease:worker..1/pids.max"), "0\n")

		cmd := exec.Command("sh", "-c", remoteLeaseTelemetryScript())
		cmd.Env = append(os.Environ(),
			"CRABBOX_TELEMETRY_CGROUP_ROOT="+root,
			"CRABBOX_TELEMETRY_PROC_CGROUP="+procFile,
			"CRABBOX_TELEMETRY_MOUNTINFO="+mountInfo,
		)
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("script failed: %v", err)
		}
		parsed := parseLeaseTelemetry(string(out), time.Now().UTC(), "ssh-linux")
		if parsed == nil || parsed.CgroupVersion != "v2" {
			t.Fatalf("parsed=%#v", parsed)
		}
		if parsed.CgroupCPUQuotaCores == nil || *parsed.CgroupCPUQuotaCores != 4 {
			t.Fatalf("cgroupCpuQuotaCores=%v, want 4", parsed.CgroupCPUQuotaCores)
		}
		if parsed.CgroupMemoryMaxBytes == nil || *parsed.CgroupMemoryMaxBytes != 8589934592 {
			t.Fatalf("cgroupMemoryMaxBytes=%v, want 8589934592", parsed.CgroupMemoryMaxBytes)
		}
		if parsed.CgroupPIDMax == nil || *parsed.CgroupPIDMax != 0 {
			t.Fatalf("cgroupPidMax=%v, want 0", parsed.CgroupPIDMax)
		}
	})

	t.Run("cgroup v2 pids-only controller is detected", func(t *testing.T) {
		root := t.TempDir()
		procFile := filepath.Join(t.TempDir(), "cgroup")
		writeFile(t, procFile, "0::/\n")
		writeFile(t, filepath.Join(root, "pids.max"), "64\n")
		writeFile(t, filepath.Join(root, "pids.current"), "3\n")

		cmd := exec.Command("sh", "-c", remoteLeaseTelemetryScript())
		cmd.Env = append(os.Environ(),
			"CRABBOX_TELEMETRY_CGROUP_ROOT="+root,
			"CRABBOX_TELEMETRY_PROC_CGROUP="+procFile,
			"CRABBOX_TELEMETRY_MOUNTINFO="+filepath.Join(t.TempDir(), "missing"),
		)
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("script failed: %v", err)
		}
		parsed := parseLeaseTelemetry(string(out), time.Now().UTC(), "ssh-linux")
		if parsed == nil || parsed.CgroupVersion != "v2" || parsed.CgroupPIDMax == nil || *parsed.CgroupPIDMax != 64 || parsed.CgroupPIDCurrent == nil || *parsed.CgroupPIDCurrent != 3 {
			t.Fatalf("parsed=%#v", parsed)
		}
	})

	t.Run("cgroup v1 controller leaf, cpu,cpuacct alias, and 32-bit unlimited sentinel", func(t *testing.T) {
		root := t.TempDir()
		procFile := filepath.Join(t.TempDir(), "cgroup")
		writeFile(t, procFile, "3:cpu,cpuacct:/docker/abc\n2:memory:/docker/abc\n1:pids:/docker/abc\n")
		writeFile(t, filepath.Join(root, "cpu,cpuacct/docker/abc/cpu.cfs_quota_us"), "150000\n")
		writeFile(t, filepath.Join(root, "cpu,cpuacct/docker/abc/cpu.cfs_period_us"), "100000\n")
		writeFile(t, filepath.Join(root, "memory/docker/abc/memory.limit_in_bytes"), "8796093018112\n")
		writeFile(t, filepath.Join(root, "memory/docker/abc/memory.usage_in_bytes"), "134217728\n")
		writeFile(t, filepath.Join(root, "pids/docker/abc/pids.max"), "128\n")

		cmd := exec.Command("sh", "-c", remoteLeaseTelemetryScript())
		cmd.Env = append(os.Environ(),
			"CRABBOX_TELEMETRY_CGROUP_ROOT="+root,
			"CRABBOX_TELEMETRY_PROC_CGROUP="+procFile,
			"CRABBOX_TELEMETRY_MOUNTINFO="+filepath.Join(t.TempDir(), "missing"),
			"CRABBOX_TELEMETRY_LONG_BIT=32",
			"CRABBOX_TELEMETRY_PAGESIZE=4096",
		)
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("script failed: %v", err)
		}
		parsed := parseLeaseTelemetry(string(out), time.Now().UTC(), "ssh-linux")
		if parsed == nil || parsed.CgroupVersion != "v1" {
			t.Fatalf("parsed=%#v", parsed)
		}
		if parsed.CgroupCPUQuotaCores == nil || *parsed.CgroupCPUQuotaCores != 1.5 {
			t.Fatalf("cgroupCpuQuotaCores=%v, want 1.5", parsed.CgroupCPUQuotaCores)
		}
		if parsed.CgroupMemoryMaxBytes != nil {
			t.Fatalf("cgroupMemoryMaxBytes=%v, want nil for 32-bit v1 unlimited sentinel", *parsed.CgroupMemoryMaxBytes)
		}
		if parsed.CgroupMemoryUsedBytes == nil || *parsed.CgroupMemoryUsedBytes != 134217728 {
			t.Fatalf("cgroupMemoryUsedBytes=%v, want 134217728", parsed.CgroupMemoryUsedBytes)
		}
		if parsed.CgroupPIDMax == nil || *parsed.CgroupPIDMax != 128 {
			t.Fatalf("cgroupPidMax=%v, want 128", parsed.CgroupPIDMax)
		}
	})

	t.Run("hybrid v2 pids with v1 cpu/memory and non-root unresolved omission", func(t *testing.T) {
		root := t.TempDir()
		procFile := filepath.Join(t.TempDir(), "cgroup")
		writeFile(t, procFile, "0::/\n3:cpu:/lease1\n2:memory:/lease1\n")
		writeFile(t, filepath.Join(root, "pids.current"), "5\n")
		writeFile(t, filepath.Join(root, "cpu/lease1/cpu.cfs_quota_us"), "200000\n")
		writeFile(t, filepath.Join(root, "cpu/lease1/cpu.cfs_period_us"), "100000\n")
		writeFile(t, filepath.Join(root, "memory/lease1/memory.limit_in_bytes"), "10995116277760\n") // 10 TiB finite on 64-bit
		writeFile(t, filepath.Join(root, "memory/lease1/memory.usage_in_bytes"), "65536\n")

		cmd := exec.Command("sh", "-c", remoteLeaseTelemetryScript())
		cmd.Env = append(os.Environ(),
			"CRABBOX_TELEMETRY_CGROUP_ROOT="+root,
			"CRABBOX_TELEMETRY_PROC_CGROUP="+procFile,
			"CRABBOX_TELEMETRY_MOUNTINFO="+filepath.Join(t.TempDir(), "missing"),
			"CRABBOX_TELEMETRY_LONG_BIT=64",
		)
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("script failed: %v", err)
		}
		parsed := parseLeaseTelemetry(string(out), time.Now().UTC(), "ssh-linux")
		if parsed == nil || parsed.CgroupVersion != "hybrid" {
			t.Fatalf("parsed=%#v", parsed)
		}
		if parsed.CgroupCPUQuotaCores == nil || *parsed.CgroupCPUQuotaCores != 2 {
			t.Fatalf("cgroupCpuQuotaCores=%v, want 2", parsed.CgroupCPUQuotaCores)
		}
		if parsed.CgroupMemoryMaxBytes == nil || *parsed.CgroupMemoryMaxBytes != 10995116277760 {
			t.Fatalf("cgroupMemoryMaxBytes=%v, want 10995116277760 (10 TiB finite)", parsed.CgroupMemoryMaxBytes)
		}
		if parsed.CgroupPIDCurrent == nil || *parsed.CgroupPIDCurrent != 5 {
			t.Fatalf("cgroupPidCurrent=%v, want 5", parsed.CgroupPIDCurrent)
		}

		// Non-root v2 path that does not exist under root must NOT substitute root metrics.
		unresProc := filepath.Join(t.TempDir(), "cgroup-unresolved")
		writeFile(t, unresProc, "0::/missing/child\n")
		cmd2 := exec.Command("sh", "-c", remoteLeaseTelemetryScript())
		cmd2.Env = append(os.Environ(),
			"CRABBOX_TELEMETRY_CGROUP_ROOT="+root,
			"CRABBOX_TELEMETRY_PROC_CGROUP="+unresProc,
			"CRABBOX_TELEMETRY_MOUNTINFO="+filepath.Join(t.TempDir(), "missing"),
		)
		out2, err := cmd2.Output()
		if err != nil {
			t.Fatalf("script2 failed: %v", err)
		}
		parsed2 := parseLeaseTelemetry(string(out2), time.Now().UTC(), "ssh-linux")
		if parsed2 != nil && parsed2.CgroupPIDCurrent != nil {
			t.Fatalf("expected unresolved non-root cgroup to omit parent metrics, got %#v", parsed2)
		}
	})
}
