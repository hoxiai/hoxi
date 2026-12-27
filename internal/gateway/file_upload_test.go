package gateway

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/iotest"
	"time"

	"github.com/hoxiai/hoxi/internal/hoxipaths"
	"github.com/hoxiai/hoxi/internal/pairing"
)

func buildMultipartUploadReq(t *testing.T, target string, fields map[string]string, fileField, filename string, content []byte) *http.Request {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	for k, v := range fields {
		if err := mw.WriteField(k, v); err != nil {
			t.Fatalf("WriteField(%s): %v", k, err)
		}
	}
	if fileField != "" {
		part, err := mw.CreateFormFile(fileField, filename)
		if err != nil {
			t.Fatalf("CreateFormFile: %v", err)
		}
		if _, err := part.Write(content); err != nil {
			t.Fatalf("part.Write: %v", err)
		}
	}
	if err := mw.Close(); err != nil {
		t.Fatalf("mw.Close: %v", err)
	}
	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1"+target, &buf)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	return req
}

func TestTunnelFileUploadMultipartAndConflictPolicies(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("HOXI_HOME", filepath.Join(home, ".hoxi"))

	ws := t.TempDir()
	subDir := filepath.Join(ws, "docs", "assets")
	if err := os.MkdirAll(subDir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}

	g := New(0, "test", ws, nil, nil)
	defer g.CloseBrowser()

	payload1 := []byte("hello workspace upload v1")
	req := buildMultipartUploadReq(t, "/api/hoxi/file/upload", map[string]string{
		"directory": ws,
		"path":      "docs/assets",
	}, "file", "报价 清单.txt", payload1)
	rec := httptest.NewRecorder()
	g.serveTunnelRequest(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("first upload = %d %s", rec.Code, rec.Body.String())
	}

	var resp map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if resp["ok"] != true || resp["path"] != "docs/assets/报价 清单.txt" || resp["name"] != "报价 清单.txt" || resp["renamed"] != false {
		t.Fatalf("unexpected upload response: %#v", resp)
	}
	gotBytes, err := os.ReadFile(filepath.Join(subDir, "报价 清单.txt"))
	if err != nil || !bytes.Equal(gotBytes, payload1) {
		t.Fatalf("uploaded file mismatch: err=%v content=%q", err, string(gotBytes))
	}

	// Default conflict=fail returns 409 with code=file_exists and preserves original file.
	payload2 := []byte("second version")
	conflictReq := buildMultipartUploadReq(t, "/api/hoxi/file/upload", map[string]string{
		"directory": ws,
		"path":      "docs/assets",
	}, "file", "报价 清单.txt", payload2)
	conflictRec := httptest.NewRecorder()
	g.serveTunnelRequest(conflictRec, conflictReq)
	if conflictRec.Code != http.StatusConflict {
		t.Fatalf("conflict upload = %d %s, want 409", conflictRec.Code, conflictRec.Body.String())
	}
	var conflictBody map[string]any
	if err := json.Unmarshal(conflictRec.Body.Bytes(), &conflictBody); err != nil {
		t.Fatalf("decode conflict: %v", err)
	}
	if conflictBody["code"] != "file_exists" || conflictBody["path"] != "docs/assets/报价 清单.txt" {
		t.Fatalf("unexpected conflict payload: %#v", conflictBody)
	}

	// conflict=rename creates 报价 清单_2.txt without overwriting original.
	renameReq := buildMultipartUploadReq(t, "/api/hoxi/file/upload", map[string]string{
		"directory": ws,
		"path":      "docs/assets",
		"conflict":  "rename",
	}, "file", "报价 清单.txt", payload2)
	renameRec := httptest.NewRecorder()
	g.serveTunnelRequest(renameRec, renameReq)
	if renameRec.Code != http.StatusOK {
		t.Fatalf("rename upload = %d %s", renameRec.Code, renameRec.Body.String())
	}
	var renameBody map[string]any
	if err := json.Unmarshal(renameRec.Body.Bytes(), &renameBody); err != nil {
		t.Fatalf("decode rename: %v", err)
	}
	if renameBody["name"] != "报价 清单_2.txt" || renameBody["path"] != "docs/assets/报价 清单_2.txt" || renameBody["renamed"] != true {
		t.Fatalf("unexpected rename response: %#v", renameBody)
	}
	if renamedBytes, err := os.ReadFile(filepath.Join(subDir, "报价 清单_2.txt")); err != nil || !bytes.Equal(renamedBytes, payload2) {
		t.Fatalf("renamed file mismatch: err=%v content=%q", err, string(renamedBytes))
	}

	// conflict=overwrite atomically replaces the existing file.
	payload3 := []byte("overwritten content v3")
	overwriteReq := buildMultipartUploadReq(t, "/api/hoxi/file/upload", map[string]string{
		"directory": ws,
		"path":      "docs/assets",
		"conflict":  "overwrite",
	}, "file", "报价 清单.txt", payload3)
	overwriteRec := httptest.NewRecorder()
	g.serveTunnelRequest(overwriteRec, overwriteReq)
	if overwriteRec.Code != http.StatusOK {
		t.Fatalf("overwrite upload = %d %s", overwriteRec.Code, overwriteRec.Body.String())
	}
	if updatedBytes, err := os.ReadFile(filepath.Join(subDir, "报价 清单.txt")); err != nil || !bytes.Equal(updatedBytes, payload3) {
		t.Fatalf("overwritten file mismatch: err=%v content=%q", err, string(updatedBytes))
	}
}

func TestTunnelFileUploadE2EEJsonAndConflict(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("HOXI_HOME", filepath.Join(home, ".hoxi"))

	ws := t.TempDir()
	g := New(0, "test", ws, nil, nil)
	defer g.CloseBrowser()

	e2eeKey, err := g.pairing.E2EEKey()
	if err != nil {
		t.Fatalf("E2EEKey: %v", err)
	}
	clientCipher, err := pairing.NewE2EECipher(e2eeKey)
	if err != nil {
		t.Fatalf("NewE2EECipher: %v", err)
	}

	rawBytes := []byte{0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a, 0x01, 0x02}
	sendE2EE := func(reqID string, body map[string]any) (int, map[string]any) {
		t.Helper()
		plainReq, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		now := time.Now().Unix()
		hdr := clientCipher.BuildRequestHeader(http.MethodPost, "/api/hoxi/file/upload", reqID, now, true)
		sealed, err := clientCipher.SealRequest(
			pairing.E2EERequestMeta{ID: reqID, TS: strconv.FormatInt(now, 10), HasBody: true},
			http.MethodPost,
			"/api/hoxi/file/upload",
			"application/json",
			plainReq,
		)
		if err != nil {
			t.Fatalf("SealRequest: %v", err)
		}
		req := localRequest(http.MethodPost, "/api/hoxi/file/upload", bytes.NewReader(sealed))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set(pairing.E2EEHeader, hdr)
		rec := httptest.NewRecorder()
		g.serveRemoteRequest(rec, req, remoteSourceRelay)
		plainResp, _, err := clientCipher.OpenResponse(reqID, http.MethodPost, "/api/hoxi/file/upload", rec.Code, rec.Body.Bytes())
		if err != nil {
			t.Fatalf("OpenResponse(status=%d): %v (raw=%s)", rec.Code, err, rec.Body.String())
		}
		var out map[string]any
		if err := json.Unmarshal(plainResp, &out); err != nil {
			t.Fatalf("unmarshal decrypted response: %v (%s)", err, string(plainResp))
		}
		return rec.Code, out
	}

	status, out := sendE2EE("req_upload_e2ee_1", map[string]any{
		"directory":     ws,
		"path":          "",
		"filename":      "shot.png",
		"mime":          "image/png",
		"conflict":      "fail",
		"contentBase64": base64.StdEncoding.EncodeToString(rawBytes),
	})
	if status != http.StatusOK || out["path"] != "shot.png" {
		t.Fatalf("E2EE upload = %d %#v", status, out)
	}
	saved, err := os.ReadFile(filepath.Join(ws, "shot.png"))
	if err != nil || !bytes.Equal(saved, rawBytes) {
		t.Fatalf("E2EE saved bytes mismatch: err=%v len=%d", err, len(saved))
	}

	// Second upload with same filename returns encrypted 409 file_exists.
	status2, out2 := sendE2EE("req_upload_e2ee_2", map[string]any{
		"directory": ws,
		"filename":  "shot.png",
		"dataUrl":   "data:image/png;base64," + base64.StdEncoding.EncodeToString(rawBytes),
	})
	if status2 != http.StatusConflict || out2["code"] != "file_exists" || out2["path"] != "shot.png" {
		t.Fatalf("E2EE conflict = %d %#v, want 409 file_exists", status2, out2)
	}
	if !testing.Short() {
		status, out = sendE2EE("req_upload_e2ee_limit", map[string]any{
			"directory": ws, "filename": "limit.bin",
			"contentBase64": base64.StdEncoding.EncodeToString(make([]byte, maxWorkspaceUploadBytes)),
		})
		if status != http.StatusOK || out["size"] != float64(maxWorkspaceUploadBytes) {
			t.Fatalf("E2EE limit = %d %#v", status, out)
		}
	}
}

func TestTunnelFileUploadProtectedDestinations(t *testing.T) {
	ws := t.TempDir()
	t.Setenv("HOXI_HOME", t.TempDir())
	g := New(0, "test", ws, nil, nil)
	defer g.CloseBrowser()
	git := filepath.Join(ws, ".git")
	if err := os.Mkdir(git, 0o700); err != nil {
		t.Fatal(err)
	}
	check := func(dir, rel, name string) {
		t.Helper()
		req := buildMultipartUploadReq(t, "/api/hoxi/file/upload", map[string]string{
			"directory": dir, "path": rel, "conflict": "overwrite",
		}, "file", name, []byte("updated"))
		rec := httptest.NewRecorder()
		g.serveTunnelRequest(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Errorf("%s/%s/%s: expected 403, got %d", dir, rel, name, rec.Code)
		}
	}
	check(ws, "", "hoxi.json")
	check(ws, "", "HOXI.JSON")
	check(git, "", "config")
	if os.Symlink(git, filepath.Join(ws, "alias")) == nil {
		check(ws, "alias", "config")
	}
}

func TestUploadExclusiveFallback(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := copyExclusive(root, iotest.ErrReader(io.ErrUnexpectedEOF), "partial"); err == nil {
		t.Fatal("expected failed copy")
	}
	if _, err := root.Lstat("partial"); !os.IsNotExist(err) {
		t.Fatalf("left partial file: %v", err)
	}
	var wg sync.WaitGroup
	winners := make(chan string, 8)
	for i := range 8 {
		wg.Go(func() {
			data := strconv.Itoa(i)
			err := copyExclusive(root, strings.NewReader(data), "same")
			if err == nil {
				winners <- data
			} else if !errors.Is(err, errUploadFileExists) {
				t.Errorf("unexpected error: %v", err)
			}
		})
	}
	wg.Wait()
	if len(winners) != 1 {
		t.Fatalf("got %d writers", len(winners))
	}
	if got, err := root.ReadFile("same"); err != nil || string(got) != <-winners {
		t.Fatalf("winner overwritten: %q, %v", got, err)
	}
}

func TestUploadBodyLimitsAndPlaintextRejection(t *testing.T) {
	t.Setenv("HOXI_HOME", t.TempDir())
	ws := t.TempDir()
	g := New(0, "test", ws, nil, nil)
	defer g.CloseBrowser()
	const route = "/api/hoxi/file/upload"
	client, err := g.pairing.Cipher()
	if err != nil {
		t.Fatal(err)
	}
	req := buildMultipartUploadReq(t, route, map[string]string{"directory": ws}, "file", "plain.txt", []byte("data"))
	req.Header.Set(pairing.E2EEHeader, client.BuildRequestHeader(http.MethodPost, route, "req_plain_upload", time.Now().Unix(), false))
	w := httptest.NewRecorder()
	g.serveTunnelRequest(w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("plaintext sent with E2EE header: %d", w.Code)
	}
	if testing.Short() {
		return
	}
	big := base64.StdEncoding.EncodeToString(make([]byte, maxWorkspaceUploadBytes+1))
	if _, _, status, _ := decodeWorkspaceUploadBytes(big, ""); status != http.StatusRequestEntityTooLarge {
		t.Fatalf("decoded size limit: %d", status)
	}
	if _, ok := readTunnelRequestBody(localRequest(http.MethodPost, "/api/hoxi/sessions", strings.NewReader(big))); ok {
		t.Fatal("expanded limit on unrelated route")
	}
}

func TestTunnelFileUploadSecurityGuardsAndWorkWorkspace(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("HOXI_HOME", filepath.Join(home, ".hoxi"))

	ws := t.TempDir()
	outside := t.TempDir()
	for _, d := range []string{".git", ".vscode", ".hoxi", "sub"} {
		if err := os.MkdirAll(filepath.Join(ws, d), 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
	}
	if err := os.Symlink(outside, filepath.Join(ws, "escape-link")); err != nil {
		t.Skipf("symlink unsupported: %v", err)
	}
	if err := os.Symlink(filepath.Join(outside, "pwn.txt"), filepath.Join(ws, "sym.txt")); err != nil {
		t.Skipf("symlink unsupported: %v", err)
	}

	g := New(0, "test", ws, nil, nil)
	defer g.CloseBrowser()

	// 1. Multipart outside directory must be rejected with 403.
	outsideReq := buildMultipartUploadReq(t, "/api/hoxi/file/upload", map[string]string{
		"directory": outside,
	}, "file", "evil.txt", []byte("nope"))
	outsideRec := httptest.NewRecorder()
	g.serveTunnelRequest(outsideRec, outsideReq)
	if outsideRec.Code != http.StatusForbidden {
		t.Fatalf("outside multipart dir = %d %s, want 403", outsideRec.Code, outsideRec.Body.String())
	}

	// 2. Denied paths, traversal, symlink escape, and sensitive files.
	deniedCases := []struct {
		name     string
		relDir   string
		filename string
		wantCode int
	}{
		{"parent traversal dir", "../outside", "a.txt", http.StatusBadRequest},
		{"absolute relDir", "/tmp", "a.txt", http.StatusBadRequest},
		{"slash in filename", "", "../evil.txt", http.StatusBadRequest},
		{"symlink escape dir", "escape-link", "a.txt", http.StatusForbidden},
		{"dot env file", "", ".env", http.StatusForbidden},
		{"dot env local", "", ".env.local", http.StatusForbidden},
		{"private key", "", "server.pem", http.StatusForbidden},
		{"git dir", ".git", "config", http.StatusForbidden},
		{"vscode settings", ".vscode", "settings.json", http.StatusForbidden},
		{"workspace .hoxi config", ".hoxi", "models.json", http.StatusForbidden},
		{"overwrite existing directory", "", "sub", http.StatusConflict},
		{"overwrite existing symlink", "", "sym.txt", http.StatusForbidden},
	}
	for _, tc := range deniedCases {
		t.Run(tc.name, func(t *testing.T) {
			fields := map[string]string{
				"directory": ws,
				"path":      tc.relDir,
				"conflict":  "overwrite",
			}
			if strings.Contains(tc.filename, "/") || strings.Contains(tc.filename, `\`) {
				fields["filename"] = tc.filename
			}
			req := buildMultipartUploadReq(t, "/api/hoxi/file/upload", fields, "file", tc.filename, []byte("test"))
			rec := httptest.NewRecorder()
			g.serveTunnelRequest(rec, req)
			if rec.Code != tc.wantCode {
				t.Fatalf("%s: got HTTP %d (%s), want %d", tc.name, rec.Code, rec.Body.String(), tc.wantCode)
			}
		})
	}

	// JSON filename traversal must also be rejected with 400.
	badJsonBody, _ := json.Marshal(map[string]any{
		"directory":     ws,
		"filename":      "../evil.txt",
		"contentBase64": base64.StdEncoding.EncodeToString([]byte("nope")),
	})
	badJsonRec := httptest.NewRecorder()
	g.serveTunnelRequest(badJsonRec, localRequest(http.MethodPost, "/api/hoxi/file/upload", bytes.NewReader(badJsonBody)))
	if badJsonRec.Code != http.StatusBadRequest {
		t.Fatalf("json traversal filename = %d %s, want 400", badJsonRec.Code, badJsonRec.Body.String())
	}

	// 3. Empty upload rejected with 400.
	emptyBody, _ := json.Marshal(map[string]any{
		"directory": ws,
		"filename":  "empty.txt",
	})
	emptyRec := httptest.NewRecorder()
	g.serveTunnelRequest(emptyRec, localRequest(http.MethodPost, "/api/hoxi/file/upload", bytes.NewReader(emptyBody)))
	if emptyRec.Code != http.StatusBadRequest {
		t.Fatalf("empty upload = %d %s, want 400", emptyRec.Code, emptyRec.Body.String())
	}

	// 4. Hoxi Work default workspace under ~/.hoxi/workspaces/default/<appId> IS allowed.
	workDir := filepath.Join(hoxipaths.DefaultWorkspaceDir(), "construction")
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		t.Fatalf("mkdir workDir: %v", err)
	}
	workReq := buildMultipartUploadReq(t, "/api/hoxi/file/upload", map[string]string{
		"directory": workDir,
	}, "file", "quote.xlsx", []byte("PK\x03\x04demo"))
	workRec := httptest.NewRecorder()
	g.serveTunnelRequest(workRec, workReq)
	if workRec.Code != http.StatusOK {
		t.Fatalf("work workspace upload = %d %s, want 200", workRec.Code, workRec.Body.String())
	}
	if _, err := os.Stat(filepath.Join(workDir, "quote.xlsx")); err != nil {
		t.Fatalf("expected quote.xlsx in workDir: %v", err)
	}

	// 5. Protected ~/.hoxi state inside default workspace parent stays denied.
	badWorkReq := buildMultipartUploadReq(t, "/api/hoxi/file/upload", map[string]string{
		"directory": workDir,
	}, "file", ".env", []byte("SECRET=1"))
	badWorkRec := httptest.NewRecorder()
	g.serveTunnelRequest(badWorkRec, badWorkReq)
	if badWorkRec.Code != http.StatusForbidden {
		t.Fatalf("work workspace .env upload = %d %s, want 403", badWorkRec.Code, badWorkRec.Body.String())
	}
}

func TestSanitizeWorkspaceUploadFilename(t *testing.T) {
	got, err := sanitizeWorkspaceUploadFilename("Screenshot 2026-12-27 at 14:09:49.png")
	if err != nil || got != "Screenshot 2026-12-27 at 14_09_49.png" {
		t.Fatalf("sanitize colon = (%q, %v)", got, err)
	}
	longName := strings.Repeat("a", 240) + ".pdf"
	gotLong, err := sanitizeWorkspaceUploadFilename(longName)
	if err != nil || len([]rune(gotLong)) > 200 || !strings.HasSuffix(gotLong, ".pdf") {
		t.Fatalf("sanitize long = (%q len=%d, %v)", gotLong, len([]rune(gotLong)), err)
	}
	for _, bad := range []string{"", ".", "..", "a/b.txt", `a\b.txt`, "bad\x00.txt"} {
		if _, err := sanitizeWorkspaceUploadFilename(bad); err == nil {
			t.Fatalf("expected error for %q", bad)
		}
	}
}
