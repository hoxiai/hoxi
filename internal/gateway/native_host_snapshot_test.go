package gateway

import (
	"net/http"
	"strings"
	"testing"
)

func TestBrowserSnapshotOmitsSelectorsFromModelOutputOnly(t *testing.T) {
	longSel := "body > div:nth-of-type(3) > main > section:nth-of-type(2) > form > button:nth-of-type(4)"
	raw := `{"url":"https://example.com","snapshot":{"text":"Checkout","controls":[` +
		`{"ref":"@e1","selector":"` + longSel + `","tag":"button","text":"Pay"},` +
		`{"selector":"#orphan","tag":"a","text":"No ref"}]}}`
	res, err := extractHostActionResult("hoxi_browser", http.StatusOK, []byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(res.Output, longSel) {
		t.Fatalf("model output must not carry selectors for controls that have refs: %s", res.Output)
	}
	for _, want := range []string{`"ref":"@e1"`, `"text":"Pay"`, `"text":"Checkout"`, `"selector":"#orphan"`} {
		if !strings.Contains(res.Output, want) {
			t.Fatalf("model output lost %s: %s", want, res.Output)
		}
	}
	snap, _ := res.Metadata["snapshot"].(map[string]any)
	controls, _ := snap["controls"].([]any)
	first, _ := controls[0].(map[string]any)
	if first["selector"] != longSel {
		t.Fatalf("metadata must keep the original selector, got %v", first["selector"])
	}
}

func TestComputerResultIsNotSnapshotCompacted(t *testing.T) {
	raw := `{"snapshot":{"controls":[{"ref":"@e1","selector":"#keep"}]}}`
	res, err := extractHostActionResult("hoxi_computer", http.StatusOK, []byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Output, `"selector":"#keep"`) {
		t.Fatalf("non-browser tools must be passed through unchanged: %s", res.Output)
	}
}

func TestComputerElementsCompactedForModelOnly(t *testing.T) {
	raw := `{"windowID":"win-1","elements":[` +
		`{"id":1,"windowID":"win-1","role":"AXButton","name":"Save","secure":false,"bounds":{"x":510.4,"y":220.6,"width":80.2,"height":32.8},"windowBounds":{"x":10.4,"y":20.6,"width":80.2,"height":32.8}},` +
		`{"id":2,"windowID":"win-1","role":"AXSecureTextField","name":"","secure":true,"bounds":{"x":510,"y":260,"width":200,"height":30}}` +
		`]}`
	res, err := extractHostActionResult("hoxi_computer", http.StatusOK, []byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(res.Output, `"bounds":{"height":32.8`) || strings.Contains(res.Output, `"secure":false`) {
		t.Fatalf("expected redundant bounds and secure:false stripped from model view: %s", res.Output)
	}
	if !strings.Contains(res.Output, `"windowBounds":{"height":33,"width":80,"x":10,"y":21}`) {
		t.Fatalf("expected rounded windowBounds in model view: %s", res.Output)
	}
	if !strings.Contains(res.Output, `"secure":true`) {
		t.Fatalf("expected secure:true preserved in model view: %s", res.Output)
	}
	// Original Metadata must remain untouched.
	elems, _ := res.Metadata["elements"].([]any)
	first, _ := elems[0].(map[string]any)
	if first["windowID"] != "win-1" || first["bounds"] == nil {
		t.Fatalf("metadata must keep full original element fields, got %+v", first)
	}
}

func TestNormalizeComputerAgentInputCoercesBatchSteps(t *testing.T) {
	in := []byte(`{"action":"batch","windowID":42,"steps":[{"action":"click","elementID":"7","clickCount":2.0}]}`)
	got := string(normalizeComputerAgentInput(in))
	if !strings.Contains(got, `"windowID":"42"`) || !strings.Contains(got, `"elementID":7`) || !strings.Contains(got, `"clickCount":2`) {
		t.Fatalf("expected coerced batch fields, got %s", got)
	}
}
