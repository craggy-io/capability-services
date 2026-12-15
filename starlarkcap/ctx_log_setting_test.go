package starlarkcap_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"testing/fstest"

	"github.com/craggy-io/capability-services/registry"
	"github.com/craggy-io/capability-services/starlarkcap"
	"github.com/craggy-io/foundation-kit/bundle"
)

func TestCtxLogAndSettingHooks(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	fsys := fstest.MapFS{
		"bundle.yaml": {Data: []byte(`apiVersion: craggy.io/bundle/v1
metadata:
  id: test.hooks
  version: 0.1.0
contributions:
  - id: demo
    kind: capability.script@1
    path: src/demo.star
`)},
		"src/demo.star": {Data: []byte(`
def _run(ctx, inp):
    ctx.log("info", "starting work", count=3, tags=["a", "b"])
    ctx.log("simple message", level="warning", step=2)
    ctx.log(level="debug", message="kwarg message", ok=True)
    mode = str(inp.get("mode", "ok"))
    if mode == "secret":
        return {"val": ctx.setting("providers.openrouter.api-key", "fallback")}
    if mode == "bad_level":
        ctx.log("bogus", "bad level")
        return {}
    return {
        "page_size": ctx.setting("demo.page_size", 10),
        "missing": ctx.setting("demo.unset", "def-val"),
        "enabled": ctx.setting("demo.enabled", False),
    }

capability(name="demo.check", version=1, input={"mode": schema.string()}, run=_run)
`)},
	}

	var (
		mu   sync.Mutex
		logs []starlarkcap.LogEntry
	)

	reg := registry.New()
	defer reg.Close()

	_, err := starlarkcap.Load(ctx, reg, []bundle.Source{bundle.Embedded("test.hooks", fsys)}, starlarkcap.LoadOptions{
		Log: func(_ context.Context, e starlarkcap.LogEntry) {
			mu.Lock()
			logs = append(logs, e)
			mu.Unlock()
		},
		Setting: func(_ context.Context, bundleID, key string) (any, bool, error) {
			if bundleID != "test.hooks" {
				return nil, false, errors.New("unexpected bundle id: " + bundleID)
			}
			switch key {
			case "providers.openrouter.api-key":
				return nil, false, registry.ReasonErrorf(registry.Denied, "secret_setting_denied", "secret setting %q cannot be read from Starlark", key)
			case "demo.page_size":
				return 50, true, nil
			case "demo.enabled":
				return true, true, nil
			default:
				return nil, false, nil
			}
		},
	})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	raw, err := reg.View(nil).Invoke(ctx, "demo.check", json.RawMessage(`{}`))
	if err != nil {
		t.Fatalf("Invoke ok: %v", err)
	}
	var out struct {
		PageSize int    `json:"page_size"`
		Missing  string `json:"missing"`
		Enabled  bool   `json:"enabled"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	if out.PageSize != 50 || out.Missing != "def-val" || !out.Enabled {
		t.Fatalf("unexpected settings output: %+v", out)
	}

	mu.Lock()
	gotLogs := append([]starlarkcap.LogEntry(nil), logs...)
	mu.Unlock()
	if len(gotLogs) != 3 {
		t.Fatalf("expected 3 log entries, got %d: %+v", len(gotLogs), gotLogs)
	}
	if gotLogs[0].Bundle != "test.hooks" || gotLogs[0].Capability != "demo.check" || gotLogs[0].Level != "info" || gotLogs[0].Message != "starting work" || gotLogs[0].Pos.Line == 0 {
		t.Fatalf("unexpected log[0]: %+v", gotLogs[0])
	}
	if gotLogs[1].Level != "warn" || gotLogs[1].Message != "simple message" {
		t.Fatalf("unexpected log[1]: %+v", gotLogs[1])
	}
	if gotLogs[2].Level != "debug" || gotLogs[2].Message != "kwarg message" {
		t.Fatalf("unexpected log[2]: %+v", gotLogs[2])
	}

	// Secret setting fails closed instead of falling back to default.
	if _, err := reg.View(nil).Invoke(ctx, "demo.check", json.RawMessage(`{"mode":"secret"}`)); err == nil || !strings.Contains(err.Error(), "secret setting") {
		t.Fatalf("expected secret setting error, got %v", err)
	}
	// Invalid log level fails cleanly.
	if _, err := reg.View(nil).Invoke(ctx, "demo.check", json.RawMessage(`{"mode":"bad_level"}`)); err == nil || !strings.Contains(err.Error(), "invalid level") {
		t.Fatalf("expected invalid level error, got %v", err)
	}
}
