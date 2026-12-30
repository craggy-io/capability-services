package registry_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/craggy-io/capability-services/registry"
	"github.com/google/jsonschema-go/jsonschema"
)

type cacheBuildIn struct {
	ArtifactID     string `json:"artifactId" artifact:"in"`
	Language       string `json:"language"`
	Force          bool   `json:"force,omitempty"`
	TimeoutSeconds int    `json:"timeoutSeconds,omitempty"`
}

type cacheBuildOut struct {
	DatabaseID string `json:"databaseId" artifact:"out"`
}

func TestCachePolicyValidationAndProjection(t *testing.T) {
	r := registry.New()
	defer r.Close()

	err := r.Add(
		registry.Func("build.database", "Build database",
			func(_ context.Context, _ cacheBuildIn) (cacheBuildOut, error) {
				return cacheBuildOut{DatabaseID: "sha256:aaa"}, nil
			},
			registry.WithCache(registry.CachePolicy{
				Kind:         registry.CacheDeterministic,
				Inputs:       []string{"artifactId"},
				Params:       []string{"language"},
				EnvProfiles:  []string{"codeql-database"},
				ForceParam:   "force",
				TimeoutParam: "timeoutSeconds",
				Recheck:      &registry.CacheRecheck{Every: 50},
				Compare:      []string{"databaseId"},
			}),
		),
		registry.Func("lookup.listing", "Lookup listing",
			func(_ context.Context, _ struct {
				Package string `json:"package"`
			}) (struct {
				Found bool `json:"found"`
			}, error) {
				return struct {
					Found bool `json:"found"`
				}{Found: true}, nil
			},
			registry.WithCache(registry.CachePolicy{
				Kind:    registry.CacheTimed,
				Params:  []string{"package"},
				Seconds: 86400,
			}),
		),
		registry.Func("explicit.never", "Explicit never",
			func(_ context.Context, _ struct{}) (struct{}, error) {
				return struct{}{}, nil
			},
			registry.WithCache(registry.CachePolicy{Kind: registry.CacheNever}),
		),
	)
	if err != nil {
		t.Fatalf("Add valid cache policies: %v", err)
	}

	e, ok := r.Get("build.database")
	if !ok || e.Cache == nil {
		t.Fatalf("missing build.database cache policy: %+v", e)
	}
	if e.Cache.Implementation != registry.CacheImplementationResolved {
		t.Fatalf("expected default implementation=%q, got %q", registry.CacheImplementationResolved, e.Cache.Implementation)
	}
	desc := e.Descriptor()
	if desc.Cache == nil || desc.Cache.Recheck == nil || desc.Cache.Recheck.Every != 50 {
		t.Fatalf("descriptor did not project cache policy: %+v", desc.Cache)
	}
	// Mutating descriptor must not mutate snapshot.
	desc.Cache.Params[0] = "mutated"
	desc.Cache.Recheck.Every = 1
	desc.Cache.Compare[0] = "mutated"
	again, _ := r.Get("build.database")
	if again.Cache.Params[0] != "language" || again.Cache.Recheck.Every != 50 || again.Cache.Compare[0] != "databaseId" {
		t.Fatalf("mutating descriptor mutated snapshot: %+v", again.Cache)
	}
}

func TestCachePolicyRejectsInvalidDeclarations(t *testing.T) {
	noop := func(_ context.Context, _ cacheBuildIn) (cacheBuildOut, error) {
		return cacheBuildOut{}, nil
	}
	cases := []struct {
		name string
		cap  registry.Capability
		want string
	}{
		{
			name: "unknown_kind",
			cap:  registry.Func("bad.kind", "bad", noop, registry.WithCache(registry.CachePolicy{Kind: "forever"})),
			want: "unknown cache policy kind",
		},
		{
			name: "never_with_extra_fields",
			cap:  registry.Func("bad.never", "bad", noop, registry.WithCache(registry.CachePolicy{Kind: "never", Params: []string{"language"}})),
			want: "accepts no other policy fields",
		},
		{
			name: "never_with_compare",
			cap:  registry.Func("bad.nevercompare", "bad", noop, registry.WithCache(registry.CachePolicy{Kind: "never", Compare: []string{"databaseId"}})),
			want: "accepts no other policy fields",
		},
		{
			name: "compare_unknown_output",
			cap: registry.Func("bad.compare", "bad", noop, registry.WithCache(registry.CachePolicy{
				Kind: registry.CacheDeterministic, Compare: []string{"nope"},
			})),
			want: "is not in output schema",
		},
		{
			name: "compare_twice",
			cap: registry.Func("bad.comparetwice", "bad", noop, registry.WithCache(registry.CachePolicy{
				Kind: registry.CacheDeterministic, Compare: []string{"databaseId", " databaseId"},
			})),
			want: "appears twice",
		},
		{
			name: "compare_optional_output",
			cap: registry.Func("bad.compareoptional", "bad", func(_ context.Context, _ cacheBuildIn) (struct {
				Digest string `json:"digest,omitempty"`
			}, error) {
				panic("not called")
			}, registry.WithCache(registry.CachePolicy{Kind: registry.CacheDeterministic, Compare: []string{"digest"}})),
			want: "must be a required output",
		},
		{
			name: "compare_on_timed",
			cap: registry.Func("bad.comparetimed", "bad", noop, registry.WithCache(registry.CachePolicy{
				Kind: registry.CacheTimed, Seconds: 60, Compare: []string{"databaseId"},
			})),
			want: "only supported on deterministic policies",
		},
		{
			name: "omitted_input_field",
			cap: registry.Func("bad.omitted", "bad", noop, registry.WithCache(registry.CachePolicy{
				Kind:   registry.CacheDeterministic,
				Inputs: []string{"artifactId"},
				Params: []string{"language"}, // omits force and timeoutSeconds
			})),
			want: "omitted from cache policy",
		},
		{
			name: "unknown_policy_field",
			cap: registry.Func("bad.unknown", "bad", noop, registry.WithCache(registry.CachePolicy{
				Kind:         registry.CacheDeterministic,
				Inputs:       []string{"artifactId"},
				Params:       []string{"language", "doesNotExist"},
				ForceParam:   "force",
				TimeoutParam: "timeoutSeconds",
			})),
			want: "not in input schema",
		},
		{
			name: "overlapping_roles",
			cap: registry.Func("bad.overlap", "bad", noop, registry.WithCache(registry.CachePolicy{
				Kind:         registry.CacheDeterministic,
				Inputs:       []string{"artifactId"},
				Params:       []string{"artifactId", "language"},
				ForceParam:   "force",
				TimeoutParam: "timeoutSeconds",
			})),
			want: "overlapping cache roles",
		},
		{
			name: "artifact_in_params",
			cap: registry.Func("bad.artparam", "bad", noop, registry.WithCache(registry.CachePolicy{
				Kind:         registry.CacheDeterministic,
				Params:       []string{"artifactId", "language"},
				ForceParam:   "force",
				TimeoutParam: "timeoutSeconds",
			})),
			want: "must be declared in cache.inputs",
		},
		{
			name: "non_artifact_in_inputs",
			cap: registry.Func("bad.paramin", "bad", noop, registry.WithCache(registry.CachePolicy{
				Kind:         registry.CacheDeterministic,
				Inputs:       []string{"artifactId", "language"},
				ForceParam:   "force",
				TimeoutParam: "timeoutSeconds",
			})),
			want: "not a declared artifact input",
		},
		{
			name: "open_input_schema",
			cap: registry.Capability{
				Name:    "bad.open",
				Input:   &jsonschema.Schema{Type: "object", Properties: map[string]*jsonschema.Schema{"x": {Type: "string"}}},
				Output:  &jsonschema.Schema{Type: "object"},
				Cache:   &registry.CachePolicy{Kind: registry.CacheDeterministic, Params: []string{"x"}},
				Handler: func(context.Context, json.RawMessage) (any, error) { return map[string]any{}, nil },
			},
			want: "closed object input schema",
		},
		{
			name: "nil_output_schema",
			cap: registry.Func("bad.noout", "bad", noop,
				registry.WithOutput(nil),
				registry.WithCache(registry.CachePolicy{
					Kind:         registry.CacheDeterministic,
					Inputs:       []string{"artifactId"},
					Params:       []string{"language"},
					ForceParam:   "force",
					TimeoutParam: "timeoutSeconds",
				})),
			want: "requires a non-nil output schema",
		},
		{
			name: "timed_without_seconds",
			cap: registry.Func("bad.timed", "bad", noop, registry.WithCache(registry.CachePolicy{
				Kind:         registry.CacheTimed,
				Inputs:       []string{"artifactId"},
				Params:       []string{"language"},
				ForceParam:   "force",
				TimeoutParam: "timeoutSeconds",
			})),
			want: "requires seconds",
		},
		{
			name: "deterministic_with_seconds",
			cap: registry.Func("bad.detsec", "bad", noop, registry.WithCache(registry.CachePolicy{
				Kind:         registry.CacheDeterministic,
				Inputs:       []string{"artifactId"},
				Params:       []string{"language"},
				ForceParam:   "force",
				TimeoutParam: "timeoutSeconds",
				Seconds:      60,
			})),
			want: "must not set seconds",
		},
		{
			name: "excluded_gate_capability",
			cap: registry.Func("gates.evaluate", "bad", noop, registry.WithCache(registry.CachePolicy{
				Kind:         registry.CacheDeterministic,
				Inputs:       []string{"artifactId"},
				Params:       []string{"language"},
				ForceParam:   "force",
				TimeoutParam: "timeoutSeconds",
			})),
			want: "ineligible for cache policy",
		},
		{
			name: "destructive_capability",
			cap: registry.Func("bad.destructive", "bad", noop,
				registry.WithEffects(registry.Destructive),
				registry.WithCache(registry.CachePolicy{
					Kind:         registry.CacheDeterministic,
					Inputs:       []string{"artifactId"},
					Params:       []string{"language"},
					ForceParam:   "force",
					TimeoutParam: "timeoutSeconds",
				})),
			want: "destructive capability",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := registry.New()
			defer r.Close()
			err := r.Add(tc.cap)
			if registry.CodeOf(err) != registry.Invalid || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Add(%s) = %v, want Invalid containing %q", tc.name, err, tc.want)
			}
		})
	}
}

func TestApplySchemaDefaultsPreservesNullVsAbsentAndArrayOrder(t *testing.T) {
	s := &jsonschema.Schema{
		Type: "object",
		Properties: map[string]*jsonschema.Schema{
			"mode":  {Type: "string", Default: json.RawMessage(`"auto"`)},
			"opt":   {Types: []string{"string", "null"}},
			"items": {Type: "array", Items: &jsonschema.Schema{Type: "string"}},
			"nested": {
				Type: "object",
				Properties: map[string]*jsonschema.Schema{
					"limit": {Type: "integer", Default: json.RawMessage(`10`)},
				},
				Default: json.RawMessage(`{}`),
			},
		},
	}

	n1, err := registry.ApplySchemaDefaults(s, json.RawMessage(`{"items":["b","a"]}`))
	if err != nil {
		t.Fatal(err)
	}
	n2, err := registry.ApplySchemaDefaults(s, json.RawMessage(`{"nested":{"limit":10},"mode":"auto","items":["b","a"]}`))
	if err != nil {
		t.Fatal(err)
	}
	if string(n1) != string(n2) {
		t.Fatalf("equivalent normalized inputs differed:\nn1=%s\nn2=%s", n1, n2)
	}

	// Explicit null vs absent without default must remain distinct!
	withNull, err := registry.ApplySchemaDefaults(s, json.RawMessage(`{"opt":null,"items":["b","a"]}`))
	if err != nil {
		t.Fatal(err)
	}
	if string(withNull) == string(n1) {
		t.Fatalf("explicit null collapsed onto absent property: %s", withNull)
	}

	// Array order must remain distinct!
	reordered, err := registry.ApplySchemaDefaults(s, json.RawMessage(`{"items":["a","b"]}`))
	if err != nil {
		t.Fatal(err)
	}
	if string(reordered) == string(n1) {
		t.Fatalf("reordered array collapsed onto original: %s", reordered)
	}
}

func TestCallOutcomeIsolatesGrandchildrenAndSupportsForwarding(t *testing.T) {
	var r *registry.Registry
	mw := func(next registry.Handler, c registry.Capability) registry.Handler {
		return func(ctx context.Context, in json.RawMessage) (any, error) {
			switch c.Name {
			case "demo.parent":
				registry.RecordCallOutcome(ctx, registry.CallOutcome{CacheReused: false, CacheReason: "no_entry"})
			case "demo.grandchild":
				registry.RecordCallOutcome(ctx, registry.CallOutcome{CacheReused: true, CacheKey: "sha256:grand", CacheReason: "hit"})
			case "demo.redirect":
				fctx := registry.ForwardCallOutcome(ctx)
				raw, err := r.View(nil).Invoke(fctx, "demo.target", in)
				return raw, err
			case "demo.target":
				registry.RecordCallOutcome(ctx, registry.CallOutcome{CacheReused: true, CacheKey: "sha256:target", CacheReason: "hit"})
			}
			return next(ctx, in)
		}
	}
	r = registry.New(registry.Use(mw))
	defer r.Close()

	if err := r.Add(
		registry.Func("demo.grandchild", "grandchild", func(_ context.Context, _ struct{}) (struct{}, error) {
			return struct{}{}, nil
		}),
		registry.Func("demo.parent", "parent", func(ctx context.Context, _ struct{}) (struct{}, error) {
			_, err := r.View(nil).Invoke(ctx, "demo.grandchild", nil)
			return struct{}{}, err
		}),
		registry.Func("demo.target", "target", func(_ context.Context, _ struct{}) (struct{}, error) {
			return struct{}{}, nil
		}),
		registry.Func("demo.redirect", "redirect", func(_ context.Context, _ struct{}) (struct{}, error) {
			return struct{}{}, nil
		}),
	); err != nil {
		t.Fatal(err)
	}

	// Grandchild cache hit must NOT clobber parent's non-reused outcome.
	c1, h1 := registry.WithCallOutcome(context.Background())
	if _, err := r.View(nil).Invoke(c1, "demo.parent", nil); err != nil {
		t.Fatal(err)
	}
	if got := h1.Load(); got.CacheReused || got.CacheReason != "no_entry" {
		t.Fatalf("grandchild clobbered parent outcome: %+v", got)
	}

	// Middleware redirect forwarding propagates target's cache hit to caller.
	c2, h2 := registry.WithCallOutcome(context.Background())
	if _, err := r.View(nil).Invoke(c2, "demo.redirect", nil); err != nil {
		t.Fatal(err)
	}
	if got := h2.Load(); !got.CacheReused || got.CacheKey != "sha256:target" {
		t.Fatalf("forwarded redirect outcome wrong: %+v", got)
	}
}
