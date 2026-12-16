package cli

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net"
	"runtime"
	"strconv"
	"strings"
	"sync"
)

type serveRelayControlsKey struct{}
type serveRelayControlBypassKey struct{}

type serveRelayControl struct {
	leaseID string
	proxy   string
	path    string
	close   func() error
}

// An invocation owns its masters, including when the lease is kept. The outer
// master carries one relay session; workload and owner use separate inner SSH
// connections so a workload cannot hold up owner renewal or release.
type serveRelayControls struct {
	mu      sync.Mutex
	entries map[[32]byte]serveRelayControl
	retired map[string]bool
	closed  bool
}

func serveRelayControlsFromContext(ctx context.Context) *serveRelayControls {
	controls, _ := ctx.Value(serveRelayControlsKey{}).(*serveRelayControls)
	return controls
}

func usesServeJumpControl(target SSHTarget) bool {
	return target.SSHJump != nil && (target.SSHJump.useRelay || (target.SSHJump.Host != "" && target.SSHJump.Port > 0))
}

func serveRelayControlKey(target SSHTarget) [32]byte {
	var jumpHost, jumpPort, jumpKey, jumpAlias, jumpRelay string
	if target.SSHJump != nil {
		jumpHost = target.SSHJump.Host
		jumpPort = strconv.Itoa(target.SSHJump.Port)
		jumpKey = target.SSHJump.HostKey
		jumpAlias = target.SSHJump.HostKeyAlias
		jumpRelay = strconv.FormatBool(target.SSHJump.useRelay)
	}
	return sha256.Sum256([]byte(strings.Join([]string{
		target.Host, target.User, target.Port, target.Key, target.SSHHostKey,
		target.KnownHostsFile, target.HostKeyAlias, target.ProxyCommand,
		jumpHost, jumpPort, jumpKey, jumpAlias, jumpRelay, target.ChildEnv[serveRelayAuthEnv],
	}, "\x00")))
}

func prepareServeRelayControl(ctx context.Context, target SSHTarget) (SSHTarget, error) {
	controls := serveRelayControlsFromContext(ctx)
	if controls == nil || !usesServeJumpControl(target) || runtime.GOOS == "windows" ||
		ctx.Value(serveRelayControlBypassKey{}) == true || target.ownerControlPath != "" {
		return target, nil
	}
	if target.DisableHostKeyChecking || target.Key == "" || target.KnownHostsFile == "" ||
		target.SSHHostKey == "" || target.SSHJump.HostKey == "" || target.SSHJump.HostKeyAlias == "" || !IsCanonicalLeaseID(target.Host) {
		return target, fmt.Errorf("serve jump reuse requires pinned lease and front-door identities")
	}
	relay := usesServeRelay(target)
	if !relay && (net.ParseIP(target.SSHJump.Host) == nil || target.SSHJump.Port < 1 || target.SSHJump.Port > 65535) {
		return target, fmt.Errorf("serve jump reuse requires a valid front-door IPv4/IPv6 endpoint")
	}
	key := serveRelayControlKey(target)
	controls.mu.Lock()
	defer controls.mu.Unlock()
	if controls.closed || controls.retired[target.Host] {
		return target, fmt.Errorf("serve jump invocation has closed the lease connection")
	}
	if entry, ok := controls.entries[key]; ok {
		target.ProxyCommand, target.ownerControlPath = entry.proxy, entry.path
		return target, nil
	}
	var outerProxy string
	if relay {
		var err error
		outerProxy, err = prepareServeRelayProxy(&target)
		if err != nil {
			return target, err
		}
	}
	connectTimeout := relaySSHConnectTimeout("15", relay)
	jump := target.SSHJump
	outer := SSHTarget{
		Host: jump.Host, Port: strconv.Itoa(jump.Port), User: "crabbox",
		Key: target.Key, KnownHostsFile: target.KnownHostsFile,
		SSHHostKey: jump.HostKey, HostKeyAlias: jump.HostKeyAlias,
		FallbackPorts: []string{}, ProxyCommand: outerProxy,
		ChildEnv: target.ChildEnv, ChildEnvDenylist: target.ChildEnvDenylist,
		DiagnosticSecrets: target.DiagnosticSecrets,
	}
	outer, closeOuter, err := startSSHControlMaster(ctx, outer, connectTimeout, "1")
	if err != nil {
		return target, err
	}
	if outer.ownerControlPath == "" {
		return target, errors.Join(fmt.Errorf("serve front-door master did not start"), closeOuter())
	}
	proxy, err := sshJumpProxyCommand(&target, outer.ownerControlPath)
	if err != nil {
		return target, errors.Join(err, closeOuter())
	}
	target.ProxyCommand = proxy
	inner, closeInner, err := startSSHControlMaster(ctx, target, connectTimeout, "1")
	if err != nil {
		return target, errors.Join(err, closeOuter())
	}
	if inner.ownerControlPath == "" {
		return target, errors.Join(fmt.Errorf("serve lease master did not start"), closeInner(), closeOuter())
	}
	if controls.entries == nil {
		controls.entries = make(map[[32]byte]serveRelayControl)
	}
	controls.entries[key] = serveRelayControl{
		leaseID: target.Host, proxy: proxy, path: inner.ownerControlPath,
		close: func() error { return errors.Join(closeInner(), closeOuter()) },
	}
	target.ownerControlPath = inner.ownerControlPath
	return target, nil
}

func (c *serveRelayControls) closeLease(leaseID string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if leaseID == "" {
		c.closed = true
	} else {
		if c.retired == nil {
			c.retired = make(map[string]bool)
		}
		c.retired[leaseID] = true
	}
	var err error
	for key, entry := range c.entries {
		if leaseID == "" || entry.leaseID == leaseID {
			err = errors.Join(err, entry.close())
			delete(c.entries, key)
		}
	}
	return err
}

func closeServeRelayControls(ctx context.Context, leaseID string) error {
	if controls := serveRelayControlsFromContext(ctx); controls != nil {
		return controls.closeLease(leaseID)
	}
	return nil
}
