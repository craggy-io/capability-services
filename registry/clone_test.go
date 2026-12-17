package registry

import (
	"encoding/json"
	"testing"

	"github.com/google/jsonschema-go/jsonschema"
)

// A cloned schema shares nothing mutable with its source: rewriting any
// slice, map, pointer or nested value of the clone leaves the source as it
// was, and the clone's JSON form equals the source's.
func TestCloneSchemaSharesNothing(t *testing.T) {
	min := 1.0
	var c any = map[string]any{"k": []any{"v"}}
	src := &jsonschema.Schema{Type: "object", Required: []string{"a"}, Enum: []any{"x", map[string]any{"y": 1}},
		Const: &c, Minimum: &min, Default: json.RawMessage(`{"a":1}`), Extra: map[string]any{"x-k": []any{1}},
		Properties: map[string]*jsonschema.Schema{"a": {Type: "string", Enum: []any{"p"}}}}
	want, _ := json.Marshal(src)

	cp := cloneSchema(src)
	if got, _ := json.Marshal(cp); string(got) != string(want) {
		t.Fatalf("clone JSON = %s, want %s", got, want)
	}
	cp.Required[0] = "changed"
	cp.Enum[1].(map[string]any)["y"] = 2
	(*cp.Const).(map[string]any)["k"].([]any)[0] = "changed"
	*cp.Minimum = 9
	cp.Default[2] = 'b'
	cp.Extra["x-k"].([]any)[0] = 2
	cp.Properties["a"].Enum[0] = "changed"
	cp.Properties["b"] = &jsonschema.Schema{}
	if got, _ := json.Marshal(src); string(got) != string(want) {
		t.Fatalf("mutating the clone rewrote the source: %s, want %s", got, want)
	}
}

// A hand-built cyclic schema is copied as the same cycle, not aliased.
func TestCloneSchemaKeepsCycles(t *testing.T) {
	src := &jsonschema.Schema{Type: "object"}
	src.Properties = map[string]*jsonschema.Schema{"self": src}
	cp := cloneSchema(src)
	if cp == src || cp.Properties["self"] != cp {
		t.Fatalf("cycle not preserved in the copy: clone %p, clone.self %p, source %p", cp, cp.Properties["self"], src)
	}
}

// A shared child reached from different fields must be cloned exactly once.
// Keep non-nil empty collections and the concrete type of extension values.
func TestCloneSchemaKeepsSharedChildrenAndEmptyValues(t *testing.T) {
	type extension struct {
		Tags  []string
		Child *jsonschema.Schema
	}
	child := &jsonschema.Schema{Type: "string", Required: []string{}}
	src := &jsonschema.Schema{
		Properties: map[string]*jsonschema.Schema{"a": child, "b": child},
		Extra: map[string]any{
			"example": extension{Tags: []string{"original"}, Child: child},
			"empty":   map[string]any{},
		},
	}
	cp := cloneSchema(src)
	got := cp.Extra["example"].(extension)
	if got.Child == child || got.Child != cp.Properties["a"] || got.Child != cp.Properties["b"] {
		t.Fatal("shared child was aliased to the source or duplicated in the clone")
	}
	if got.Child.Required == nil || cp.Extra["empty"].(map[string]any) == nil || cp.Enum != nil {
		t.Fatal("nil and non-nil empty collections must stay distinct")
	}
	got.Tags[0] = "changed"
	got.Child.Type = "number"
	cp.Extra["empty"].(map[string]any)["x"] = true
	if src.Extra["example"].(extension).Tags[0] != "original" || child.Type != "string" || len(src.Extra["empty"].(map[string]any)) != 0 {
		t.Fatal("mutating the clone changed its source")
	}
}

func BenchmarkCloneSchema(b *testing.B) {
	s := &jsonschema.Schema{Type: "object", Required: []string{"a", "b"}, Properties: map[string]*jsonschema.Schema{
		"a": {Type: "string", Description: "a field"}, "b": {Type: "array", Items: &jsonschema.Schema{Type: "integer"}}}}
	for b.Loop() {
		cloneSchema(s)
	}
}
