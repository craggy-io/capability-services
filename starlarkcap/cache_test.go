package starlarkcap_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/craggy-io/capability-services/registry"
	"github.com/craggy-io/capability-services/starlarkcap"
)

func TestLoadCachePolicyAndLastCallMeta(t *testing.T) {
	hits := map[string]int{}
	cacheStubMW := func(next registry.Handler, c registry.Capability) registry.Handler {
		return func(ctx context.Context, in json.RawMessage) (any, error) {
			if c.Cache != nil && c.Cache.Kind == registry.CacheDeterministic {
				hits[c.Name]++
				if hits[c.Name] > 1 {
					registry.RecordCallOutcome(ctx, registry.CallOutcome{
						CacheReused: true,
						CacheKey:    "sha256:cached123",
						CacheReason: "hit",
					})
					return map[string]any{"treeId": "sha256:tree1"}, nil
				}
				registry.RecordCallOutcome(ctx, registry.CallOutcome{
					CacheReused: false,
					CacheKey:    "sha256:cached123",
					CacheReason: "no_entry",
				})
			}
			return next(ctx, in)
		}
	}

	r := registry.New(registry.Use(cacheStubMW))
	defer r.Close()

	src := `
def _inner(ctx, inp):
    return {"treeId": "sha256:tree1"}

capability(
    name = "demo.build-inner",
    input = {
        "artifactId": schema.string(required = True, artifact = True),
        "lang": schema.string(required = True),
        "force": schema.boolean(default = False),
    },
    output = {
        "treeId": schema.string(required = True, artifact = True),
    },
    cache = {
        "kind": "deterministic",
        "inputs": ["artifactId"],
        "params": ["lang"],
        "env_profiles": ["codeql-database"],
        "force_param": "force",
        "recheck": {"every": 25},
        "compare": ["treeId"],
    },
    run = _inner,
)

def _outer(ctx, inp):
    res = ctx.call("demo.build-inner", artifactId = inp["artifactId"], lang = inp["lang"])
    meta = ctx.last_call_meta()
    return {
        "treeId": res["treeId"],
        "reused": meta["reused"],
        "cacheKey": meta["cache_key"],
        "reason": meta["reason"],
    }

capability(
    name = "demo.build",
    requires = ["demo.build-inner@1"],
    input = {
        "artifactId": schema.string(required = True, artifact = True),
        "lang": schema.string(required = True),
    },
    output = {
        "treeId": schema.string(required = True, artifact = True),
        "reused": schema.boolean(required = True),
        "cacheKey": schema.string(required = True),
        "reason": schema.string(required = True),
    },
    run = _outer,
)
`
	if _, err := load(r, "demo", "demo.star", src, starlarkcap.LoadOptions{}); err != nil {
		t.Fatalf("load valid cache script: %v", err)
	}

	e, ok := r.Get("demo.build-inner")
	if !ok || e.Cache == nil || e.Cache.Kind != "deterministic" || e.Cache.Recheck == nil || e.Cache.Recheck.Every != 25 ||
		len(e.Cache.Compare) != 1 || e.Cache.Compare[0] != "treeId" {
		t.Fatalf("unexpected registered cache policy: %+v", e.Cache)
	}

	inRaw := json.RawMessage(`{"artifactId":"sha256:in1","lang":"java"}`)
	out1, err := r.Invoke(context.Background(), "demo.build", inRaw)
	if err != nil {
		t.Fatalf("first invoke: %v", err)
	}
	if string(out1) != `{"cacheKey":"sha256:cached123","reason":"no_entry","reused":false,"treeId":"sha256:tree1"}` {
		t.Fatalf("out1 = %s", out1)
	}

	out2, err := r.Invoke(context.Background(), "demo.build", inRaw)
	if err != nil {
		t.Fatalf("second invoke: %v", err)
	}
	if string(out2) != `{"cacheKey":"sha256:cached123","reason":"hit","reused":true,"treeId":"sha256:tree1"}` {
		t.Fatalf("out2 = %s", out2)
	}

	// Unknown cache dict key must fail compilation.
	badSrc := `
capability(
    name = "bad.op",
    input = {"x": schema.string(required = True)},
    output = {"y": schema.string(required = True)},
    cache = {"kind": "deterministic", "params": ["x"], "bogus": True},
    run = lambda ctx, i: {"y": i["x"]},
)
`
	if _, err := load(r, "bad", "bad.star", badSrc, starlarkcap.LoadOptions{}); registry.CodeOf(err) != registry.Invalid || !strings.Contains(err.Error(), "unknown field") {
		t.Fatalf("expected Invalid for unknown cache key, got %v", err)
	}
}
