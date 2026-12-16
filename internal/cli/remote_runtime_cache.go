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

func nativeRuntimeCacheProbeScript(r *remoteNativeRuntime) string {
	directory := shellQuote(path.Dir(r.path))
	sha := r.identity.SHA256
	toolsProbe := ""
	if isLowerHex64(sha) {
		sizeCheck := ""
		if r.identity.Size > 0 {
			sizeCheck = ` && [ "$(stat -c %s -- "$tools_art" 2>/dev/null || echo -1)" = ` + shellQuote(strconv.FormatInt(r.identity.Size, 10)) + ` ]`
		}
		toolsProbe = `tools_root="${HOME:-}/.cache/crabbox-tools"
tools_cache="$tools_root/crabbox-runtime"
tools_art="$tools_cache/` + sha + `"
if [ -n "${HOME:-}" ] && [ ! -L "${HOME}/.cache" ] &&
   [ -d "$tools_root" ] && [ ! -L "$tools_root" ] && [ -O "$tools_root" ] &&
   [ -d "$tools_cache" ] && [ ! -L "$tools_cache" ] && [ -O "$tools_cache" ] &&
   [ "$(stat -c %a -- "$tools_cache")" = 700 ] &&
   [ -f "$tools_art" ] && [ ! -L "$tools_art" ] && [ -O "$tools_art" ]` + sizeCheck + `; then
  mkdir -m 700 -- "$directory" || exit 74
  printf %s ` + shellQuote(r.nonce) + ` >"$directory/.nonce"
  if cp -P -- "$tools_art" "$directory/crabbox.part" 2>/dev/null &&
     [ -f "$directory/crabbox.part" ] && [ ! -L "$directory/crabbox.part" ] && [ -O "$directory/crabbox.part" ] &&
     chmod 500 -- "$directory/crabbox.part" &&
     mv -fT -- "$directory/crabbox.part" "$directory/crabbox"; then
    digest=
    if command -v sha256sum >/dev/null 2>&1; then digest=$(sha256sum -- "$directory/crabbox")
    elif command -v shasum >/dev/null 2>&1; then digest=$(shasum -a 256 -- "$directory/crabbox"); fi
    if [ "${digest%% *}" = ` + shellQuote(sha) + ` ]; then
      if ln -- "$directory/crabbox" "$directory/cache.part" 2>/dev/null; then
        mv -fT -- "$directory/cache.part" "$cache/artifact" 2>/dev/null || rm -f -- "$directory/cache.part"
      fi
      ` + r.command("identity") + `
      exit $?
    fi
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
		toolsPublish = `tools_root="${HOME:-}/.cache/crabbox-tools"
if [ -n "${HOME:-}" ] && [ ! -L "${HOME}/.cache" ] &&
   [ -d "$tools_root" ] && [ ! -L "$tools_root" ] && [ -O "$tools_root" ]; then
  tools_cache="$tools_root/crabbox-runtime"
  if [ ! -e "$tools_cache" ] && [ ! -L "$tools_cache" ]; then mkdir -m 700 -- "$tools_cache" 2>/dev/null || true; fi
  if [ -d "$tools_cache" ] && [ ! -L "$tools_cache" ] && [ -O "$tools_cache" ] &&
     [ "$(stat -c %a -- "$tools_cache")" = 700 ]; then
    tools_part="$tools_cache/.part."` + shellQuote(r.nonce) + `
    tools_art="$tools_cache/` + r.identity.SHA256 + `"
    if cp -P -- ` + shellQuote(r.path) + ` "$tools_part" 2>/dev/null &&
       chmod 500 -- "$tools_part" 2>/dev/null &&
       mv -fT -- "$tools_part" "$tools_art" 2>/dev/null; then
      :
    else
      rm -f -- "$tools_part" 2>/dev/null || true
    fi
  fi
fi
`
	}
	return nativeRuntimeCacheRootScript +
		"ln -- " + shellQuote(r.path) + " " + shellQuote(path.Dir(r.path)+"/cache.part") + "\n" +
		"mv -fT -- " + shellQuote(path.Dir(r.path)+"/cache.part") + " \"$cache/artifact\"\n" +
		toolsPublish
}
