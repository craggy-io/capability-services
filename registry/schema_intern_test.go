package registry

import (
	"context"
	"encoding/json"
	"runtime"
	"testing"
	"time"

	"github.com/google/jsonschema-go/jsonschema"
)

func echoCap(name string, in *jsonschema.Schema) Capability {
	return Capability{Name: name, Input: in, Handler: func(context.Context, json.RawMessage) (any, error) { return nil, nil }}
}

func newInput() *jsonschema.Schema {
	return &jsonschema.Schema{Type: "object", Required: []string{"a"}, Properties: map[string]*jsonschema.Schema{
		"a": {Type: "string", Description: "a field"}, "b": {Type: "array", Items: &jsonschema.Schema{Type: "integer"}}}}
}

// Equal schemas registered in different registries share one owned copy
// and one resolution; the caller's schema is never the stored one.
func TestEqualSchemasShareOneResolution(t *testing.T) {
	r1, r2 := New(), New()
	defer r1.Close()
	defer r2.Close()
	s1, s2 := newInput(), newInput()
	if err := r1.Add(echoCap("demo.one", s1)); err != nil {
		t.Fatal(err)
	}
	if err := r2.Add(echoCap("demo.two", s2)); err != nil {
		t.Fatal(err)
	}
	a := r1.snap.Load().caps[capKey{"demo.one", 1}]
	b := r2.snap.Load().caps[capKey{"demo.two", 1}]
	if a.inRes != b.inRes || a.capab.Input != b.capab.Input {
		t.Fatal("equal schemas were not shared")
	}
	if a.capab.Input == s1 || a.capab.Input == s2 || a.inRes.Schema() != a.capab.Input {
		t.Fatal("stored schema is not a registry-owned copy")
	}
	// Mutating what a caller registered changes nothing stored.
	s1.Properties["a"].Type = "number"
	s1.Required = nil
	if _, err := normalizeInput(a, json.RawMessage(`{"a":"x"}`)); err != nil {
		t.Fatalf("validation changed after the caller mutated its schema: %v", err)
	}
	// A different schema is not shared, even when it differs only deeply.
	s3 := newInput()
	s3.Properties["b"].Items.Type = "string"
	if err := r2.Add(echoCap("demo.three", s3)); err != nil {
		t.Fatal(err)
	}
	if r2.snap.Load().caps[capKey{"demo.three", 1}].inRes == b.inRes {
		t.Fatal("different schemas were shared")
	}
}

// Nil and empty collections are told apart, and map order does not matter.
func TestSchemaHashFollowsDeepEquality(t *testing.T) {
	a := &jsonschema.Schema{Properties: map[string]*jsonschema.Schema{"x": {Type: "string"}, "y": {Type: "integer"}}}
	b := &jsonschema.Schema{Properties: map[string]*jsonschema.Schema{"y": {Type: "integer"}, "x": {Type: "string"}}}
	ha, _ := hashSchema(a)
	hb, _ := hashSchema(b)
	if ha != hb {
		t.Fatal("equal schemas hashed differently")
	}
	_, ra, _ := internSchema(&jsonschema.Schema{Type: "object", Required: []string{}})
	_, rb, _ := internSchema(&jsonschema.Schema{Type: "object"})
	if ra == rb {
		t.Fatal("a non-nil empty slice was shared with a nil one")
	}
}

// A cycle is reported by Resolve, not by a crash while hashing.
func TestCyclicSchemaIsRejected(t *testing.T) {
	s := &jsonschema.Schema{Type: "object"}
	s.Properties = map[string]*jsonschema.Schema{"self": s}
	if _, ok := hashSchema(s); ok {
		t.Fatal("cycle not detected")
	}
	r := New()
	defer r.Close()
	if err := r.Add(echoCap("demo.cycle", s)); err == nil {
		t.Fatal("cyclic schema registered")
	}
}

// Shared entries leave the table once no registration holds them.
func TestSharedSchemasAreReleased(t *testing.T) {
	s := &jsonschema.Schema{Type: "object", Description: "released-schema-test"}
	key, _ := hashSchema(s)
	func() {
		r := New()
		if err := r.Add(echoCap("demo.released", s)); err != nil {
			t.Fatal(err)
		}
		r.Close()
	}()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		runtime.GC()
		schemaTable.Lock()
		_, held := schemaTable.buckets[key]
		schemaTable.Unlock()
		if !held {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("schema table kept an entry no registration holds")
}

func BenchmarkInternSchema(b *testing.B) {
	for b.Loop() {
		internSchema(newInput())
	}
}

func BenchmarkCloneAndResolveSchema(b *testing.B) {
	for b.Loop() {
		resolveSchema(cloneSchema(newInput()))
	}
}
