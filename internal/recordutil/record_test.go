// SPDX-License-Identifier: GPL-3.0-or-later

package recordutil

import (
	"encoding/json"
	"testing"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"
)

func newJSONRecord() *core.Record {
	collection := core.NewBaseCollection("json_test")
	collection.Fields.Add(&core.JSONField{Name: "value"})
	return core.NewRecord(collection)
}

func TestSetJSONPreservesJSONLikeStrings(t *testing.T) {
	values := []string{"1", "-2", "true", "false", "null", "[1,2]", `{"a":1}`, `"quoted"`, "", "text"}
	for _, want := range values {
		rec := newJSONRecord()
		if err := SetJSON(rec, "value", want); err != nil {
			t.Fatalf("SetJSON(%q): %v", want, err)
		}
		raw, ok := rec.GetRaw("value").(types.JSONRaw)
		if !ok {
			t.Fatalf("SetJSON(%q) stored %T, want types.JSONRaw", want, rec.GetRaw("value"))
		}
		var got string
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Fatalf("stored JSON for %q does not decode as string: %s: %v", want, raw, err)
		}
		if got != want {
			t.Fatalf("SetJSON(%q) stored string %q", want, got)
		}
	}
}

func TestSetJSONNilLeavesFieldUntouched(t *testing.T) {
	rec := newJSONRecord()
	if err := SetJSON(rec, "value", "before"); err != nil {
		t.Fatal(err)
	}
	if err := SetJSON(rec, "value", nil); err != nil {
		t.Fatal(err)
	}
	raw, ok := rec.GetRaw("value").(types.JSONRaw)
	if !ok || string(raw) != `"before"` {
		t.Fatalf("value after nil SetJSON = %v", rec.GetRaw("value"))
	}
}
