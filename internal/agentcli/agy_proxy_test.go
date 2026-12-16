package agentcli

import (
	"errors"
	"testing"
	"time"
)

func TestAgyProxyGuard(t *testing.T) {
	t.Parallel()
	const dead = "http://127.0.0.1:3000"
	const good = "http://127.0.0.1:3001"
	probe := func(s string) bool { return s == good }
	for _, strict := range []bool{true, false} {
		lookups, waits := 0, 0
		got, err := resolveAgyProxy(nil, strict, func() systemProxyConfig {
			lookups++
			if lookups == 1 {
				return systemProxyConfig{HTTPSProxy: dead}
			}
			return systemProxyConfig{HTTPSProxy: good}
		}, probe, func(time.Duration) { waits++ })
		if err != nil || waits != 1 || lookups != 2 || agyHTTPSProxy(got) != good {
			t.Fatalf("strict %v did not refresh stale OS configuration: %v", strict, err)
		}
	}
	empty := func() systemProxyConfig { return systemProxyConfig{} }
	for _, env := range [][]string{nil, {"HTTP_PROXY=" + good}, {"ALL_PROXY=" + good}, {"HTTPS_PROXY=" + dead}, {"HTTPS_PROXY=invalid"}} {
		got, err := resolveAgyProxy(env, true, empty, probe, func(time.Duration) {})
		if got != nil || !errors.Is(err, ErrAgyProxyUnavailable) {
			t.Fatal("strict proxy failed open")
		}
	}
	got, err := resolveAgyProxy([]string{"NO_PROXY=*", "https_proxy=" + good}, true, empty, probe, func(time.Duration) {})
	vars := envMapForTest(got)
	if err != nil || vars["HTTPS_PROXY"] != good || vars["NO_PROXY"] != "127.0.0.1,localhost,::1" || vars["no_proxy"] != vars["NO_PROXY"] {
		t.Fatal("strict loopback exclusions")
	}
	if _, err := resolveAgyProxy(nil, false, empty, probe, func(time.Duration) { t.Fatal("unconfigured proxy should not sleep") }); err != nil {
		t.Fatal(err)
	}
}
