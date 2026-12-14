package starlarkcap_test

import (
	"reflect"
	"testing"

	"github.com/craggy-io/capability-services/registry"
	"github.com/craggy-io/capability-services/starlarkcap"
)

func TestStarlarkArtifactFieldsAndProvenance(t *testing.T) {
	r := baseRegistry(t)
	src := `
capability(
	name = "apk.decompile",
	input = {
		"apk": schema.string(required = True, artifact = True),
		"extras": schema.list(items = schema.string(artifact = True)),
		"flags": schema.string(),
	},
	output = {
		"tree": schema.string(required = True, artifact = True),
	},
	provenance = "derived",
	run = lambda ctx, i: {"tree": i["apk"]},
)
capability(
	name = "apk.explicit",
	input = {"src": schema.string(required = True)},
	output = {"dst": schema.string(required = True)},
	artifact_inputs = ["src"],
	artifact_outputs = ["dst"],
	provenance = "derived",
	run = lambda ctx, i: {"dst": i["src"]},
)
`
	if _, err := load(r, "apk", "apk.star", src, starlarkcap.LoadOptions{}); err != nil {
		t.Fatalf("load: %v", err)
	}
	e, ok := r.Get("apk.decompile")
	if !ok {
		t.Fatal("apk.decompile missing")
	}
	if !reflect.DeepEqual(e.ArtifactInputs, []string{"apk", "extras[]"}) {
		t.Fatalf("apk.decompile ArtifactInputs = %v", e.ArtifactInputs)
	}
	if !reflect.DeepEqual(e.ArtifactOutputs, []string{"tree"}) {
		t.Fatalf("apk.decompile ArtifactOutputs = %v", e.ArtifactOutputs)
	}
	if e.Provenance != registry.ProvenanceDerived {
		t.Fatalf("apk.decompile Provenance = %q", e.Provenance)
	}

	e2, ok := r.Get("apk.explicit")
	if !ok {
		t.Fatal("apk.explicit missing")
	}
	if !reflect.DeepEqual(e2.ArtifactInputs, []string{"src"}) || !reflect.DeepEqual(e2.ArtifactOutputs, []string{"dst"}) || e2.Provenance != registry.ProvenanceDerived {
		t.Fatalf("apk.explicit = %+v", e2)
	}

	// Bad explicit field name fails load cleanly.
	bad := `
capability(
	name = "apk.bad",
	input = {"src": schema.string()},
	artifact_inputs = ["typo"],
	run = lambda ctx, i: {},
)
`
	if _, err := load(r, "apk", "bad.star", bad, starlarkcap.LoadOptions{}); registry.CodeOf(err) != registry.Invalid {
		t.Fatalf("bad artifact_inputs err = %v, want Invalid", err)
	}
}
