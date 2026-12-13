package auth

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestOptionalAccountRoutesAbsent(t *testing.T) {
	s := testService(t, func(http.ResponseWriter, *http.Request) { t.Error("unexpected request") })
	s.current = &StoredAuth{DeviceToken: "test"}
	for method, route := range map[string]string{"GET": "member", "POST": "checkin"} {
		r := httptest.NewRequest(method, "/api/hoxi/auth/"+route, strings.NewReader(`{}`))
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		NewHTTPHandler(s).ServeHTTP(w, r)
		if w.Code != http.StatusNotFound {
			t.Fatalf("%s unexpectedly enabled: %d", route, w.Code)
		}
	}
}

func TestAccountActionFixedResource(t *testing.T) {
	var hits atomic.Int32
	s := testService(t, func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		body, _ := io.ReadAll(r.Body)
		if r.Method != "POST" || r.URL.RequestURI() != "/api/hoxi/test/action" || string(body) != "{}" ||
			r.Header.Get("Authorization") != "Bearer device" || r.Header.Get("Cookie") != "" || r.Header.Get("X-Hoxi-Account-Revision") != "" {
			t.Error("local request fields escaped the action boundary")
		}
		http.Redirect(w, r, "/redirect", http.StatusTemporaryRedirect)
	})
	request := func(handler http.Handler, want int) {
		t.Helper()
		r := httptest.NewRequest("POST", "/local?debug=true", strings.NewReader(`{"target":"other"}`))
		r.Header.Set("Authorization", "Bearer local")
		r.Header.Set("Cookie", "test=local")
		r.Header.Set("X-Hoxi-Account-Revision", s.Snapshot().AccountRevision)
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != want {
			t.Errorf("got %d, want %d", w.Code, want)
		}
	}
	action := s.AccountAction("POST", "/api/hoxi/test/action")
	request(action, http.StatusUnauthorized)
	s.current = &StoredAuth{DeviceToken: "device"}
	for _, path := range []string{"https://other.invalid", "//other.invalid/path", "/api/hoxi/../test", "/api/hoxi/a%2fb", "/api/hoxi/a?q=b"} {
		request(s.AccountAction("POST", path), http.StatusNotFound)
	}
	request(s.AccountAction("DELETE", "/api/hoxi/test"), http.StatusNotFound)
	request(action, http.StatusBadGateway)
	if hits.Load() != 1 {
		t.Fatalf("expected only one upstream call, got %d", hits.Load())
	}
}

func TestAccountActionRefusesOtherWindowSnapshot(t *testing.T) {
	s := testService(t, func(http.ResponseWriter, *http.Request) { t.Error("unexpected signed request") })
	s.current = &StoredAuth{DeviceToken: "first", User: UserProfile{ID: 1}}
	old := s.Snapshot().AccountRevision
	s.current = &StoredAuth{DeviceToken: "second", User: UserProfile{ID: 2}}
	s.generation++
	current := s.Snapshot().AccountRevision
	if old == current || current == "" || strings.Contains(current, "second") {
		t.Fatal("invalid account revision")
	}
	for _, method := range []string{"GET", "POST"} {
		for _, values := range [][]string{nil, {old}, {current, old}} {
			r := httptest.NewRequest(method, "/local", nil)
			r.Header.Set("Content-Type", "application/json")
			for _, value := range values {
				r.Header.Add("X-Hoxi-Account-Revision", value)
			}
			w := httptest.NewRecorder()
			s.AccountAction(method, "/api/hoxi/test").ServeHTTP(w, r)
			if w.Code != http.StatusConflict || s.CurrentDeviceToken() != "second" {
				t.Fatalf("%s: unexpected status %d or credential change", method, w.Code)
			}
		}
	}
}

func TestAccountActionRejectsInvalidResponses(t *testing.T) {
	for name, body := range map[string]string{
		"empty": "", "null": "null", "array": "[]", "trailing": `{"private":true}{}`,
		"oversize": `{"private":true}` + strings.Repeat(" ", 1<<20),
	} {
		t.Run(name, func(t *testing.T) {
			s := testService(t, func(w http.ResponseWriter, _ *http.Request) {
				_, _ = io.WriteString(w, body)
			})
			s.current = &StoredAuth{DeviceToken: "device"}
			w := httptest.NewRecorder()
			r := httptest.NewRequest("GET", "/local", nil)
			r.Header.Set("X-Hoxi-Account-Revision", s.Snapshot().AccountRevision)
			s.AccountAction("GET", "/api/hoxi/test").ServeHTTP(w, r)
			if w.Code != http.StatusBadGateway || strings.Contains(w.Body.String(), "private") {
				t.Fatalf("invalid response forwarded: %d %s", w.Code, w.Body.String())
			}
		})
	}
}

func TestAccountActionRejectsStaleSuccessAndStaleUnauthorized(t *testing.T) {
	for _, code := range []int{http.StatusOK, http.StatusUnauthorized} {
		t.Run(http.StatusText(code), func(t *testing.T) {
			var s *Service
			s = testService(t, func(w http.ResponseWriter, r *http.Request) {
				s.SetServerBaseURL("https://changed.invalid")
				w.WriteHeader(code)
				_, _ = io.WriteString(w, `{"private":"previous account"}`)
			})
			s.current = &StoredAuth{DeviceToken: "device"}
			w := httptest.NewRecorder()
			r := httptest.NewRequest("GET", "/local", nil)
			r.Header.Set("X-Hoxi-Account-Revision", s.Snapshot().AccountRevision)
			s.AccountAction("GET", "/api/hoxi/test").ServeHTTP(w, r)
			if w.Code != http.StatusConflict || strings.Contains(w.Body.String(), "previous account") {
				t.Fatalf("stale response: %d %s", w.Code, w.Body.String())
			}
		})
	}
}
