package toolschema

import (
	"encoding/json"
	"strings"
	"testing"

	"t10-finetune/internal/curation"
)

func TestValidate(t *testing.T) {
	def := curation.ToolDef{Name: "propose_edit", InputSchema: json.RawMessage(`{"type":"object","properties":{"record_id":{"type":"string"},"limit":{"type":"integer"}},"required":["record_id"]}`)}
	if err := Validate(def, json.RawMessage(`{"record_id":"r_1","limit":3}`)); err != nil {
		t.Fatal(err)
	}
	for args, want := range map[string]string{
		`{"limit":3}`:                   "record_id",
		`{"record_id":5}`:               "record_id",
		`{"record_id":"r","limit":"x"}`: "limit",
		`[1]`:                           "JSON object",
		`{oops`:                         "not JSON",
	} {
		err := Validate(def, json.RawMessage(args))
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: got %v, want mention of %q", args, err, want)
		}
	}
	if err := Validate(curation.ToolDef{Name: "free"}, json.RawMessage(`{"anything":1}`)); err != nil {
		t.Fatalf("tool without schema: %v", err)
	}
}
