package cli

import (
	"path"
	"strconv"
)

// Keep one artifact per remote user in /tmp, plus a content-addressed copy in
// ~/.cache/crabbox-tools/crabbox-runtime/<sha256> when a donor mounts the
// persistent tools cache volume. Each invocation pins its own private inode in
// /tmp before SHA-256 verification, so replacement or concurrent leases sharing
// the tools volume cannot mutate an active run's control binary.
const nativeRuntimeCacheRootScript = `set -eu
umask 077
cache="/tmp/crabbox-runtime-cache-$(id -u)"
if [ ! -e "$cache" ] && [ ! -L "$cache" ]; then mkdir -m 700 -- "$cache" || [ -d "$cache" ]; fi
[ -d "$cache" ] && [ ! -L "$cache" ] && [ -O "$cache" ] && [ "$(stat -c %a -- "$cache")" = 700 ] || exit 74
`

func isLowerHex64(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

// Persistent tools-volume operations use dir_fd + O_NOFOLLOW + O_NONBLOCK + fstat/fchmod
// via python3 so concurrent leases sharing ~/.cache/crabbox-tools cannot redirect chmod
// via symlinks or block the probe with a FIFO.
const nativeRuntimeToolsHelperPython = `
import errno, hashlib, os, stat, sys

mode, home, sha, size_s, nonce, dst_or_src = sys.argv[1:7]
expected_size = int(size_s)
euid = os.geteuid()
if not home or len(sha) != 64:
    sys.exit(1)

def open_dir_nofollow(parent_fd, name, create_0700=False, require_0700=False):
    flags = os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW
    try:
        fd = os.open(name, flags, dir_fd=parent_fd)
    except FileNotFoundError:
        if not create_0700:
            return None
        try:
            os.mkdir(name, 0o700, dir_fd=parent_fd)
        except FileExistsError:
            pass
        fd = os.open(name, flags, dir_fd=parent_fd)
    st = os.fstat(fd)
    if (not stat.S_ISDIR(st.st_mode) or st.st_uid != euid or
            (require_0700 and ((stat.S_IMODE(st.st_mode) & ~stat.S_ISGID) != 0o700))):
        os.close(fd)
        return None
    return fd

def open_tools_cache(create_sub=False):
    fds = []
    rfd = None
    try:
        hfd = os.open(home, os.O_RDONLY | os.O_DIRECTORY)
        fds.append(hfd)
        cfd = open_dir_nofollow(hfd, ".cache")
        if cfd is None:
            return None
        fds.append(cfd)
        tfd = open_dir_nofollow(cfd, "crabbox-tools")
        if tfd is None:
            return None
        fds.append(tfd)
        rfd = open_dir_nofollow(tfd, "crabbox-runtime", create_sub, True)
        return rfd
    except OSError:
        return None
    finally:
        for fd in fds:
            try:
                os.close(fd)
            except OSError:
                pass

if mode == "probe":
    dst_dir = dst_or_src
    rfd = open_tools_cache(create_sub=False)
    if rfd is None:
        sys.exit(1)
    src_fd = dst_fd = -1
    part_path = os.path.join(dst_dir, "crabbox.part")
    final_path = os.path.join(dst_dir, "crabbox")
    try:
        src_fd = os.open(sha, os.O_RDONLY | os.O_NONBLOCK | os.O_NOFOLLOW, dir_fd=rfd)
        st = os.fstat(src_fd)
        if not stat.S_ISREG(st.st_mode) or st.st_uid != euid:
            sys.exit(1)
        if expected_size > 0 and st.st_size != expected_size:
            sys.exit(1)
        max_bytes = expected_size if expected_size > 0 else (64 * 1024 * 1024)
        dst_fd = os.open(part_path, os.O_CREAT | os.O_EXCL | os.O_WRONLY | os.O_NOFOLLOW, 0o500)
        os.fchmod(dst_fd, 0o500)
        h = hashlib.sha256()
        total = 0
        while True:
            chunk = os.read(src_fd, 262144)
            if not chunk:
                break
            total += len(chunk)
            if total > max_bytes:
                sys.exit(1)
            h.update(chunk)
            view = memoryview(chunk)
            while view:
                n = os.write(dst_fd, view)
                view = view[n:]
        if expected_size > 0 and total != expected_size:
            sys.exit(1)
        if h.hexdigest() != sha:
            sys.exit(1)
        os.close(dst_fd)
        dst_fd = -1
        os.replace(part_path, final_path)
    except OSError:
        sys.exit(1)
    finally:
        for fd in (src_fd, dst_fd, rfd):
            if fd >= 0:
                try:
                    os.close(fd)
                except OSError:
                    pass
        if os.path.lexists(part_path):
            try:
                os.unlink(part_path)
            except OSError:
                pass
    sys.exit(0)

if mode == "publish":
    src_path = dst_or_src
    rfd = open_tools_cache(create_sub=True)
    if rfd is None:
        sys.exit(0)
    part_name = ".part." + nonce
    src_fd = dst_fd = -1
    created = False
    try:
        src_fd = os.open(src_path, os.O_RDONLY | os.O_NOFOLLOW)
        st = os.fstat(src_fd)
        if not stat.S_ISREG(st.st_mode) or st.st_uid != euid:
            sys.exit(0)
        dst_fd = os.open(part_name, os.O_CREAT | os.O_EXCL | os.O_WRONLY | os.O_NOFOLLOW, 0o500, dir_fd=rfd)
        created = True
        os.fchmod(dst_fd, 0o500)
        while True:
            chunk = os.read(src_fd, 262144)
            if not chunk:
                break
            view = memoryview(chunk)
            while view:
                n = os.write(dst_fd, view)
                view = view[n:]
        os.close(dst_fd)
        dst_fd = -1
        os.replace(part_name, sha, src_dir_fd=rfd, dst_dir_fd=rfd)
        created = False
        # Bound shared-volume retention to at most 2 content-addressed binaries
        # (current + 1 concurrent/previous client version); active runs use private copies in /tmp.
        entries = []
        for entry in os.listdir(rfd):
            if entry == sha or len(entry) != 64:
                continue
            try:
                int(entry, 16)
                est = os.lstat(entry, dir_fd=rfd)
                entries.append((est.st_mtime, entry))
            except (ValueError, OSError):
                continue
        entries.sort(reverse=True)
        for _, old_entry in entries[1:]:
            try:
                os.unlink(old_entry, dir_fd=rfd)
            except OSError:
                pass
    except OSError:
        pass
    finally:
        for fd in (src_fd, dst_fd):
            if fd >= 0:
                try:
                    os.close(fd)
                except OSError:
                    pass
        if created:
            try:
                os.unlink(part_name, dir_fd=rfd)
            except OSError:
                pass
        try:
            os.close(rfd)
        except OSError:
            pass
    sys.exit(0)
`

func nativeRuntimeCacheProbeScript(r *remoteNativeRuntime) string {
	directory := shellQuote(path.Dir(r.path))
	sha := r.identity.SHA256
	toolsProbe := ""
	if isLowerHex64(sha) {
		toolsProbe = `if [ -n "${HOME:-}" ] && command -v python3 >/dev/null 2>&1; then
  mkdir -m 700 -- "$directory" || exit 74
  printf %s ` + shellQuote(r.nonce) + ` >"$directory/.nonce"
  if python3 -I - probe "${HOME}" ` + shellQuote(sha) + ` ` + shellQuote(strconv.FormatInt(r.identity.Size, 10)) + ` ` + shellQuote(r.nonce) + ` "$directory" <<'CBX_TOOLS_CACHE_PY' 2>/dev/null` + nativeRuntimeToolsHelperPython + `CBX_TOOLS_CACHE_PY
  then
    if ln -- "$directory/crabbox" "$directory/cache.part" 2>/dev/null; then
      mv -fT -- "$directory/cache.part" "$cache/artifact" 2>/dev/null || rm -f -- "$directory/cache.part"
    fi
    ` + r.command("identity") + `
    exit $?
  fi
  ` + nativeRuntimeRemoveScript(r.nonce) + `
fi
`
	}
	return nativeRuntimeCacheRootScript + `miss() { printf 'CBX-CACHE-MISS\n'; exit 0; }
directory=` + directory + `
if [ -f "$cache/artifact" ] && [ ! -L "$cache/artifact" ] && [ -O "$cache/artifact" ]; then
  mkdir -m 700 -- "$directory" || exit 74
  printf %s ` + shellQuote(r.nonce) + ` >"$directory/.nonce"
  if ln -- "$cache/artifact" "$directory/crabbox" &&
     [ -f "$directory/crabbox" ] && [ ! -L "$directory/crabbox" ] && [ -O "$directory/crabbox" ] &&
     [ "$(stat -c %a -- "$directory/crabbox")" = 500 ]; then
    digest=
    if command -v sha256sum >/dev/null 2>&1; then digest=$(sha256sum -- "$directory/crabbox")
    elif command -v shasum >/dev/null 2>&1; then digest=$(shasum -a 256 -- "$directory/crabbox"); fi
    if [ "${digest%% *}" = ` + shellQuote(sha) + ` ]; then
      ` + r.command("identity") + `
      exit $?
    fi
  fi
  ` + nativeRuntimeRemoveScript(r.nonce) + `
fi
` + toolsProbe + `miss
`
}

func nativeRuntimeCachePublishScript(r *remoteNativeRuntime) string {
	toolsPublish := ""
	if isLowerHex64(r.identity.SHA256) {
		toolsPublish = `if [ -n "${HOME:-}" ] && command -v python3 >/dev/null 2>&1; then
  python3 -I - publish "${HOME}" ` + shellQuote(r.identity.SHA256) + ` ` + shellQuote(strconv.FormatInt(r.identity.Size, 10)) + ` ` + shellQuote(r.nonce) + ` ` + shellQuote(r.path) + ` <<'CBX_TOOLS_CACHE_PY' 2>/dev/null || true` + nativeRuntimeToolsHelperPython + `CBX_TOOLS_CACHE_PY
fi
`
	}
	return nativeRuntimeCacheRootScript +
		"ln -- " + shellQuote(r.path) + " " + shellQuote(path.Dir(r.path)+"/cache.part") + "\n" +
		"mv -fT -- " + shellQuote(path.Dir(r.path)+"/cache.part") + " \"$cache/artifact\"\n" +
		toolsPublish
}
