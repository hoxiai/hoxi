package gateway

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hoxiai/hoxi/internal/agentcli"
)

func TestAgyChannelGeminiRoute(t *testing.T) {
	for _, name := range []string{"gemini.exe", "agy.exe"} {
		bin := filepath.Join(t.TempDir(), name)
		if err := os.WriteFile(bin, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		t.Setenv("GEMINI_BIN", bin)
		w := httptest.NewRecorder()
		(&Gateway{}).handleAgyChannel(w, httptest.NewRequest("GET", "/api/hoxi/runner/agy-channel?geminiModel=auto", nil))
		var status struct {
			UsesAgy *bool `json:"usesAgy"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &status); err != nil || status.UsesAgy == nil || *status.UsesAgy != (name == "agy.exe") {
			t.Fatalf("%s: %s", name, w.Body.String())
		}
	}
}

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
	}
	request("GET", "", true, 403)
	request("PUT", `{"strictProxy":true}`, true, 403)
	request("PATCH", "", false, 405)
	for _, bad := range []string{`{}`, `{"reset":false}`, `{"strictProxy":true,"reset":true}`, `{"strictProxy":true} {}`, `{"proxy":"local"}`} {
		request("PUT", bad, false, 400)
	}
	if agentcli.AgyStrictProxy() {
		t.Fatal("unexpected enable")
	}
	request("PUT", `{"strictProxy":true}`, false, 200)
	request("PUT", `{"reset":true}`, false, 200)
	if !agentcli.AgyStrictProxy() {
		t.Fatal("expected marker")
	}
	request("PUT", `{"strictProxy":false}`, false, 200)
	if agentcli.AgyStrictProxy() {
		t.Fatal("marker still present")
	}
}
