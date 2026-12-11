package codeindex

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"

	"github.com/hoxiai/hoxi/internal/llm"
)

type stubConcurrentEmbedder struct{}

func (stubConcurrentEmbedder) HasEmbeddingModel() bool { return true }

func (stubConcurrentEmbedder) EmbedTexts(ctx context.Context, req llm.EmbeddingRequest) (llm.EmbeddingResponse, error) {
	if err := ctx.Err(); err != nil {
		return llm.EmbeddingResponse{}, err
	}
	vecs := make([][]float32, len(req.Inputs))
	for i := range req.Inputs {
		vecs[i] = []float32{0.6, 0.8}
	}
	return llm.EmbeddingResponse{
		ProviderID: "local",
		ModelID:    "embed-small",
		Vectors:    vecs,
	}, nil
}

func TestCodeIndexConcurrentVectorPersistAndRebuildNoRace(t *testing.T) {
	dir := t.TempDir()
	src := "package demo\n\n// " + strings.Repeat("中文文档说明", 50) + "\nfunc TargetFn() { HelperFn() }\nfunc HelperFn() {}\n"
	if err := os.WriteFile(filepath.Join(dir, "demo.go"), []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	svc := NewService(t.TempDir())
	svc.SetEmbedder(stubConcurrentEmbedder{})

	if _, err := svc.Status(dir); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 25; j++ {
				svc.MarkDirty(dir)
				_, _ = svc.SearchWithPathContext(context.Background(), dir, "how does target function work", "", 5)
			}
		}()
	}
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 25; j++ {
				_, _ = svc.WarmVectorsContext(context.Background(), dir, 16)
			}
		}()
	}
	wg.Wait()

	// Verify UTF-8 safe snippet truncation on callers/callees.
	callees, err := svc.Callees(dir, "TargetFn", "demo.go", 10)
	if err != nil {
		t.Fatal(err)
	}
	for _, hit := range callees.Callees {
		if !utf8.ValidString(hit.Snippet) {
			t.Fatalf("invalid UTF-8 in callee snippet: %q", hit.Snippet)
		}
	}

	// Verify canceled context aborts promptly.
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := svc.SearchWithPathContext(canceled, dir, "TargetFn", "", 5); err == nil {
		t.Fatal("expected canceled context to fail SearchWithPathContext")
	}

	// Verify HTTP ?contextLines=0 returns exact lines without expanding to default 5.
	mux := http.NewServeMux()
	svc.RegisterRoutes(mux)
	req := httptest.NewRequest(http.MethodGet, "/api/hoxi/code-index/inspect?directory="+dir+"&path=demo.go&startLine=4&endLine=4&contextLines=0", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("inspect HTTP %d: %s", rec.Code, rec.Body.String())
	}
	var resp InspectResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.StartLine != 4 || resp.EndLine != 4 {
		t.Fatalf("expected contextLines=0 to return lines 4..4, got %d..%d", resp.StartLine, resp.EndLine)
	}
}
