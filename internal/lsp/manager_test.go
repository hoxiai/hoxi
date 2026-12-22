package lsp

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// TestMain doubles as a lightweight mock JSON-RPC stdio LSP server when
// HOXI_TEST_MOCK_LSP=1 is set so protocol tests run deterministically on all OSes.
func TestMain(m *testing.M) {
	if os.Getenv("HOXI_TEST_MOCK_LSP") == "1" {
		runMockLSPServer()
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func runMockLSPServer() {
	r := bufio.NewReader(os.Stdin)
	writeMsg := func(v any) {
		body, _ := json.Marshal(v)
		_, _ = fmt.Fprintf(os.Stdout, "Content-Length: %d\r\n\r\n%s", len(body), body)
	}
	lastURI := ""
	for {
		contentLen := -1
		for {
			line, err := r.ReadString('\n')
			if err != nil {
				return
			}
			line = strings.TrimRight(line, "\r\n")
			if line == "" {
				break
			}
			if strings.HasPrefix(strings.ToLower(line), "content-length:") {
				if n, err := strconv.Atoi(strings.TrimSpace(line[len("content-length:"):])); err == nil {
					contentLen = n
				}
			}
		}
		if contentLen <= 0 {
			return
		}
		buf := make([]byte, contentLen)
		if _, err := io.ReadFull(r, buf); err != nil {
			return
		}
		var env rpcEnvelope
		if json.Unmarshal(buf, &env) != nil {
			continue
		}
		switch env.Method {
		case "initialize":
			// Exercise server->client workspace/configuration request handling.
			writeMsg(map[string]any{
				"jsonrpc": "2.0",
				"id":      999,
				"method":  "workspace/configuration",
				"params":  map[string]any{"items": []map[string]any{{"section": "mock"}}},
			})
			writeMsg(map[string]any{
				"jsonrpc": "2.0",
				"id":      env.ID,
				"result":  map[string]any{"capabilities": map[string]any{"hoverProvider": true}},
			})
		case "textDocument/didOpen", "textDocument/didChange":
			var p struct {
				TextDocument struct {
					URI     string `json:"uri"`
					Text    string `json:"text"`
					Version int    `json:"version"`
				} `json:"textDocument"`
				ContentChanges []struct {
					Text string `json:"text"`
				} `json:"contentChanges"`
			}
			_ = json.Unmarshal(env.Params, &p)
			lastURI = p.TextDocument.URI
			text := p.TextDocument.Text
			if len(p.ContentChanges) > 0 {
				text = p.ContentChanges[0].Text
			}
			if strings.Contains(text, "STALL_STDIN") {
				writeMsg(map[string]any{
					"jsonrpc": "2.0",
					"method":  "textDocument/publishDiagnostics",
					"params":  map[string]any{"uri": lastURI, "version": p.TextDocument.Version, "diagnostics": []Diagnostic{}},
				})
				// Deliberately stop reading os.Stdin while staying alive so the
				// kernel pipe buffer fills and exercises cancellable IPC writes.
				time.Sleep(30 * time.Second)
				return
			}
			if strings.Contains(text, "NO_CURRENT_REPORT") {
				writeMsg(map[string]any{"jsonrpc": "2.0", "method": "textDocument/publishDiagnostics",
					"params": map[string]any{"uri": lastURI, "diagnostics": []Diagnostic{}}})
				continue
			}
			if strings.Contains(text, "DELAY_CURRENT_REPORT") {
				writeMsg(map[string]any{
					"jsonrpc": "2.0", "method": "textDocument/publishDiagnostics",
					"params": map[string]any{"uri": lastURI, "version": p.TextDocument.Version - 1, "diagnostics": []Diagnostic{}},
				})
				time.Sleep(200 * time.Millisecond)
			}

			diags := []Diagnostic{}
			if strings.Contains(text, "BROKEN_SYM") {
				diags = append(diags, Diagnostic{
					Range:    Range{Start: Position{Line: 1, Character: 4}, End: Position{Line: 1, Character: 14}},
					Severity: 1,
					Message:  "undefined: BROKEN_SYM",
				})
			}
			writeMsg(map[string]any{
				"jsonrpc": "2.0",
				"method":  "textDocument/publishDiagnostics",
				"params":  map[string]any{"uri": lastURI, "version": p.TextDocument.Version, "diagnostics": diags},
			})
		case "textDocument/definition":
			writeMsg(map[string]any{
				"jsonrpc": "2.0",
				"id":      env.ID,
				"result": []map[string]any{{
					"uri":   lastURI,
					"range": Range{Start: Position{Line: 0, Character: 5}, End: Position{Line: 0, Character: 12}},
				}},
			})
		case "textDocument/references":
			writeMsg(map[string]any{
				"jsonrpc": "2.0",
				"id":      env.ID,
				"result": []map[string]any{{
					"uri":   lastURI,
					"range": Range{Start: Position{Line: 2, Character: 1}, End: Position{Line: 2, Character: 8}},
				}},
			})
		case "textDocument/implementation":
			writeMsg(map[string]any{
				"jsonrpc": "2.0",
				"id":      env.ID,
				"result": []map[string]any{{
					"uri":   lastURI,
					"range": Range{Start: Position{Line: 3, Character: 0}, End: Position{Line: 3, Character: 10}},
				}},
			})
		case "textDocument/hover":
			writeMsg(map[string]any{
				"jsonrpc": "2.0",
				"id":      env.ID,
				"result": map[string]any{
					"contents": map[string]any{"kind": "markdown", "value": "```mock\nfunc Compute(x int) int\n```"},
				},
			})
		case "workspace/symbol":
			var p struct {
				Query string `json:"query"`
			}
			_ = json.Unmarshal(env.Params, &p)
			wd, _ := os.Getwd()
			appPath := filepath.Join(wd, "app.mock")
			envPath := filepath.Join(wd, ".env")
			outsidePath := filepath.Join(filepath.Dir(wd), "outside.mock")
			writeMsg(map[string]any{
				"jsonrpc": "2.0",
				"id":      env.ID,
				"result": []map[string]any{
					{
						"name":     "ComputeHelper",
						"kind":     12,
						"location": map[string]any{"uri": PathToURI(appPath), "range": Range{Start: Position{Line: 1, Character: 0}, End: Position{Line: 1, Character: 13}}},
					},
					{
						"name":     "Compute",
						"kind":     12,
						"location": map[string]any{"uri": PathToURI(appPath), "range": Range{Start: Position{Line: 0, Character: 5}, End: Position{Line: 0, Character: 12}}},
					},
					{
						"name":     "ComputeSecret",
						"kind":     13,
						"location": map[string]any{"uri": PathToURI(envPath), "range": Range{Start: Position{Line: 0, Character: 0}, End: Position{Line: 0, Character: 6}}},
					},
					{
						"name":     "ComputeOutside",
						"kind":     12,
						"location": map[string]any{"uri": PathToURI(outsidePath), "range": Range{Start: Position{Line: 0, Character: 0}, End: Position{Line: 0, Character: 6}}},
					},
				},
			})
		case "shutdown":
			writeMsg(map[string]any{"jsonrpc": "2.0", "id": env.ID, "result": nil})
		case "exit":
			return
		}
	}
}

func TestResolveSymbolPositionUTF16AndFuzzyLines(t *testing.T) {
	dir := t.TempDir()
	f := filepath.Join(dir, "demo.go")
	body := "package demo\n// 中文注释 😀 before symbol\nfunc ComputeTotal(x int) int { return x }\n"
	if err := os.WriteFile(f, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}

	// Exact line + symbol name resolves UTF-16 offset cleanly.
	pos, ok := ResolveSymbolPosition(f, 3, 0, "ComputeTotal")
	if !ok || pos.Line != 2 || pos.Character != 5 {
		t.Fatalf("unexpected exact symbol pos: ok=%v pos=%+v", ok, pos)
	}

	// Off-by-one line still resolves via ±5 fuzzy window.
	posFuzzy, ok := ResolveSymbolPosition(f, 2, 0, "ComputeTotal")
	if !ok || posFuzzy.Line != 2 || posFuzzy.Character != 5 {
		t.Fatalf("unexpected fuzzy symbol pos: ok=%v pos=%+v", ok, posFuzzy)
	}

	// Emoji (surrogate pair = 2 UTF-16 code units) offset check.
	posEmoji, ok := ResolveSymbolPosition(f, 2, 0, "symbol")
	if !ok || posEmoji.Line != 1 {
		t.Fatalf("unexpected emoji line pos: ok=%v pos=%+v", ok, posEmoji)
	}
	wantUTF16 := utf16Offset("// 中文注释 😀 before symbol", strings.Index("// 中文注释 😀 before symbol", "symbol"))
	if posEmoji.Character != wantUTF16 {
		t.Fatalf("expected UTF-16 char %d, got %d", wantUTF16, posEmoji.Character)
	}
}

func TestManagerWithMockLSPServer(t *testing.T) {
	t.Setenv("HOXI_TEST_MOCK_LSP", "1")
	ws := t.TempDir()
	if err := os.WriteFile(filepath.Join(ws, "mock.proj"), []byte("ok"), 0o600); err != nil {
		t.Fatal(err)
	}
	srcPath := filepath.Join(ws, "app.mock")
	if err := os.WriteFile(srcPath, []byte("func Compute(x int) int {\n\treturn BROKEN_SYM\n}\n// impl\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	secretPath := filepath.Join(ws, ".env")
	if err := os.WriteFile(secretPath, []byte("SECRET=1\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	mgr := NewManager()
	defer mgr.Close()
	mgr.specs = []serverSpec{{
		ID:          "mock-lsp",
		DisplayName: "Mock",
		LanguageIDs: map[string]string{".mock": "mock"},
		Markers:     []string{"mock.proj"},
		Candidates:  []commandCandidate{{Bin: exe, Args: []string{"-test.run=^$"}}},
	}}

	ctx := context.Background()

	// 1. Diagnostics catches error on first open
	diag, handled := mgr.DiagnoseFile(ctx, ws, srcPath)
	if !handled || !strings.Contains(diag, "undefined: BROKEN_SYM") {
		t.Fatalf("expected mock LSP diagnostic error, handled=%v diag=%q", handled, diag)
	}

	// 2. Active server shows up in Status
	statuses := mgr.Status(ws)
	if len(statuses) != 1 || !statuses[0].Active || statuses[0].Status != "connected" || statuses[0].Mode != "lsp" {
		t.Fatalf("unexpected LSP status: %+v", statuses)
	}

	// 3. Editing file clears diagnostic via didChange
	if err := os.WriteFile(srcPath, []byte("func Compute(x int) int {\n\treturn x\n}\n// impl\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	diagClean, handled := mgr.DiagnoseFile(ctx, ws, srcPath)
	if !handled || !strings.Contains(diagClean, "Passed: mock-lsp LSP (0 errors).") {
		t.Fatalf("expected clean diagnostic after fix, handled=%v diag=%q", handled, diagClean)
	}

	// The desktop notifies an edit before asking for its diagnostics.
	if err := os.WriteFile(srcPath, []byte("func Compute() { BROKEN_SYM } // DELAY_CURRENT_REPORT"), 0600); err != nil {
		t.Fatal(err)
	}
	mgr.NotifyFileChanged(ws, srcPath)
	if result, ok := mgr.DiagnoseFile(ctx, ws, srcPath); !ok || !strings.Contains(result, "undefined: BROKEN_SYM") {
		t.Fatalf("used stale diagnostics: handled=%v %q", ok, result)
	}
	if err := os.WriteFile(srcPath, []byte("func Compute() {} // NO_CURRENT_REPORT"), 0600); err != nil {
		t.Fatal(err)
	}
	mgr.NotifyFileChanged(ws, srcPath)
	if result, ok := mgr.DiagnoseFile(ctx, ws, srcPath); ok || result != "" {
		t.Fatalf("missing report must fall back: handled=%v %q", ok, result)
	}

	// 4. Navigation queries (Definition, References, Implementations, Hover)
	defs, sid, err := mgr.Definition(ctx, ws, srcPath, 1, 0, "Compute")
	if err != nil || sid != "mock-lsp" || len(defs) != 1 || defs[0].RelPath != "app.mock" {
		t.Fatalf("unexpected Definition result: defs=%+v sid=%q err=%v", defs, sid, err)
	}
	refs, _, err := mgr.References(ctx, ws, srcPath, 1, 0, "Compute", 10)
	if err != nil || len(refs) != 1 || refs[0].Range.Start.Line != 2 {
		t.Fatalf("unexpected References result: refs=%+v err=%v", refs, err)
	}
	impls, _, err := mgr.Implementations(ctx, ws, srcPath, 1, 0, "Compute", 10)
	if err != nil || len(impls) != 1 || impls[0].Range.Start.Line != 3 {
		t.Fatalf("unexpected Implementations result: impls=%+v err=%v", impls, err)
	}
	hover, _, err := mgr.Hover(ctx, ws, srcPath, 1, 0, "Compute")
	if err != nil || !strings.Contains(hover, "func Compute(x int) int") {
		t.Fatalf("unexpected Hover result: hover=%q err=%v", hover, err)
	}

	// 5. Security boundary: sensitive files and out-of-workspace files are rejected
	if _, h := mgr.DiagnoseFile(ctx, ws, secretPath); h {
		t.Fatal("expected sensitive .env file to be refused by LSP manager")
	}
	outsideFile := filepath.Join(t.TempDir(), "escape.mock")
	_ = os.WriteFile(outsideFile, []byte("func X() {}\n"), 0o600)
	if _, h := mgr.DiagnoseFile(ctx, ws, outsideFile); h {
		t.Fatal("expected out-of-workspace file to be refused by LSP manager")
	}

	// 6. NotifyFileChanged closes removed files and decrements openDocuments
	_ = os.Remove(srcPath)
	mgr.NotifyFileChanged(ws, srcPath)
	afterRemove := mgr.Status(ws)
	if len(afterRemove) != 1 || afterRemove[0].OpenDoc != 0 {
		t.Fatalf("expected removed file to be closed in LSP, got %+v", afterRemove)
	}

	// 7. ForgetWorkspace shuts down active server cleanly
	mgr.ForgetWorkspace(ws)
	afterForget := mgr.Status(ws)
	if len(afterForget) != 1 || afterForget[0].Active {
		t.Fatalf("expected server to be shut down after ForgetWorkspace, got %+v", afterForget)
	}
}

func TestManagerRealGoplsSmoke(t *testing.T) {
	if _, err := exec.LookPath("gopls"); err != nil {
		t.Skip("gopls not installed on PATH")
	}
	ws := t.TempDir()
	if err := os.MkdirAll(filepath.Join(ws, "pkg", "mathx"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(ws, "pkg", "app"), 0o755); err != nil {
		t.Fatal(err)
	}
	mustWrite := func(rel, content string) string {
		t.Helper()
		full := filepath.Join(ws, filepath.FromSlash(rel))
		if err := os.WriteFile(full, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		return full
	}
	mustWrite("go.mod", "module example.com/smoke\n\ngo 1.22\n")
	mathFile := mustWrite("pkg/mathx/calc.go", "package mathx\n\n// AddTwo returns a + b.\nfunc AddTwo(a, b int) int {\n\treturn a + b\n}\n")
	appFile := mustWrite("pkg/app/run.go", "package app\n\nimport \"example.com/smoke/pkg/mathx\"\n\nfunc Run() int {\n\treturn mathx.AddTwo(2, 3)\n}\n")

	mgr := NewManager()
	defer mgr.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	// 1. Clean diagnostics on valid module
	diag, handled := mgr.DiagnoseFile(ctx, ws, mathFile)
	if !handled || !strings.Contains(diag, "Passed: gopls LSP") {
		t.Fatalf("expected clean gopls diagnostics, handled=%v diag=%q", handled, diag)
	}

	// 2. Cross-package References on mathx.AddTwo finds pkg/app/run.go
	refs, sid, err := mgr.References(ctx, ws, mathFile, 4, 0, "AddTwo", 10)
	if err != nil || sid != "gopls" {
		t.Fatalf("gopls references failed: sid=%q err=%v", sid, err)
	}
	foundCrossPkg := false
	for _, r := range refs {
		if r.RelPath == "pkg/app/run.go" {
			foundCrossPkg = true
		}
	}
	if !foundCrossPkg {
		t.Fatalf("expected gopls references to find cross-package caller pkg/app/run.go, got %+v", refs)
	}

	// 3. Hover returns exact Go signature
	hover, _, err := mgr.Hover(ctx, ws, mathFile, 4, 0, "AddTwo")
	if err != nil || !strings.Contains(hover, "func AddTwo(a int, b int) int") && !strings.Contains(hover, "func AddTwo(a, b int) int") {
		t.Fatalf("unexpected gopls hover: %q (err=%v)", hover, err)
	}

	// 4. Introduce a type error in pkg/app/run.go and verify gopls catches it
	mustWrite("pkg/app/run.go", "package app\n\nimport \"example.com/smoke/pkg/mathx\"\n\nfunc Run() int {\n\treturn mathx.AddTwo(\"bad\", 3)\n}\n")
	errDiag, handled := mgr.DiagnoseFile(ctx, ws, appFile)
	if !handled || !strings.Contains(errDiag, "[gopls LSP]") || !strings.Contains(errDiag, "error") {
		t.Fatalf("expected gopls to report type error, handled=%v diag=%q", handled, errDiag)
	}
}

func TestManagerRealTypeScriptLSPSmoke(t *testing.T) {
	if _, err := exec.LookPath("typescript-language-server"); err != nil {
		t.Skip("typescript-language-server not installed on PATH")
	}
	ws := t.TempDir()
	mustWrite := func(rel, content string) string {
		t.Helper()
		full := filepath.Join(ws, filepath.FromSlash(rel))
		if err := os.WriteFile(full, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		return full
	}
	mustWrite("tsconfig.json", `{"compilerOptions":{"strict":true,"noEmit":true}}`)
	mustWrite("math.ts", "export function add(a: number, b: number): number {\n  return a + b;\n}\n")
	appFile := mustWrite("app.ts", "import { add } from './math';\nexport const total: number = add('bad', 2);\n")

	mgr := NewManager()
	defer mgr.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	diag, handled := mgr.DiagnoseFile(ctx, ws, appFile)
	if !handled || !strings.Contains(diag, "[typescript LSP]") || !strings.Contains(diag, "error") {
		t.Fatalf("expected typescript-language-server to catch type error, handled=%v diag=%q", handled, diag)
	}
	defs, sid, err := mgr.Definition(ctx, ws, appFile, 2, 0, "add")
	if err != nil || sid != "typescript" || len(defs) == 0 || defs[0].RelPath != "math.ts" {
		t.Fatalf("expected TS definition in math.ts, sid=%q defs=%+v err=%v", sid, defs, err)
	}
	hover, _, err := mgr.Hover(ctx, ws, appFile, 2, 0, "add")
	if err != nil || !strings.Contains(hover, "add") {
		t.Fatalf("expected TS hover for add, got %q (err=%v)", hover, err)
	}
}

func TestManagerRealBasedPyrightLSPSmoke(t *testing.T) {
	if _, err := exec.LookPath("basedpyright-langserver"); err != nil {
		t.Skip("basedpyright-langserver not installed on PATH")
	}
	ws := t.TempDir()
	mustWrite := func(rel, content string) string {
		t.Helper()
		full := filepath.Join(ws, filepath.FromSlash(rel))
		if err := os.WriteFile(full, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		return full
	}
	mustWrite("pyproject.toml", "[project]\nname = \"smoke\"\n")
	appFile := mustWrite("app.py", "def greet(name: str) -> str:\n    return name\n\nx: int = greet('hi')\n")

	mgr := NewManager()
	defer mgr.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	diag, handled := mgr.DiagnoseFile(ctx, ws, appFile)
	if !handled || !strings.Contains(diag, "[pyright LSP]") || !strings.Contains(diag, "error") {
		t.Fatalf("expected basedpyright-langserver to catch type error, handled=%v diag=%q", handled, diag)
	}
	hover, sid, err := mgr.Hover(ctx, ws, appFile, 4, 0, "greet")
	if err != nil || sid != "pyright" || !strings.Contains(hover, "greet") {
		t.Fatalf("expected Python hover for greet, sid=%q hover=%q err=%v", sid, hover, err)
	}

	// Follow the same notify-then-check sequence as native file edits.
	mustWrite("app.py", "x: int = 1\n")
	mgr.NotifyFileChanged(ws, appFile)
	clean, handled := mgr.DiagnoseFile(ctx, ws, appFile)
	if !handled || !strings.HasPrefix(clean, "Passed:") {
		t.Fatalf("expected current clean revision, got %q", clean)
	}
	mustWrite("app.py", "x: int = 'hello'\n")
	mgr.NotifyFileChanged(ws, appFile)
	broken, handled := mgr.DiagnoseFile(ctx, ws, appFile)
	if !handled || !strings.Contains(broken, "1 error(s)") {
		t.Fatalf("expected current broken revision, got %q", broken)
	}

}
