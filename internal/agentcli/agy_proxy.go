package agentcli

import (
	"errors"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/hoxiai/hoxi/internal/hoxipaths"
)

var ErrAgyProxyUnavailable = errors.New("Antigravity requires a working HTTPS proxy; CLI launch blocked")

// Presence is the setting. A read failure must never silently disable it.
func AgyStrictProxy() bool {
	_, err := os.Lstat(hoxipaths.Join("agy-strict-proxy"))
	return !os.IsNotExist(err)
}

func SetAgyStrictProxy(enabled bool) error {
	path := hoxipaths.Join("agy-strict-proxy")
	if enabled {
		return hoxipaths.WriteFileAtomic(path, []byte("1\n"), 0o600)
	}
	if err := os.Remove(path); !os.IsNotExist(err) {
		return err
	}
	return nil
}

// WithAgyProxy is used for both turns and background models/usage commands.
// A fresh OS snapshot avoids reusing a stale proxy after a network change.
// This is a launch guard, not a network sandbox for third party code.
func WithAgyProxy(env []string) ([]string, error) {
	return resolveAgyProxy(env, AgyStrictProxy(), queryOSSystemProxy, isProxyEndpointReachable, time.Sleep)
}

func resolveAgyProxy(env []string, strict bool, lookup func() systemProxyConfig, reachable func(string) bool, sleep func(time.Duration)) ([]string, error) {
	explicit := hasExplicitProxyEnv(env)
	if explicit && !strict {
		return ensureNoProxyEntries(env, loopbackNoProxyDefaults), nil
	}
	var out []string
	for attempt := 0; attempt < 2; attempt++ {
		if attempt != 0 {
			sleep(150 * time.Millisecond)
		}
		var cfg systemProxyConfig
		if !explicit {
			cfg = lookup()
		}
		checked := make(map[string]bool)
		probe := func(endpoint string) bool {
			if ok, seen := checked[endpoint]; seen {
				return ok
			}
			checked[endpoint] = reachable(endpoint)
			return checked[endpoint]
		}
		out = withResolvedSystemProxy(env, func() systemProxyConfig { return cfg }, probe)
		if !strict {
			if len(checked) == 0 || !hasDeadProxy(checked) {
				return out, nil
			}
			continue
		}
		// Go's ProxyFromEnvironment does not honor ALL_PROXY for HTTPS.
		// Do not infer a different proxy from HTTP_PROXY or override an
		// explicit selection with the OS proxy when it fails.
		endpoint := agyHTTPSProxy(out)
		u, err := url.Parse(endpoint)
		if err != nil || u.Hostname() == "" || (u.Scheme != "http" && u.Scheme != "https" && u.Scheme != "socks5" && u.Scheme != "socks5h") {
			continue
		}
		port, err := strconv.Atoi(u.Port())
		if err != nil || port < 1 || port > 65535 || !probe(endpoint) {
			continue
		}
		// Only loopback bypasses strict proxying, including local hooks/MCP.
		clean := make([]string, 0, len(out)+4)
		for _, kv := range out {
			name, _, _ := strings.Cut(kv, "=")
			if !strings.EqualFold(name, "HTTPS_PROXY") && !strings.EqualFold(name, "NO_PROXY") {
				clean = append(clean, kv)
			}
		}
		clean = append(clean, "HTTPS_PROXY="+endpoint, "https_proxy="+endpoint)
		return ensureNoProxyEntries(clean, loopbackNoProxyDefaults), nil
	}
	if strict {
		return nil, ErrAgyProxyUnavailable
	}
	return out, nil
}

func hasDeadProxy(checked map[string]bool) bool {
	for _, ok := range checked {
		if !ok {
			return true
		}
	}
	return false
}

func agyHTTPSProxy(env []string) string {
	var upper, lower string
	for _, kv := range env {
		key, value, _ := strings.Cut(kv, "=")
		switch key {
		case "HTTPS_PROXY":
			upper = value
		case "https_proxy":
			lower = value
		}
	}
	if upper != "" {
		return upper
	}
	return lower
}
