package hoxiconfig

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"testing"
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
