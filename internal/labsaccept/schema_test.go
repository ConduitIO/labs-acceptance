package labsaccept

import (
	"encoding/json"
	"os"
	"reflect"
	"sort"
	"strings"
	"testing"
)

// TestSchemaMatchesGoType keeps schema/result.schema.json from drifting from
// the enforcing implementation.
func TestSchemaMatchesGoType(t *testing.T) {
	b, err := os.ReadFile("../../schema/result.schema.json")
	if err != nil {
		t.Fatal(err)
	}
	var s struct {
		Required   []string                  `json:"required"`
		Properties map[string]map[string]any `json:"properties"`
	}
	if err := json.Unmarshal(b, &s); err != nil {
		t.Fatal(err)
	}
	var fields []string
	rt := reflect.TypeOf(Result{})
	for i := 0; i < rt.NumField(); i++ {
		fields = append(fields, strings.Split(rt.Field(i).Tag.Get("json"), ",")[0])
	}
	sort.Strings(fields)
	req := append([]string(nil), s.Required...)
	sort.Strings(req)
	var props []string
	for k := range s.Properties {
		props = append(props, k)
	}
	sort.Strings(props)
	if !reflect.DeepEqual(fields, req) || !reflect.DeepEqual(fields, props) {
		t.Fatalf("fields differ:\n go: %v\n required: %v\n properties: %v", fields, req, props)
	}
	var enum []string
	for _, v := range s.Properties["outcome"]["enum"].([]any) {
		enum = append(enum, v.(string))
	}
	var want []string
	for _, o := range AllOutcomes {
		want = append(want, string(o))
	}
	if !reflect.DeepEqual(enum, want) {
		t.Fatalf("outcome enum differs:\n schema: %v\n go: %v", enum, want)
	}
}
