package gateway

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestWorkflowCatalogCompleteOrUnavailable(t *testing.T) {
	for _, cycle := range []bool{false, true} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var req struct{ Params struct{ Cursor string } }
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Error(err)
				return
			}
			if req.Params.Cursor == "" || cycle {
				_, _ = w.Write([]byte(`{"result":{"tools":[{"name":"a"}],"nextCursor":"opaque+/="}}`))
				return
			}
			if req.Params.Cursor != "opaque+/=" {
				t.Error(req.Params.Cursor)
			}
			_, _ = w.Write([]byte(`{"result":{"tools":[{"name":"b","annotations":{"destructiveHint":true}}]}}`))
		}))
		g := &Gateway{}
		tools, err := g.listToolsFromWorkflowEndpoint(t.Context(), workflowMCPEndpoint{URL: srv.URL, ServerName: "demo"})
		srv.Close()
		if cycle {
			if err == nil || len(tools) > 0 {
				t.Fatal(err, tools)
			}
		} else if err != nil || len(tools) != 2 || !tools[1].DestructiveHint {
			t.Fatal(err, tools)
		}
	}
}
