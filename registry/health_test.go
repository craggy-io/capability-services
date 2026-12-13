package registry

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/google/jsonschema-go/jsonschema"
)

func TestViewHealthMatchesListWithoutCloningSchemas(t *testing.T) {
	r := New(CheckEvery(0))
	defer r.Close()
	noop := func(context.Context, json.RawMessage) (any, error) { return nil, nil }
	if err := r.Add(
		Capability{Name: "alpha.ready", Version: 1, Title: "a", Input: &jsonschema.Schema{Type: "object"}, Handler: noop},
		Capability{Name: "beta.down", Version: 1, Title: "b", Input: &jsonschema.Schema{Type: "object"}, Handler: noop,
			Check: func(context.Context) error { return errors.New("offline") }},
		Capability{Name: "gamma.old", Version: 1, Title: "g1", Handler: noop},
		Capability{Name: "gamma.old", Version: 2, Title: "g2", Handler: noop},
	); err != nil {
		t.Fatal(err)
	}

	got := r.View(All).Health()
	if len(got) != 3 {
		t.Fatalf("Health() len = %d, want 3: %+v", len(got), got)
	}
	if got[0].Ref != "alpha.ready@1" || !got[0].Ready || got[0].CheckError != "" {
		t.Errorf("got[0] = %+v", got[0])
	}
	if got[1].Ref != "beta.down@1" || got[1].Ready || got[1].CheckError != "offline" {
		t.Errorf("got[1] = %+v", got[1])
	}
	if got[2].Ref != "gamma.old@2" || !got[2].Ready {
		t.Errorf("got[2] = %+v", got[2])
	}

	filtered := r.View(func(c Capability) bool { return c.Name == "beta.down" }).Health()
	if len(filtered) != 1 || filtered[0].Ref != "beta.down@1" || filtered[0].Ready {
		t.Fatalf("filtered Health() = %+v", filtered)
	}
}
