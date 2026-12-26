package starlarkcap_test

import (
	"encoding/json"
	"testing"
	"testing/fstest"

	"github.com/craggy-io/capability-services/registry"
	"github.com/craggy-io/capability-services/starlarkcap"
	"github.com/craggy-io/foundation-kit/bundle"
)

func TestCapabilityFileAndTestsHaveDeterministicStdlibAndSchemaEnum(t *testing.T) {
	fsys := fstest.MapFS{
		"bundle.yaml": &fstest.MapFile{Data: []byte(`apiVersion: craggy.io/bundle/v2
metadata:
  id: test.stdlib
  version: 0.1.0
resources:
  - id: demo
    format: capability.script@1
    path: src/demo.star
  - id: demo-test
    format: craggy.script-test@1
    path: tests/demo_test.star
`)},
		"src/helper.star": &fstest.MapFile{Data: []byte(`
def digest_payload(obj):
    s = json.encode(obj)
    return {"json": s, "fnv": hash.fnv64(s), "sha": hash.sha256(s), "root": int(math.sqrt(16.0))}
`)},
		"src/demo.star": &fstest.MapFile{Data: []byte(`
load("./helper.star", "digest_payload")

def _run(ctx, inp):
    parsed = json.decode(inp.get("raw", ""), default = {"fallback": True})
    return digest_payload({"op": inp["op"], "parsed": parsed})

capability(
    name = "demo.inspect",
    effects = ["read_only", "idempotent"],
    input = {
        "op": schema.enum(["check", "list"], required = True),
        "raw": schema.string(default = ""),
        "limit": schema.int(minimum = 1, maximum = 100, default = 10),
    },
    output = schema.object({
        "json": schema.string(required = True),
        "fnv": schema.string(required = True),
        "sha": schema.string(required = True),
        "root": schema.int(required = True),
    }),
    run = _run,
)
`)},
		"tests/demo_test.star": &fstest.MapFile{Data: []byte(`
def test_stdlib_and_enum():
    out = demo.inspect(op = "check", raw = '{"b":2,"a":1}')
    assert.eq(out["json"], '{"op":"check","parsed":{"a":1,"b":2}}')
    assert.eq(out["root"], 4)
    assert.eq(len(out["fnv"]), 16)
    assert.eq(len(out["sha"]), 64)
`)},
	}

	r := registry.New()
	defer r.Close()
	if _, err := starlarkcap.Load(t.Context(), r, []bundle.Source{bundle.Embedded("test.stdlib", fsys)}, starlarkcap.LoadOptions{}); err != nil {
		t.Fatalf("Load: %v", err)
	}
	raw, err := r.View(registry.All).Invoke(t.Context(), "demo.inspect", json.RawMessage(`{"op":"check","raw":"not-json"}`))
	if err != nil {
		t.Fatalf("Invoke: %v", err)
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	if out["json"] != `{"op":"check","parsed":{"fallback":true}}` {
		t.Fatalf("unexpected output: %#v", out)
	}
	starlarkcap.Test(t, r, fsys, starlarkcap.LoadOptions{})
}
