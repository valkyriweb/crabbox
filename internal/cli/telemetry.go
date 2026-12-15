package cli

import (
	"context"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
)

const leaseTelemetryTimeout = 5 * time.Second

type LeaseTelemetry struct {
	CapturedAt            string   `json:"capturedAt,omitempty"`
	Source                string   `json:"source,omitempty"`
	Load1                 *float64 `json:"load1,omitempty"`
	Load5                 *float64 `json:"load5,omitempty"`
	Load15                *float64 `json:"load15,omitempty"`
	CPUCount              *int64   `json:"cpuCount,omitempty"`
	MemoryUsedBytes       *int64   `json:"memoryUsedBytes,omitempty"`
	MemoryTotalBytes      *int64   `json:"memoryTotalBytes,omitempty"`
	MemoryPercent         *float64 `json:"memoryPercent,omitempty"`
	DiskUsedBytes         *int64   `json:"diskUsedBytes,omitempty"`
	DiskTotalBytes        *int64   `json:"diskTotalBytes,omitempty"`
	DiskPercent           *float64 `json:"diskPercent,omitempty"`
	UptimeSeconds         *int64   `json:"uptimeSeconds,omitempty"`
	CgroupVersion         string   `json:"cgroupVersion,omitempty"`
	CgroupCPUQuotaCores   *float64 `json:"cgroupCpuQuotaCores,omitempty"`
	CgroupMemoryMaxBytes  *int64   `json:"cgroupMemoryMaxBytes,omitempty"`
	CgroupMemoryUsedBytes *int64   `json:"cgroupMemoryUsedBytes,omitempty"`
	CgroupPIDMax          *int64   `json:"cgroupPidMax,omitempty"`
	CgroupPIDCurrent      *int64   `json:"cgroupPidCurrent,omitempty"`
}

type RunTelemetrySummary struct {
	Start   *LeaseTelemetry   `json:"start,omitempty"`
	End     *LeaseTelemetry   `json:"end,omitempty"`
	Samples []*LeaseTelemetry `json:"samples,omitempty"`
}

type leaseTelemetryCollector func(context.Context) (*LeaseTelemetry, error)

func leaseTelemetryCollectorForTarget(target SSHTarget) leaseTelemetryCollector {
	return func(ctx context.Context) (*LeaseTelemetry, error) {
		return collectLeaseTelemetry(ctx, target)
	}
}

func collectLeaseTelemetry(ctx context.Context, target SSHTarget) (*LeaseTelemetry, error) {
	if target.Host == "" {
		return nil, nil
	}
	if target.TargetOS != "" && target.TargetOS != targetLinux {
		return nil, nil
	}
	// Telemetry only observes the lease; sharing a command witness can replace
	// an exited workload's identity before its owner finishes cleanup.
	ctx = contextWithoutNativeRuntimeAdmission(contextWithoutWorkspaceOwner(ctx))
	output, err := runSSHOutput(ctx, target, remoteLeaseTelemetryScript())
	if err != nil {
		return nil, err
	}
	return parseLeaseTelemetry(output, time.Now().UTC(), "ssh-linux"), nil
}

func collectLeaseTelemetryBestEffort(ctx context.Context, collector leaseTelemetryCollector) *LeaseTelemetry {
	if collector == nil {
		return nil
	}
	callCtx, cancel := context.WithTimeout(ctx, leaseTelemetryTimeout)
	defer cancel()
	telemetry, err := collector(callCtx)
	if err != nil {
		return nil
	}
	return telemetry
}

func remoteLeaseTelemetryScript() string {
	return `set +e
LC_ALL=C
export LC_ALL
getconf _NPROCESSORS_ONLN 2>/dev/null | awk '$1 ~ /^[0-9]+$/ && $1 > 0 {print "cpuCount="$1; exit}'
if [ -r /proc/loadavg ]; then awk '{print "load1="$1; print "load5="$2; print "load15="$3}' /proc/loadavg; fi
if [ -r /proc/meminfo ]; then awk '
  /^MemTotal:/ { total=$2*1024 }
  /^MemAvailable:/ { available=$2*1024 }
  END {
    if (total > 0) {
      used=total-available
      if (used < 0) used=0
      printf "memoryTotalBytes=%.0f\n", total
      printf "memoryUsedBytes=%.0f\n", used
      printf "memoryPercent=%.2f\n", used*100/total
    }
  }' /proc/meminfo; fi
df -PB1 / 2>/dev/null | awk 'NR==2 { print "diskTotalBytes="$2; print "diskUsedBytes="$3; if ($2 > 0) printf "diskPercent=%.2f\n", $3*100/$2 }'
if [ -r /proc/uptime ]; then awk '{printf "uptimeSeconds=%.0f\n", $1}' /proc/uptime; fi
cg_root="${CRABBOX_TELEMETRY_CGROUP_ROOT:-/sys/fs/cgroup}"
cg_proc="${CRABBOX_TELEMETRY_PROC_CGROUP:-/proc/self/cgroup}"
cg_mountinfo="${CRABBOX_TELEMETRY_MOUNTINFO:-/proc/self/mountinfo}"
cg_safe_rel() {
  case "$1" in
    /*) ;;
    *) return 1 ;;
  esac
  case "/$1/" in
    */../*) return 1 ;;
  esac
  return 0
}
cg_has_v2() {
  [ -r "$1/cpu.max" ] || [ -r "$1/memory.max" ] || [ -r "$1/pids.max" ] || [ -r "$1/memory.current" ] || [ -r "$1/pids.current" ]
}
cg_strip_mount_root() {
  _mr="$1"
  _rel="$2"
  if [ "$_mr" = "/" ]; then
    printf '%s' "$_rel"
    return 0
  fi
  if [ "$_rel" = "$_mr" ]; then
    printf '%s' ""
    return 0
  fi
  case "$_rel" in
    "$_mr"/*) printf '%s' "${_rel#"$_mr"}"; return 0 ;;
  esac
  return 1
}
cg_unescape() {
  # Decode mountinfo octal escapes in a single pass from stdin so awk -v never pre-interprets backslashes.
  printf '%s' "$1" | awk 'BEGIN { RS="\0"; ORS="" } {
    s = $0; out = ""; i = 1; n = length(s);
    while (i <= n) {
      if (substr(s, i, 1) == "\\" && i + 3 <= n) {
        seq = substr(s, i, 4);
        if (seq == "\\040") { out = out " "; i += 4; continue }
        if (seq == "\\011") { out = out "\t"; i += 4; continue }
        if (seq == "\\012") { out = out "\n"; i += 4; continue }
        if (seq == "\\134") { out = out "\\"; i += 4; continue }
      }
      out = out substr(s, i, 1);
      i++;
    }
    printf "%s", out;
  }'
}
cg_v2=""
if [ -r "$cg_proc" ]; then
  cg_rel=$(awk '/^0::/ { sub(/^0::/, ""); print; exit }' "$cg_proc")
  if [ -n "$cg_rel" ]; then
    if [ -r "$cg_mountinfo" ]; then
      while IFS='	' read -r cg_mr_raw cg_mp_raw; do
        [ -n "$cg_mr_raw" ] && [ -n "$cg_mp_raw" ] || continue
        cg_mroot=$(cg_unescape "$cg_mr_raw")
        cg_mpoint=$(cg_unescape "$cg_mp_raw")
        if [ -n "${CRABBOX_TELEMETRY_CGROUP_ROOT:-}" ]; then cg_mpoint="$cg_root"; fi
        if cg_sub=$(cg_strip_mount_root "$cg_mroot" "$cg_rel"); then
          if [ -z "$cg_sub" ] || cg_safe_rel "$cg_sub"; then
            if cg_has_v2 "$cg_mpoint$cg_sub"; then
              cg_v2="$cg_mpoint$cg_sub"
              break
            fi
          fi
        fi
      done <<EOF_MI2
$(awk '{ for (i=1; i<=NF; i++) if ($i == "-") { if ($(i+1) == "cgroup2") print $4 "\t" $5; break } }' "$cg_mountinfo")
EOF_MI2
    else
      if [ "$cg_rel" = "/" ]; then
        cg_has_v2 "$cg_root" && cg_v2="$cg_root"
      elif cg_safe_rel "$cg_rel" && cg_has_v2 "$cg_root$cg_rel"; then
        cg_v2="$cg_root$cg_rel"
      fi
    fi
  fi
fi
if [ -z "$cg_v2" ] && [ ! -r "$cg_proc" ] && cg_has_v2 "$cg_root"; then
  cg_v2="$cg_root"
fi
has_v2_cpu=0
has_v2_mem=0
has_v2_pids=0
if [ -n "$cg_v2" ]; then
  [ -r "$cg_v2/cpu.max" ] && has_v2_cpu=1
  if [ -r "$cg_v2/memory.max" ] || [ -r "$cg_v2/memory.current" ]; then has_v2_mem=1; fi
  if [ -r "$cg_v2/pids.max" ] || [ -r "$cg_v2/pids.current" ]; then has_v2_pids=1; fi
fi
cg_v1_dir() {
  _ctrl="$1"
  _file="$2"
  _rel=""
  if [ -r "$cg_proc" ]; then
    _rel=$(awk -v c="$_ctrl" '{
      i = index($0, ":"); if (i == 0) next;
      rest = substr($0, i + 1);
      j = index(rest, ":"); if (j == 0) next;
      ctrls = substr(rest, 1, j - 1);
      path = substr(rest, j + 1);
      n = split(ctrls, a, ",");
      for (k = 1; k <= n; k++) if (a[k] == c) { print path; exit }
    }' "$cg_proc")
  fi
  if [ -r "$cg_mountinfo" ]; then
    _found=""
    while IFS='	' read -r _mr_raw _mp_raw; do
      [ -n "$_mr_raw" ] && [ -n "$_mp_raw" ] || continue
      _mroot=$(cg_unescape "$_mr_raw")
      _base=$(cg_unescape "$_mp_raw")
      if [ -n "${CRABBOX_TELEMETRY_CGROUP_ROOT:-}" ]; then
        _suffix="${_base#/sys/fs/cgroup}"
        _base="$cg_root$_suffix"
      fi
      if [ -n "$_rel" ]; then
        if _sub=$(cg_strip_mount_root "$_mroot" "$_rel"); then
          if [ -z "$_sub" ] || cg_safe_rel "$_sub"; then
            if [ -r "$_base$_sub/$_file" ]; then
              _found="$_base$_sub"
              break
            fi
          fi
        fi
      elif [ -r "$_base/$_file" ]; then
        _found="$_base"
        break
      fi
    done <<EOF_MI1
$(awk -v c="$_ctrl" '{
      for (i=1; i<=NF; i++) if ($i == "-") {
        if ($(i+1) == "cgroup") {
          n = split($(i+3), a, ",");
          for (k=1; k<=n; k++) if (a[k] == c) { print $4 "\t" $5; break }
        }
        break
      }
    }' "$cg_mountinfo")
EOF_MI1
    if [ -n "$_found" ]; then
      printf '%s' "$_found"
      return 0
    fi
    return 1
  fi
  _base=""
  for _cand in "$cg_root/$_ctrl" "$cg_root/$_ctrl,cpuacct" "$cg_root/cpuacct,$_ctrl"; do
    if [ -d "$_cand" ]; then _base="$_cand"; break; fi
  done
  [ -n "$_base" ] || return 1
  if [ -n "$_rel" ]; then
    if [ "$_rel" = "/" ]; then
      [ -r "$_base/$_file" ] && printf '%s' "$_base" && return 0
    elif cg_safe_rel "$_rel" && [ -r "$_base$_rel/$_file" ]; then
      printf '%s' "$_base$_rel"
      return 0
    fi
    return 1
  fi
  [ -r "$_base/$_file" ] && printf '%s' "$_base" && return 0
  return 1
}
cg_v1_cpu=""
cg_v1_mem=""
cg_v1_pids=""
if [ "$has_v2_cpu" -eq 0 ]; then
  cg_v1_cpu=$(cg_v1_dir cpu cpu.cfs_quota_us 2>/dev/null || true)
fi
if [ "$has_v2_mem" -eq 0 ]; then
  cg_v1_mem=$(cg_v1_dir memory memory.limit_in_bytes 2>/dev/null || cg_v1_dir memory memory.usage_in_bytes 2>/dev/null || true)
fi
if [ "$has_v2_pids" -eq 0 ]; then
  cg_v1_pids=$(cg_v1_dir pids pids.max 2>/dev/null || cg_v1_dir pids pids.current 2>/dev/null || true)
fi
has_v1=0
if [ -n "$cg_v1_cpu" ] || [ -n "$cg_v1_mem" ] || [ -n "$cg_v1_pids" ]; then has_v1=1; fi
if [ -n "$cg_v2" ] && [ "$has_v1" -eq 1 ]; then
  echo "cgroupVersion=hybrid"
elif [ -n "$cg_v2" ]; then
  echo "cgroupVersion=v2"
elif [ "$has_v1" -eq 1 ]; then
  echo "cgroupVersion=v1"
fi
if [ "$has_v2_cpu" -eq 1 ]; then
  awk '$1 ~ /^[0-9]+$/ && $2 ~ /^[0-9]+$/ && $1+0 > 0 && $2+0 > 0 { printf "cgroupCpuQuotaCores=%.4f\n", $1/$2; exit }' "$cg_v2/cpu.max"
elif [ -n "$cg_v1_cpu" ] && [ -r "$cg_v1_cpu/cpu.cfs_quota_us" ] && [ -r "$cg_v1_cpu/cpu.cfs_period_us" ]; then
  q=$(cat "$cg_v1_cpu/cpu.cfs_quota_us" 2>/dev/null)
  p=$(cat "$cg_v1_cpu/cpu.cfs_period_us" 2>/dev/null)
  awk -v q="$q" -v p="$p" 'BEGIN { if (q ~ /^[0-9]+$/ && p ~ /^[0-9]+$/ && q+0 > 0 && p+0 > 0) printf "cgroupCpuQuotaCores=%.4f\n", q/p }'
fi
if [ "$has_v2_mem" -eq 1 ]; then
  if [ -r "$cg_v2/memory.max" ]; then
    awk '$1 ~ /^[0-9]+$/ { print "cgroupMemoryMaxBytes="$1; exit }' "$cg_v2/memory.max"
  fi
  if [ -r "$cg_v2/memory.current" ]; then
    awk '$1 ~ /^[0-9]+$/ { print "cgroupMemoryUsedBytes="$1; exit }' "$cg_v2/memory.current"
  fi
elif [ -n "$cg_v1_mem" ]; then
  if [ -r "$cg_v1_mem/memory.limit_in_bytes" ]; then
    cg_bits="${CRABBOX_TELEMETRY_LONG_BIT:-$(getconf LONG_BIT 2>/dev/null || true)}"
    if [ -z "$cg_bits" ]; then
      case "$(uname -m 2>/dev/null || true)" in
        *64*) cg_bits=64 ;;
        *) cg_bits=32 ;;
      esac
    fi
    cg_page="${CRABBOX_TELEMETRY_PAGESIZE:-$(getconf PAGESIZE 2>/dev/null || echo 4096)}"
    awk -v bits="$cg_bits" -v page="$cg_page" '$1 ~ /^[0-9]+$/ {
      v = $1 + 0;
      if (v >= 9223372036853727232) exit;
      if (bits == 32 && (v == 8796093018112 || v >= (2147483647 * page - page))) exit;
      print "cgroupMemoryMaxBytes="$1;
      exit
    }' "$cg_v1_mem/memory.limit_in_bytes"
  fi
  if [ -r "$cg_v1_mem/memory.usage_in_bytes" ]; then
    awk '$1 ~ /^[0-9]+$/ { print "cgroupMemoryUsedBytes="$1; exit }' "$cg_v1_mem/memory.usage_in_bytes"
  fi
fi
if [ "$has_v2_pids" -eq 1 ]; then
  if [ -r "$cg_v2/pids.max" ]; then
    awk '$1 ~ /^[0-9]+$/ { print "cgroupPidMax="$1; exit }' "$cg_v2/pids.max"
  fi
  if [ -r "$cg_v2/pids.current" ]; then
    awk '$1 ~ /^[0-9]+$/ { print "cgroupPidCurrent="$1; exit }' "$cg_v2/pids.current"
  fi
elif [ -n "$cg_v1_pids" ]; then
  if [ -r "$cg_v1_pids/pids.max" ]; then
    awk '$1 ~ /^[0-9]+$/ { print "cgroupPidMax="$1; exit }' "$cg_v1_pids/pids.max"
  fi
  if [ -r "$cg_v1_pids/pids.current" ]; then
    awk '$1 ~ /^[0-9]+$/ { print "cgroupPidCurrent="$1; exit }' "$cg_v1_pids/pids.current"
  fi
fi`
}

func parseLeaseTelemetry(output string, capturedAt time.Time, source string) *LeaseTelemetry {
	telemetry := LeaseTelemetry{
		CapturedAt: capturedAt.Format(time.RFC3339),
		Source:     source,
	}
	hasMetric := false
	for _, line := range strings.Split(output, "\n") {
		key, raw, ok := strings.Cut(strings.TrimSpace(line), "=")
		if !ok || key == "" || raw == "" {
			continue
		}
		switch key {
		case "load1":
			hasMetric = setFloat(&telemetry.Load1, raw) || hasMetric
		case "load5":
			hasMetric = setFloat(&telemetry.Load5, raw) || hasMetric
		case "load15":
			hasMetric = setFloat(&telemetry.Load15, raw) || hasMetric
		case "cpuCount":
			hasMetric = setInt64(&telemetry.CPUCount, raw) || hasMetric
		case "memoryUsedBytes":
			hasMetric = setInt64(&telemetry.MemoryUsedBytes, raw) || hasMetric
		case "memoryTotalBytes":
			hasMetric = setInt64(&telemetry.MemoryTotalBytes, raw) || hasMetric
		case "memoryPercent":
			hasMetric = setFloat(&telemetry.MemoryPercent, raw) || hasMetric
		case "diskUsedBytes":
			hasMetric = setInt64(&telemetry.DiskUsedBytes, raw) || hasMetric
		case "diskTotalBytes":
			hasMetric = setInt64(&telemetry.DiskTotalBytes, raw) || hasMetric
		case "diskPercent":
			hasMetric = setFloat(&telemetry.DiskPercent, raw) || hasMetric
		case "uptimeSeconds":
			hasMetric = setInt64(&telemetry.UptimeSeconds, raw) || hasMetric
		case "cgroupVersion":
			if v := strings.TrimSpace(raw); v == "v1" || v == "v2" || v == "hybrid" {
				telemetry.CgroupVersion = v
			}
		case "cgroupCpuQuotaCores":
			hasMetric = setPositiveFloat(&telemetry.CgroupCPUQuotaCores, raw) || hasMetric
		case "cgroupMemoryMaxBytes":
			hasMetric = setNonNegativeInt64(&telemetry.CgroupMemoryMaxBytes, raw) || hasMetric
		case "cgroupMemoryUsedBytes":
			hasMetric = setInt64(&telemetry.CgroupMemoryUsedBytes, raw) || hasMetric
		case "cgroupPidMax":
			hasMetric = setNonNegativeInt64(&telemetry.CgroupPIDMax, raw) || hasMetric
		case "cgroupPidCurrent":
			hasMetric = setInt64(&telemetry.CgroupPIDCurrent, raw) || hasMetric
		}
	}
	if !hasMetric {
		return nil
	}
	return &telemetry
}

func setFloat(dst **float64, raw string) bool {
	value, err := strconv.ParseFloat(strings.TrimSpace(raw), 64)
	if err != nil || math.IsNaN(value) || math.IsInf(value, 0) || value < 0 {
		return false
	}
	*dst = &value
	return true
}

func setPositiveFloat(dst **float64, raw string) bool {
	value, err := strconv.ParseFloat(strings.TrimSpace(raw), 64)
	if err != nil || math.IsNaN(value) || math.IsInf(value, 0) || value <= 0 {
		return false
	}
	*dst = &value
	return true
}

func setInt64(dst **int64, raw string) bool {
	value, err := strconv.ParseFloat(strings.TrimSpace(raw), 64)
	if err != nil || math.IsNaN(value) || math.IsInf(value, 0) || value < 0 {
		return false
	}
	rounded := int64(value)
	*dst = &rounded
	return true
}

func setNonNegativeInt64(dst **int64, raw string) bool {
	value, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
	if err != nil || value < 0 {
		return false
	}
	*dst = &value
	return true
}

func leaseTelemetryStatusSummary(telemetry *LeaseTelemetry) string {
	if telemetry == nil {
		return ""
	}
	parts := []string{}
	if telemetry.Load1 != nil {
		parts = append(parts, fmt.Sprintf("load=%.2f", *telemetry.Load1))
	}
	if telemetry.MemoryUsedBytes != nil && telemetry.MemoryTotalBytes != nil {
		parts = append(parts, fmt.Sprintf("mem=%s/%s", formatBytesCompact(*telemetry.MemoryUsedBytes), formatBytesCompact(*telemetry.MemoryTotalBytes)))
	} else if telemetry.MemoryPercent != nil {
		parts = append(parts, fmt.Sprintf("mem=%.0f%%", *telemetry.MemoryPercent))
	}
	if telemetry.DiskUsedBytes != nil && telemetry.DiskTotalBytes != nil {
		parts = append(parts, fmt.Sprintf("disk=%s/%s", formatBytesCompact(*telemetry.DiskUsedBytes), formatBytesCompact(*telemetry.DiskTotalBytes)))
	} else if telemetry.DiskPercent != nil {
		parts = append(parts, fmt.Sprintf("disk=%.0f%%", *telemetry.DiskPercent))
	}
	if telemetry.UptimeSeconds != nil {
		parts = append(parts, fmt.Sprintf("uptime=%s", formatSecondsDuration(int(*telemetry.UptimeSeconds))))
	}
	if telemetry.CapturedAt != "" {
		parts = append(parts, "telemetry="+blank(idleForString(telemetry.CapturedAt, time.Now()), "now"))
	}
	return strings.Join(parts, " ")
}

func runTelemetrySummary(start, end *LeaseTelemetry, samples []*LeaseTelemetry) *RunTelemetrySummary {
	if start == nil && end == nil && len(samples) == 0 {
		return nil
	}
	return &RunTelemetrySummary{Start: start, End: end, Samples: samples}
}

func runTelemetryStatusSummary(telemetry *RunTelemetrySummary) string {
	if telemetry == nil {
		return ""
	}
	current := telemetry.End
	if current == nil {
		current = latestTelemetrySample(telemetry.Samples)
	}
	if current == nil {
		current = telemetry.Start
	}
	if current == nil {
		return ""
	}
	parts := []string{}
	if current.Load1 != nil {
		parts = append(parts, fmt.Sprintf("load=%.2f", *current.Load1))
	}
	if current.MemoryPercent != nil {
		parts = append(parts, fmt.Sprintf("mem=%.0f%%", *current.MemoryPercent))
	} else if current.MemoryUsedBytes != nil && current.MemoryTotalBytes != nil {
		parts = append(parts, fmt.Sprintf("mem=%s/%s", formatBytesCompact(*current.MemoryUsedBytes), formatBytesCompact(*current.MemoryTotalBytes)))
	}
	if current.DiskPercent != nil {
		parts = append(parts, fmt.Sprintf("disk=%.0f%%", *current.DiskPercent))
	}
	if delta := telemetryDeltaBytes(telemetry.Start, telemetry.End, "memory"); delta != "" {
		parts = append(parts, "mem_delta="+delta)
	}
	return strings.Join(parts, " ")
}

func latestTelemetrySample(samples []*LeaseTelemetry) *LeaseTelemetry {
	if len(samples) == 0 {
		return nil
	}
	return samples[len(samples)-1]
}

func telemetryDeltaBytes(start, end *LeaseTelemetry, metric string) string {
	if start == nil || end == nil {
		return ""
	}
	var left, right *int64
	switch metric {
	case "memory":
		left, right = start.MemoryUsedBytes, end.MemoryUsedBytes
	case "disk":
		left, right = start.DiskUsedBytes, end.DiskUsedBytes
	default:
		return ""
	}
	if left == nil || right == nil {
		return ""
	}
	delta := *right - *left
	if delta == 0 {
		return "0B"
	}
	prefix := "+"
	if delta < 0 {
		prefix = "-"
		delta = -delta
	}
	return prefix + formatBytesCompact(delta)
}

func formatBytesCompact(value int64) string {
	const unit = 1024
	if value < unit {
		return fmt.Sprintf("%dB", value)
	}
	f := float64(value)
	for _, suffix := range []string{"KiB", "MiB", "GiB", "TiB"} {
		f /= unit
		if f < unit {
			return fmt.Sprintf("%.1f%s", f, suffix)
		}
	}
	return fmt.Sprintf("%.1fPiB", f/unit)
}
