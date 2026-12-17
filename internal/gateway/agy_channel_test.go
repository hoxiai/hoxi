package gateway

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/hoxiai/hoxi/internal/agentcli"
)

func TestAgyChannelDesktopOnly(t *testing.T) {
	t.Setenv("HOXI_HOME", t.TempDir())
	g := &Gateway{}
	request := func(method, body string, remote bool, want int) {
		t.Helper()
		r := httptest.NewRequest(method, "/api/hoxi/runner/agy-channel", strings.NewReader(body))
		if remote {
			r = r.WithContext(context.WithValue(r.Context(), remoteSourceKey{}, "tunnel"))
		}
		w := httptest.NewRecorder()
		g.handleAgyChannel(w, r)
		if w.Code != want {
			t.Fatalf("%s: %d %s", body, w.Code, w.Body)
		}
		if want == 200 {
			var status map[string]any
			if err := json.Unmarshal(w.Body.Bytes(), &status); err != nil || len(status) != 1 || status["strictProxy"] != agentcli.AgyStrictProxy() {
				t.Fatalf("expected only the proxy setting: %s", w.Body)
			}
		}
	}
	request("GET", "", true, 403)
	request("PUT", `{"strictProxy":true}`, true, 403)
	request("PATCH", "", false, 405)
	for _, bad := range []string{`{}`, `{"reset":true}`, `{"reset":false}`, `{"strictProxy":true,"reset":true}`, `{"strictProxy":true} {}`, `{"proxy":"local"}`} {
		request("PUT", bad, false, 400)
	}
	if agentcli.AgyStrictProxy() {
		t.Fatal("unexpected enable")
	}
	request("PUT", `{"strictProxy":true}`, false, 200)
	request("GET", "", false, 200)
	if !agentcli.AgyStrictProxy() {
		t.Fatal("expected marker")
	}
	request("PUT", `{"strictProxy":false}`, false, 200)
	if agentcli.AgyStrictProxy() {
		t.Fatal("marker still present")
	}
}
