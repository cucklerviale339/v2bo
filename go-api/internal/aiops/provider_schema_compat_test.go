package aiops

import (
	"encoding/json"
	"testing"
)

// The 6.2 relay rejects uniqueItems in tool schemas before generating a reply.
func TestProviderToolSchemasAvoidUnsupportedUniqueItems(t *testing.T) {
	for _, tool := range (&Service{}).toolDefinitions() {
		var schema map[string]any
		if err := json.Unmarshal(tool.Function.Parameters, &schema); err != nil {
			t.Fatal(err)
		}
		t.Run(tool.Function.Name, func(t *testing.T) {
			var check func(any)
			check = func(value any) {
				switch v := value.(type) {
				case map[string]any:
					if _, exists := v["uniqueItems"]; exists {
						t.Error("unsupported uniqueItems in provider schema")
					}
					for _, child := range v {
						check(child)
					}
				case []any:
					for _, child := range v {
						check(child)
					}
				}
			}
			check(schema)
		})
	}
}
