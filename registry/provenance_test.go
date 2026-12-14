package registry

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"

	"github.com/google/jsonschema-go/jsonschema"
)

func TestProvenanceStructTagsAndSchemaExtraction(t *testing.T) {
	type nestedIn struct {
		Base string `json:"base" artifact:"in"`
	}
	type decompileIn struct {
		APK    string     `json:"apk" artifact:"in"`
		Extras []string   `json:"extras,omitempty" artifact:"in"`
		Sub    nestedIn   `json:"sub"`
		Items  []nestedIn `json:"items,omitempty"`
		Mode   string     `json:"mode,omitempty"`
	}
	type decompileOut struct {
		Tree   string   `json:"tree" artifact:"out"`
		Others []string `json:"others,omitempty" artifact:"out"`
	}

	r := New(CheckEvery(0))
	defer r.Close()

	capab := Func("android.decompile", "Decompile APK",
		func(_ context.Context, _ decompileIn) (decompileOut, error) {
			return decompileOut{}, nil
		},
		WithProvenance(ProvenanceDerived),
	)
	if err := r.Add(capab); err != nil {
		t.Fatalf("Add: %v", err)
	}
	e, ok := r.Get("android.decompile")
	if !ok {
		t.Fatal("android.decompile missing")
	}
	wantIn := []string{"apk", "extras[]", "sub.base", "items[].base"}
	if !reflect.DeepEqual(e.ArtifactInputs, wantIn) {
		t.Fatalf("ArtifactInputs = %v, want %v", e.ArtifactInputs, wantIn)
	}
	wantOut := []string{"tree", "others[]"}
	if !reflect.DeepEqual(e.ArtifactOutputs, wantOut) {
		t.Fatalf("ArtifactOutputs = %v, want %v", e.ArtifactOutputs, wantOut)
	}
	if e.Provenance != ProvenanceDerived {
		t.Fatalf("Provenance = %q, want %q", e.Provenance, ProvenanceDerived)
	}
	// Derived schemas carry craggy-artifact-id format markers.
	if e.Input.Properties["apk"].Format != ArtifactIDFormat {
		t.Fatalf("apk format = %q", e.Input.Properties["apk"].Format)
	}
	if e.Input.Properties["extras"].Items.Format != ArtifactIDFormat {
		t.Fatalf("extras.items format = %q", e.Input.Properties["extras"].Items.Format)
	}
	if e.Output.Properties["tree"].Format != ArtifactIDFormat {
		t.Fatalf("tree format = %q", e.Output.Properties["tree"].Format)
	}

	// Descriptor projects provenance fields and copies slices independently.
	desc := e.Descriptor()
	if desc.Provenance != ProvenanceDerived || !reflect.DeepEqual(desc.ArtifactInputs, wantIn) || !reflect.DeepEqual(desc.ArtifactOutputs, wantOut) {
		t.Fatalf("Descriptor = %+v", desc)
	}
	desc.ArtifactInputs[0] = "mutated"
	e2, _ := r.Get("android.decompile")
	if e2.ArtifactInputs[0] != "apk" {
		t.Fatal("mutating Descriptor mutated registry snapshot")
	}
}

func TestProvenanceValidationAndHardExclusions(t *testing.T) {
	r := New(CheckEvery(0))
	defer r.Close()
	noop := func(context.Context, json.RawMessage) (any, error) { return map[string]any{}, nil }
	inSchema := &jsonschema.Schema{
		Type: "object",
		Properties: map[string]*jsonschema.Schema{
			"apk":   {Type: "string"},
			"count": {Type: "integer"},
			"ids":   {Type: "array", Items: &jsonschema.Schema{Type: "string"}},
		},
	}
	outSchema := &jsonschema.Schema{
		Type: "object",
		Properties: map[string]*jsonschema.Schema{
			"tree": {Type: "string"},
			"ok":   {Type: "boolean"},
		},
	}

	// Hard exclusions for ProvenanceDerived.
	for _, name := range []string{"llm.chat", "llm.complete", "agent.run", "runs.start", "runs.fork", "human.ask", "artifacts.put", "artifacts.lineage", "env.exec"} {
		err := r.Add(Capability{
			Name: name, Input: inSchema, Output: outSchema,
			ArtifactInputs: []string{"apk"}, ArtifactOutputs: []string{"tree"},
			Provenance: ProvenanceDerived, Handler: noop,
		})
		if CodeOf(err) != Invalid {
			t.Fatalf("excluded %s with provenance=derived: err = %v, want Invalid", name, err)
		}
	}

	// Unknown provenance mode rejected.
	if err := r.Add(Capability{Name: "x.badmode", Provenance: "magic", Handler: noop}); CodeOf(err) != Invalid {
		t.Fatalf("bad provenance mode err = %v, want Invalid", err)
	}

	// Non-existent input field rejected.
	if err := r.Add(Capability{
		Name: "x.missing", Input: inSchema, ArtifactInputs: []string{"nope"}, Handler: noop,
	}); CodeOf(err) != Invalid {
		t.Fatalf("missing input field err = %v, want Invalid", err)
	}

	// Non-string input field rejected.
	if err := r.Add(Capability{
		Name: "x.nonstring", Input: inSchema, ArtifactInputs: []string{"count"}, Handler: noop,
	}); CodeOf(err) != Invalid {
		t.Fatalf("non-string input field err = %v, want Invalid", err)
	}

	// Non-array field with [] suffix rejected.
	if err := r.Add(Capability{
		Name: "x.notarr", Input: inSchema, ArtifactInputs: []string{"apk[]"}, Handler: noop,
	}); CodeOf(err) != Invalid {
		t.Fatalf("non-array with [] err = %v, want Invalid", err)
	}

	// Non-string output field rejected.
	if err := r.Add(Capability{
		Name: "x.badout", Input: inSchema, Output: outSchema, ArtifactOutputs: []string{"ok"}, Handler: noop,
	}); CodeOf(err) != Invalid {
		t.Fatalf("non-string output field err = %v, want Invalid", err)
	}

	// Unstructured output (Output == nil, e.g. MCP tool) accepts valid explicit ArtifactOutputs syntax.
	if err := r.Add(Capability{
		Name: "mcp.tool", Input: inSchema, Output: nil,
		ArtifactInputs: []string{"apk", "ids[]"}, ArtifactOutputs: []string{"result.artifact"},
		Provenance: ProvenanceDerived, Handler: noop,
	}); err != nil {
		t.Fatalf("mcp.tool with nil output schema rejected: %v", err)
	}
}
