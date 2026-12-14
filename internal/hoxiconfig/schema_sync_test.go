package hoxiconfig

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"testing"

	"github.com/hoxiai/hoxi-agent/agent"
)

func TestHostSchemaPermissionNamesMatchHoxiAgentConfig(t *testing.T) {
	rawSchema, err := os.ReadFile(filepath.Join("..", "..", "schemas", "hoxi.schema.json"))
	if err != nil {
		t.Fatalf("read schemas/hoxi.schema.json: %v", err)
	}
	var schema struct {
		Properties struct {
			Permission struct {
				PropertyNames struct {
					Enum []string `json:"enum"`
				} `json:"propertyNames"`
			} `json:"permission"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(rawSchema, &schema); err != nil {
		t.Fatalf("parse schemas/hoxi.schema.json: %v", err)
	}
	schemaSet := make(map[string]bool, len(schema.Properties.Permission.PropertyNames.Enum))
	for _, name := range schema.Properties.Permission.PropertyNames.Enum {
		if schemaSet[name] {
			t.Fatalf("duplicate permission name in schema: %q", name)
		}
		schemaSet[name] = true
	}
	allowed := PermissionNames()
	// The standalone host is pinned to the pre-audio SDK. The extension
	// negotiates these two optional schemas using the same SDK capability
	// check. Require exact agreement between advertised and validated tools,
	// including fail-closed config loading on the old SDK.
	sdk, negotiates := any(&agent.TurnRequest{}).(interface{ SupportsHostTool(string) bool })
	for _, name := range []string{"hoxi_music", "hoxi_sound"} {
		supported := negotiates && sdk.SupportsHostTool(name)
		if !schemaSet[name] || allowed[name] != supported {
			t.Fatalf("%s: host schema=%v SDK tool=%v SDK permission=%v", name, schemaSet[name], supported, allowed[name])
		}
		root := t.TempDir()
		if err := os.WriteFile(filepath.Join(root, FileName), []byte(`{"permission":{"`+name+`":"deny"}}`), 0600); err != nil {
			t.Fatal(err)
		}
		doc, err := Load(root)
		if (err == nil) != supported || (supported && ToolAction(doc, name) != "deny") {
			t.Fatalf("%s: inconsistent permission validation: %v", name, err)
		}
		if !supported {
			delete(schemaSet, name)
		}
	}
	if !reflect.DeepEqual(schemaSet, allowed) {
		var onlySchema, onlyCode []string
		for k := range schemaSet {
			if !allowed[k] {
				onlySchema = append(onlySchema, k)
			}
		}
		for k := range allowed {
			if !schemaSet[k] {
				onlyCode = append(onlyCode, k)
			}
		}
		sort.Strings(onlySchema)
		sort.Strings(onlyCode)
		t.Fatalf("schemas/hoxi.schema.json permission enum drifted from hoxi-agent/hoxiconfig: onlySchema=%v onlyCode=%v", onlySchema, onlyCode)
	}
}
