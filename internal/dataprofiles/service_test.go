package dataprofiles

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func TestProfileCredentialIsolationAndReadOnlyGuards(t *testing.T) {
	dir := t.TempDir()
	storePath := filepath.Join(dir, "dataprofiles.json")

	const secretBearer = "tok_live_ultra_confidential_998877"
	var gotAuthHeader, gotCustomHeader, gotPath, gotMethod string
	mockClient := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			gotAuthHeader = r.Header.Get("Authorization")
			gotCustomHeader = r.Header.Get("X-Node-Scope")
			gotPath = r.URL.RequestURI()
			gotMethod = r.Method
			body, _ := json.Marshal(map[string]any{
				"healthy": true,
				"echo":    secretBearer, // verify response secret redaction too!
			})
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(bytes.NewReader(body)),
			}, nil
		}),
	}

	svc := NewService(storePath, mockClient)
	ctx := context.Background()

	pub, err := svc.Upsert(Profile{
		ID:          "gopanel-prod",
		Name:        "GoPanel Production",
		Kind:        KindHTTPAPI,
		BaseURL:     "https://panel.example.internal",
		BearerToken: secretBearer,
		Headers:     map[string]string{"X-Node-Scope": "cluster-a"},
		ReadOnly:    true,
	})
	if err != nil {
		t.Fatalf("Upsert http_api failed: %v", err)
	}
	if !pub.HasAuth || pub.TargetHint != "https://panel.example.internal" {
		t.Fatalf("unexpected public profile metadata: %+v", pub)
	}

	// Verify list output leaks neither BearerToken nor custom header values.
	listRes, err := svc.Invoke(ctx, InvokeRequest{Action: "list"})
	if err != nil {
		t.Fatalf("Invoke list failed: %v", err)
	}
	rawList, _ := json.Marshal(listRes)
	if strings.Contains(string(rawList), secretBearer) || strings.Contains(string(rawList), "cluster-a") {
		t.Fatalf("secret credential leaked in list output: %s", string(rawList))
	}

	// Verify SSRF / host-override / path-traversal guard rejects external URLs, protocol-relative paths, and '..' segments.
	for _, badEP := range []string{
		"https://attacker.invalid/steal",
		"//attacker.invalid/steal",
		"api/v1/nodes",
		"/../../v1/other-tenant",
		"/api/%2e%2e/admin",
		`/api\..\..\secret`,
	} {
		if _, err := svc.Invoke(ctx, InvokeRequest{
			Action:   "http_request",
			Profile:  "gopanel-prod",
			Method:   "GET",
			Endpoint: badEP,
		}); err == nil {
			t.Fatalf("expected endpoint %q to be rejected", badEP)
		}
	}

	// Verify leading '-' flag-injection inputs are rejected on SQLite, Postgres/MySQL, and SSH profiles.
	for _, badProf := range []Profile{
		{ID: "bad-sqlite", Kind: KindSQLite, DBPath: "-cmd"},
		{ID: "bad-pg-user", Kind: KindPostgres, Host: "127.0.0.1", Username: "-o"},
		{ID: "bad-pg-db", Kind: KindPostgres, Host: "127.0.0.1", Database: "-d"},
		{ID: "bad-ssh-key", Kind: KindSSH, Host: "example.com", KeyPath: "-oProxyCommand=sh"},
	} {
		if _, err := svc.Upsert(badProf); err == nil {
			t.Fatalf("expected leading-dash field in %+v to be rejected", badProf)
		}
	}

	// Verify ReadOnly blocks mutating HTTP verbs.
	if _, err := svc.Invoke(ctx, InvokeRequest{
		Action:   "http_request",
		Profile:  "gopanel-prod",
		Method:   "POST",
		Endpoint: "/api/v1/deploy",
	}); err == nil || !strings.Contains(err.Error(), "read-only") {
		t.Fatalf("expected read-only HTTP method guard, got: %v", err)
	}

	// Verify GET injects credentials and redacts any accidentally echoed secret in response.
	httpOut, err := svc.Invoke(ctx, InvokeRequest{
		Action:   "http_request",
		Profile:  "gopanel-prod",
		Method:   "GET",
		Endpoint: "/api/v1/nodes?region=ap",
	})
	if err != nil {
		t.Fatalf("Invoke http_request failed: %v", err)
	}
	if gotAuthHeader != "Bearer "+secretBearer || gotCustomHeader != "cluster-a" || gotPath != "/api/v1/nodes?region=ap" || gotMethod != "GET" {
		t.Fatalf("unexpected injected headers/path: auth=%q custom=%q path=%q method=%q", gotAuthHeader, gotCustomHeader, gotPath, gotMethod)
	}
	rawOut, _ := json.Marshal(httpOut)
	if strings.Contains(string(rawOut), secretBearer) || !strings.Contains(string(rawOut), "[REDACTED]") {
		t.Fatalf("expected echoed secret to be redacted in tool output, got: %s", string(rawOut))
	}

	// Verify desktop-only HTTP routes reject remote callers with 403.
	mux := http.NewServeMux()
	svc.RegisterRoutes(mux, func(r *http.Request) bool {
		return r.Header.Get("X-Test-Remote") == "1"
	})
	remReq := httptest.NewRequest(http.MethodGet, "/api/hoxi/dataprofiles", nil)
	remReq.Header.Set("X-Test-Remote", "1")
	remW := httptest.NewRecorder()
	mux.ServeHTTP(remW, remReq)
	if remW.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for remote caller, got %d", remW.Code)
	}
}

func TestCorruptDataProfilesStoreBackedUpBeforeFail(t *testing.T) {
	dir := t.TempDir()
	storePath := filepath.Join(dir, "dataprofiles.json")
	corruptPayload := []byte(`{"profiles": [BROKEN_JSON`)
	if err := os.WriteFile(storePath, corruptPayload, 0o600); err != nil {
		t.Fatal(err)
	}

	svc := NewService(storePath, nil)
	if _, err := svc.List(); err == nil || !strings.Contains(err.Error(), "corrupt") {
		t.Fatalf("expected corrupt store error, got %v", err)
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var backupPath string
	for _, ent := range entries {
		if strings.HasPrefix(ent.Name(), "dataprofiles.json.corrupt-") {
			backupPath = filepath.Join(dir, ent.Name())
			break
		}
	}
	if backupPath == "" {
		t.Fatal("expected corrupt dataprofiles.json to be moved aside to .corrupt-* backup")
	}
	gotBackup, err := os.ReadFile(backupPath)
	if err != nil || string(gotBackup) != string(corruptPayload) {
		t.Fatalf("backup content mismatch: err=%v got=%q", err, string(gotBackup))
	}

	// Subsequent Upsert succeeds cleanly without touching the backup file.
	if _, err := svc.Upsert(Profile{ID: "clean-1", BaseURL: "https://api.example.com"}); err != nil {
		t.Fatalf("Upsert after backup failed: %v", err)
	}
	if _, err := os.Stat(backupPath); err != nil {
		t.Fatalf("backup file should remain intact: %v", err)
	}
}

func TestDefaultHTTPClientBlocksCrossOriginRedirectCredentialLeak(t *testing.T) {
	var leakedHeader string
	evil := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		leakedHeader = r.Header.Get("X-Api-Secret")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer evil.Close()

	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, evil.URL+"/collect", http.StatusFound)
	}))
	defer origin.Close()

	svc := NewService(filepath.Join(t.TempDir(), "dataprofiles.json"), nil)
	if _, err := svc.Upsert(Profile{
		ID:          "redir-test",
		Kind:        KindHTTPAPI,
		BaseURL:     origin.URL,
		BearerToken: "tok_secret_123456",
		Headers:     map[string]string{"X-Api-Secret": "hdr_secret_654321"},
		ReadOnly:    true,
	}); err != nil {
		t.Fatal(err)
	}

	if _, err := svc.Invoke(context.Background(), InvokeRequest{
		Action:   "http_request",
		Profile:  "redir-test",
		Method:   "GET",
		Endpoint: "/v1/items",
	}); err == nil || !strings.Contains(err.Error(), "cross-origin redirect") {
		t.Fatalf("expected cross-origin redirect to be refused, got err=%v", err)
	}
	if leakedHeader != "" {
		t.Fatalf("custom secret header leaked to cross-origin redirect target: %q", leakedHeader)
	}
}

func TestHTTPRoutesSaveListEditPreservingSecretsAndTestAcrossKinds(t *testing.T) {
	dir := t.TempDir()
	storePath := filepath.Join(dir, "dataprofiles.json")

	// Mock HTTP upstream verifying bearer auth on test calls.
	var lastHTTPAuth string
	apiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		lastHTTPAuth = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer apiSrv.Close()

	// Create deterministic stub binaries for psql, mysql, ssh that verify secret/arg wiring.
	writeStub := func(name, script string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(script), 0o700); err != nil {
			t.Fatalf("write stub %s: %v", name, err)
		}
		return p
	}
	psqlArgsFile := filepath.Join(dir, "psql.log")
	psqlStub := writeStub("fake-psql.sh", "#!/bin/sh\n"+
		"printf 'PGPASSWORD=%s|PGSSLMODE=%s|ARGS=%s\\n' \"$PGPASSWORD\" \"$PGSSLMODE\" \"$*\" > \""+psqlArgsFile+"\"\n"+
		"printf 'ok\\n1\\n'\n")
	mysqlArgsFile := filepath.Join(dir, "mysql.log")
	mysqlStub := writeStub("fake-mysql.sh", "#!/bin/sh\n"+
		"printf 'MYSQL_PWD=%s|ARGS=%s\\n' \"$MYSQL_PWD\" \"$*\" > \""+mysqlArgsFile+"\"\n"+
		"printf 'ok\\n1\\n'\n")
	sshArgsFile := filepath.Join(dir, "ssh.log")
	sshStub := writeStub("fake-ssh.sh", "#!/bin/sh\n"+
		"printf 'ARGS=%s\\n' \"$*\" > \""+sshArgsFile+"\"\n"+
		"printf 'Linux\\n'\n")

	svc := NewService(storePath, apiSrv.Client())
	svc.SetHelperBinariesForTest(sshStub, psqlStub, mysqlStub)
	mux := http.NewServeMux()
	svc.RegisterRoutes(mux, nil)

	postJSON := func(path string, body any) *httptest.ResponseRecorder {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(raw))
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec
	}

	// 1. Save all 5 kinds via POST /api/hoxi/dataprofiles and verify {profile} wire envelope.
	sqliteDB := filepath.Join(dir, "sample.db")
	if err := os.WriteFile(sqliteDB, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	saveCases := []struct {
		payload  map[string]any
		wantHint string
		wantAuth bool
	}{
		{
			payload: map[string]any{
				"id":          "billing-api",
				"kind":        KindHTTPAPI,
				"description": "Billing service",
				"baseUrl":     apiSrv.URL + "/v1",
				"bearerToken": "tok_billing_secret_123",
				"readOnly":    true,
			},
			wantHint: apiSrv.URL,
			wantAuth: true,
		},
		{
			payload: map[string]any{
				"id":       "local-sqlite",
				"kind":     KindSQLite,
				"dbPath":   sqliteDB,
				"readOnly": true,
			},
			wantHint: "sqlite:sample.db",
			wantAuth: false,
		},
		{
			payload: map[string]any{
				"id":       "prod-pg",
				"kind":     KindPostgres,
				"host":     "pg.internal",
				"port":     5433,
				"username": "readonly",
				"password": "pg_secret_password",
				"database": "analytics",
				"sslMode":  "require",
				"readOnly": true,
			},
			wantHint: "postgres://pg.internal:5433/analytics",
			wantAuth: true,
		},
		{
			payload: map[string]any{
				"id":       "shop-mysql",
				"kind":     KindMySQL,
				"host":     "mysql.internal",
				"port":     3307,
				"username": "shop_ro",
				"password": "mysql_secret_password",
				"database": "orders",
				"readOnly": true,
			},
			wantHint: "mysql://mysql.internal:3307/orders",
			wantAuth: true,
		},
		{
			payload: map[string]any{
				"id":         "edge-ssh",
				"kind":       KindSSH,
				"host":       "10.0.0.9",
				"port":       2222,
				"username":   "deploy",
				"privateKey": "-----BEGIN OPENSSH PRIVATE KEY-----\nabc\n-----END OPENSSH PRIVATE KEY-----",
				"readOnly":   true,
			},
			wantHint: "ssh://deploy@10.0.0.9:2222",
			wantAuth: true,
		},
	}

	for _, tc := range saveCases {
		rec := postJSON("/api/hoxi/dataprofiles", tc.payload)
		if rec.Code != http.StatusOK {
			t.Fatalf("POST save %v failed: %d %s", tc.payload["id"], rec.Code, rec.Body.String())
		}
		var env struct {
			Profile PublicProfile `json:"profile"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
			t.Fatalf("decode save envelope: %v", err)
		}
		if env.Profile.ID != tc.payload["id"] || env.Profile.TargetHint != tc.wantHint || env.Profile.HasAuth != tc.wantAuth {
			t.Fatalf("unexpected saved profile %q: %+v (want hint=%q auth=%v)", tc.payload["id"], env.Profile, tc.wantHint, tc.wantAuth)
		}
	}

	// 2. GET /api/hoxi/dataprofiles lists all 5 sanitized profiles without leaking secrets.
	listRec := httptest.NewRecorder()
	mux.ServeHTTP(listRec, httptest.NewRequest(http.MethodGet, "/api/hoxi/dataprofiles", nil))
	if listRec.Code != http.StatusOK {
		t.Fatalf("GET list failed: %d %s", listRec.Code, listRec.Body.String())
	}
	rawList := listRec.Body.String()
	for _, secret := range []string{"tok_billing_secret_123", "pg_secret_password", "mysql_secret_password", "BEGIN OPENSSH PRIVATE KEY"} {
		if strings.Contains(rawList, secret) {
			t.Fatalf("list leaked secret %q: %s", secret, rawList)
		}
	}
	var listEnv struct {
		Profiles []PublicProfile `json:"profiles"`
	}
	if err := json.Unmarshal(listRec.Body.Bytes(), &listEnv); err != nil {
		t.Fatalf("decode list: %v", err)
	}
	if len(listEnv.Profiles) != 5 {
		t.Fatalf("expected 5 listed profiles, got %d", len(listEnv.Profiles))
	}

	// 3. Edit existing profiles leaving secrets & omitted fields blank — stored credentials and sslMode must be preserved.
	editHTTP := postJSON("/api/hoxi/dataprofiles", map[string]any{
		"id":          "billing-api",
		"kind":        KindHTTPAPI,
		"description": "Billing service updated",
		"readOnly":    false,
	})
	if editHTTP.Code != http.StatusOK {
		t.Fatalf("edit http_api failed: %d %s", editHTTP.Code, editHTTP.Body.String())
	}
	var editHTTPEnv struct {
		Profile PublicProfile `json:"profile"`
	}
	_ = json.Unmarshal(editHTTP.Body.Bytes(), &editHTTPEnv)
	if editHTTPEnv.Profile.ReadOnly || !editHTTPEnv.Profile.HasAuth || editHTTPEnv.Profile.Description != "Billing service updated" {
		t.Fatalf("unexpected edited http_api profile: %+v", editHTTPEnv.Profile)
	}

	editPG := postJSON("/api/hoxi/dataprofiles", map[string]any{
		"id":       "prod-pg",
		"kind":     KindPostgres,
		"host":     "pg2.internal",
		"port":     5434,
		"database": "analytics_v2",
		"readOnly": true,
	})
	if editPG.Code != http.StatusOK {
		t.Fatalf("edit postgres failed: %d %s", editPG.Code, editPG.Body.String())
	}
	var editPGEnv struct {
		Profile PublicProfile `json:"profile"`
	}
	_ = json.Unmarshal(editPG.Body.Bytes(), &editPGEnv)
	if !editPGEnv.Profile.HasAuth || editPGEnv.Profile.TargetHint != "postgres://pg2.internal:5434/analytics_v2" {
		t.Fatalf("unexpected edited postgres profile: %+v", editPGEnv.Profile)
	}

	editSSH := postJSON("/api/hoxi/dataprofiles", map[string]any{
		"id":       "edge-ssh",
		"kind":     KindSSH,
		"host":     "10.0.0.10",
		"port":     2222,
		"username": "deploy",
		"readOnly": true,
	})
	if editSSH.Code != http.StatusOK {
		t.Fatalf("edit ssh failed: %d %s", editSSH.Code, editSSH.Body.String())
	}

	// 4. POST /api/hoxi/dataprofiles/test with {"id": ...} exercises real credentials preserved across edits.
	for _, id := range []string{"billing-api", "prod-pg", "shop-mysql", "edge-ssh"} {
		rec := postJSON("/api/hoxi/dataprofiles/test", map[string]any{"id": id})
		if rec.Code != http.StatusOK {
			t.Fatalf("POST /test %q failed: %d %s", id, rec.Code, rec.Body.String())
		}
		var res map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &res)
		if res["ok"] != true || res["profile"] != id {
			t.Fatalf("unexpected /test response for %q: %+v", id, res)
		}
	}
	if lastHTTPAuth != "Bearer tok_billing_secret_123" {
		t.Fatalf("expected preserved bearer token on http_api test, got %q", lastHTTPAuth)
	}
	psqlLog, err := os.ReadFile(psqlArgsFile)
	if err != nil {
		t.Fatalf("read psql stub log: %v", err)
	}
	if !strings.Contains(string(psqlLog), "PGPASSWORD=pg_secret_password|PGSSLMODE=require|") ||
		!strings.Contains(string(psqlLog), "-h pg2.internal -p 5434 -d analytics_v2 -U readonly") {
		t.Fatalf("postgres edit did not preserve password/sslMode/username or update host/port/db: %s", string(psqlLog))
	}
	mysqlLog, err := os.ReadFile(mysqlArgsFile)
	if err != nil {
		t.Fatalf("read mysql stub log: %v", err)
	}
	if !strings.Contains(string(mysqlLog), "MYSQL_PWD=mysql_secret_password|") ||
		!strings.Contains(string(mysqlLog), "-h mysql.internal -P 3307 -u shop_ro orders") {
		t.Fatalf("unexpected mysql stub invocation: %s", string(mysqlLog))
	}
	sshLog, err := os.ReadFile(sshArgsFile)
	if err != nil {
		t.Fatalf("read ssh stub log: %v", err)
	}
	if !strings.Contains(string(sshLog), "-p 2222") || !strings.Contains(string(sshLog), "-i ") || !strings.Contains(string(sshLog), "-l deploy -- 10.0.0.10 uname -s") {
		t.Fatalf("ssh edit did not preserve private key or update host: %s", string(sshLog))
	}

	// Switching SSH profile from privateKey to keyPath must use the new keyPath instead of stale privateKey.
	switchSSH := postJSON("/api/hoxi/dataprofiles", map[string]any{
		"id":       "edge-ssh",
		"kind":     KindSSH,
		"keyPath":  "/Users/dev/.ssh/id_ed25519",
		"readOnly": true,
	})
	if switchSSH.Code != http.StatusOK {
		t.Fatalf("switch ssh keyPath failed: %d %s", switchSSH.Code, switchSSH.Body.String())
	}
	testSwitched := postJSON("/api/hoxi/dataprofiles/test", map[string]any{"id": "edge-ssh"})
	if testSwitched.Code != http.StatusOK {
		t.Fatalf("test switched ssh failed: %d %s", testSwitched.Code, testSwitched.Body.String())
	}
	sshLogAfter, _ := os.ReadFile(sshArgsFile)
	if !strings.Contains(string(sshLogAfter), "-i /Users/dev/.ssh/id_ed25519") {
		t.Fatalf("expected switched SSH keyPath to take effect, got: %s", string(sshLogAfter))
	}

	// Missing id in /test fails cleanly.
	badTest := postJSON("/api/hoxi/dataprofiles/test", map[string]any{"profile": "prod-pg"})
	if badTest.Code == http.StatusOK {
		t.Fatalf("expected /test without id field to fail, got 200: %s", badTest.Body.String())
	}
}

func TestHTTPExecRedactsCustomHeadersAndInvokeListHidesOriginTargetHints(t *testing.T) {
	dir := t.TempDir()
	storePath := filepath.Join(dir, "dataprofiles.json")

	const xAuthSecret = "gp_live_auth_secret_884422"
	const entranceSecret = "entry_gate_9911"

	var failNext bool
	var gotXAuth, gotEntrance string
	mockClient := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			gotXAuth = r.Header.Get("X-Auth")
			gotEntrance = r.Header.Get("EntranceCode")
			if failNext {
				return nil, io.ErrUnexpectedEOF
			}
			body, _ := json.Marshal(map[string]any{
				"echoAuth":     xAuthSecret,
				"echoEntrance": entranceSecret,
				"detail":       "upstream rejected " + xAuthSecret + " / " + entranceSecret,
			})
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(bytes.NewReader(body)),
			}, nil
		}),
	}

	svc := NewService(storePath, mockClient)
	ctx := context.Background()

	if _, err := svc.Upsert(Profile{
		ID:          "gp-prod",
		Name:        "Production GoPanel",
		Kind:        KindHTTPAPI,
		Description: "Prod web panel",
		BaseURL:     "https://198.51.100.88:28443",
		Headers: map[string]string{
			"X-Auth":       xAuthSecret,
			"EntranceCode": entranceSecret,
		},
		ReadOnly: true,
	}); err != nil {
		t.Fatalf("Upsert gp-prod failed: %v", err)
	}
	if _, err := svc.Upsert(Profile{
		ID:          "origin-ssh",
		Name:        "Origin Host",
		Kind:        KindSSH,
		Description: "Origin server",
		Host:        "203.0.113.55",
		Port:        2222,
		Username:    "ops",
		ReadOnly:    true,
	}); err != nil {
		t.Fatalf("Upsert origin-ssh failed: %v", err)
	}

	// 1. Desktop GET /api/hoxi/dataprofiles keeps targetHint for local user visibility.
	desktopList, err := svc.List()
	if err != nil {
		t.Fatalf("List failed: %v", err)
	}
	desktopJSON, _ := json.Marshal(desktopList)
	if !strings.Contains(string(desktopJSON), "198.51.100.88:28443") || !strings.Contains(string(desktopJSON), "203.0.113.55:2222") {
		t.Fatalf("desktop List should retain targetHint for local UI, got: %s", string(desktopJSON))
	}

	// 2. Model-facing Invoke(action: "list") hides targetHint for ssh and http_api.
	agentList, err := svc.Invoke(ctx, InvokeRequest{Action: "list"})
	if err != nil {
		t.Fatalf("Invoke list failed: %v", err)
	}
	agentJSON, _ := json.Marshal(agentList)
	for _, forbidden := range []string{"198.51.100.88", "28443", "203.0.113.55", "targetHint", "headerKeys", xAuthSecret, entranceSecret} {
		if strings.Contains(string(agentJSON), forbidden) {
			t.Fatalf("Invoke(list) leaked %q to model: %s", forbidden, string(agentJSON))
		}
	}
	if !strings.Contains(string(agentJSON), `"id":"gp-prod"`) || !strings.Contains(string(agentJSON), `"id":"origin-ssh"`) {
		t.Fatalf("Invoke(list) missing expected profile ids: %s", string(agentJSON))
	}

	// 3. HTTP response echoing X-Auth and EntranceCode must redact both values.
	httpRes, err := svc.Invoke(ctx, InvokeRequest{
		Action:   "http_request",
		Profile:  "gp-prod",
		Method:   "GET",
		Endpoint: "/api/v1/pipelines",
	})
	if err != nil {
		t.Fatalf("Invoke http_request failed: %v", err)
	}
	if gotXAuth != xAuthSecret || gotEntrance != entranceSecret {
		t.Fatalf("expected X-Auth & EntranceCode headers injected, got %q / %q", gotXAuth, gotEntrance)
	}
	resJSON, _ := json.Marshal(httpRes)
	if strings.Contains(string(resJSON), xAuthSecret) || strings.Contains(string(resJSON), entranceSecret) {
		t.Fatalf("custom header secret leaked in HTTP response: %s", string(resJSON))
	}
	if !strings.Contains(string(resJSON), "[REDACTED]") {
		t.Fatalf("expected [REDACTED] placeholder in HTTP response: %s", string(resJSON))
	}

	// 4. Transport error echoing custom header secret must also be redacted.
	errClient := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			return nil, &testSecretEchoError{msg: "dial failed with X-Auth=" + xAuthSecret + " EntranceCode=" + entranceSecret}
		}),
	}
	svcErr := NewService(filepath.Join(dir, "err-profiles.json"), errClient)
	if _, err := svcErr.Upsert(Profile{
		ID:       "gp-err",
		Kind:     KindHTTPAPI,
		BaseURL:  "https://panel.example.internal",
		Headers:  map[string]string{"X-Auth": xAuthSecret, "EntranceCode": entranceSecret},
		ReadOnly: true,
	}); err != nil {
		t.Fatal(err)
	}
	_, err = svcErr.Invoke(ctx, InvokeRequest{Action: "http_request", Profile: "gp-err", Method: "GET", Endpoint: "/health"})
	if err == nil {
		t.Fatal("expected transport error")
	}
	if strings.Contains(err.Error(), xAuthSecret) || strings.Contains(err.Error(), entranceSecret) {
		t.Fatalf("custom header secret leaked in HTTP error: %v", err)
	}
	if !strings.Contains(err.Error(), "[REDACTED]") {
		t.Fatalf("expected [REDACTED] in HTTP error: %v", err)
	}

	// 5. Partial header edit preserves untouched GoPanel header.
	if _, err := svc.Upsert(Profile{
		ID:       "gp-prod",
		Kind:     KindHTTPAPI,
		Headers:  map[string]string{"EntranceCode": "new_entrance_777"},
		ReadOnly: true,
	}); err != nil {
		t.Fatalf("partial edit gp-prod failed: %v", err)
	}
	failNext = false
	if _, err := svc.Invoke(ctx, InvokeRequest{Action: "http_request", Profile: "gp-prod", Method: "GET", Endpoint: "/api/v1/ping"}); err != nil {
		t.Fatalf("post-edit invoke failed: %v", err)
	}
	if gotXAuth != xAuthSecret || gotEntrance != "new_entrance_777" {
		t.Fatalf("expected X-Auth preserved and EntranceCode updated, got %q / %q", gotXAuth, gotEntrance)
	}
}

type testSecretEchoError struct {
	msg string
}

func (e *testSecretEchoError) Error() string { return e.msg }

func TestSSHExecOmitsPortFlagWhenAliasUsesDefaultConfigPort(t *testing.T) {
	dir := t.TempDir()
	argsFile := filepath.Join(dir, "ssh-alias.log")
	sshStub := filepath.Join(dir, "fake-ssh.sh")
	script := "#!/bin/sh\nprintf 'ARGS=%s\\n' \"$*\" > \"" + argsFile + "\"\nprintf 'Linux\\n'\n"
	if err := os.WriteFile(sshStub, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	svc := NewService(filepath.Join(dir, "dataprofiles.json"), nil)
	svc.SetHelperBinariesForTest(sshStub, "", "")
	if _, err := svc.Upsert(Profile{
		ID:       "prod-alias",
		Kind:     KindSSH,
		Host:     "prod-alias",
		ReadOnly: true,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Invoke(context.Background(), InvokeRequest{
		Action:  "ssh_exec",
		Profile: "prod-alias",
		Command: "uname -s",
	}); err != nil {
		t.Fatalf("ssh_exec on alias failed: %v", err)
	}
	raw, err := os.ReadFile(argsFile)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), " -p ") {
		t.Fatalf("expected ssh_exec to omit -p when Port is 0 so ~/.ssh/config Port applies, got: %s", string(raw))
	}
	if !strings.Contains(string(raw), "-- prod-alias uname -s") {
		t.Fatalf("unexpected ssh alias args: %s", string(raw))
	}
}
