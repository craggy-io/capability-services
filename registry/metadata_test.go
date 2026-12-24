package registry_test

import (
	"context"
	"errors"
	"slices"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/craggy-io/capability-services/registry"
)

func requireChange(t *testing.T, ch <-chan struct{}) {
	t.Helper()
	select {
	case <-ch:
	default:
		t.Fatal("update returned before the old signal closed")
	}
}

func TestMetadataProjection(t *testing.T) {
	r := registry.New(registry.CheckEvery(0))
	defer r.Close()
	a := constCap("sample.apply", "", "first", "sample.dep@1")
	a.Effects = registry.ReadOnly | registry.Idempotent
	var down atomic.Bool
	a.Check = func(context.Context) error {
		if down.Load() {
			return errors.New("not ready")
		}
		return nil
	}
	signal := r.ChangeSignal()
	mustAdd(t, r, a, echoCap("sample.dep"))
	requireChange(t, signal)
	full := r.View(nil)
	pin, err := full.Pin("sample.apply")
	if err != nil {
		t.Fatal(err)
	}
	b := constCap("sample.apply", "", "second")
	b.Version = 2
	signal = r.ChangeSignal()
	mustAdd(t, r, b)
	requireChange(t, signal)
	for _, v := range []*registry.View{full, pin.View(), full.Intersect(pin.View()), r.View(registry.Tagged("unavailable"))} {
		for _, ref := range []string{"sample.apply", "sample.apply@1", "sample.apply@2", "sample.apply@3", "unknown", ""} {
			want, exists := v.Get(ref)
			got, found := v.Metadata(ref)
			if found != exists || found && (got.Ref() != want.Ref() || got.Origin != want.Origin || got.Effects != want.Effects || got.Ready != want.Ready || !slices.Equal(got.Requires, want.Requires)) {
				t.Fatalf("%s: metadata %+v found %t, Get %+v found %t", ref, got, found, want, exists)
			}
		}
	}
	signal = r.ChangeSignal()
	down.Store(true)
	r.RefreshChecks(t.Context())
	requireChange(t, signal)
	m, ok := r.Metadata("sample.apply@1")
	if !ok || m.Ready {
		t.Fatalf("not-ready entry: %+v", m)
	}
	m.Requires[0] = "modified"
	again, _ := r.Metadata("sample.apply@1")
	if !slices.Equal(again.Requires, []string{"sample.dep@1"}) {
		t.Fatal("mutable references escaped")
	}
	signal = r.ChangeSignal()
	if err := r.Replace("sample.apply", constCap("sample.apply", "", "replacement")); err != nil {
		t.Fatal(err)
	}
	requireChange(t, signal)
	live, _ := r.Metadata("sample.apply")
	frozen, _ := pin.View().Metadata("sample.apply")
	if live.Origin.Digest != "replacement" || frozen.Origin.Digest != "first" {
		t.Fatalf("live %+v frozen %+v", live, frozen)
	}
	signal = r.ChangeSignal()
	r.Remove("sample.apply")
	requireChange(t, signal)
	if _, ok := r.Metadata("sample.apply"); ok {
		t.Fatal("unregistered metadata persisted")
	}
}

func TestMetadataDynamicFilterSeesFullIsolatedCapability(t *testing.T) {
	r := registry.New()
	defer r.Close()
	mustAdd(t, r, addCap())
	allow := true
	v := r.View(func(c registry.Capability) bool {
		complete := c.Input.Properties["a"] != nil && c.Output.Properties["sum"] != nil && c.HasTag("agent") && c.Handler != nil
		delete(c.Input.Properties, "a")
		return allow && complete
	})
	for _, want := range []bool{true, false, true} {
		allow = want
		if _, ok := v.Metadata("math.add"); ok != want {
			t.Fatalf("filter result %t, want %t", ok, want)
		}
	}
}

func TestInventoryVisibilityAndOwnership(t *testing.T) {
	r := registry.New(registry.CheckEvery(0))
	defer r.Close()
	a := constCap("sample.apply", "", "first", "sample.dep@1")
	b := constCap("sample.apply", "", "second")
	b.Version = 2
	mustAdd(t, r, a, b, echoCap("sample.dep"), addCap())
	v := r.View(func(c registry.Capability) bool {
		if c.Name != "math.add" {
			return c.Name == "sample.apply"
		}
		complete := c.Input.Properties["a"] != nil && c.Output.Properties["sum"] != nil && c.Handler != nil
		delete(c.Input.Properties, "a")
		return complete
	})
	var seen int
	all, entries := v.Inventory(func(id registry.Identity) bool {
		seen++
		if id.Name == "sample.dep" {
			t.Fatal("selector saw a filtered capability")
		}
		return id.Version == 1
	})
	if seen != 3 || len(all) != 3 || len(entries) != 2 ||
		all[0].Name != "math.add" || all[1].Ref() != "sample.apply@1" || all[2].Ref() != "sample.apply@2" ||
		entries[0].Input.Properties["a"] == nil || entries[1].Ref() != "sample.apply@1" || entries[1].Current {
		t.Fatalf("inventory mismatch: %+v, %+v", all, entries)
	}
	all[1].Requires[0] = "different"
	if entries[1].Requires[0] != "sample.dep@1" {
		t.Fatal("metadata shared its slice with the entry")
	}
	entries[1].Requires[0] = "changed"
	delete(entries[0].Input.Properties, "a")
	full, _ := r.Get("math.add")
	next, detail := r.Inventory(nil)
	if len(detail) != 0 || len(next) != 4 || next[1].Requires[0] != "sample.dep@1" || full.Input.Properties["a"] == nil {
		t.Fatal("inventory mutation escaped")
	}
}

func TestInventoryPinAndConcurrentPublication(t *testing.T) {
	r := registry.New(registry.CheckEvery(0))
	defer r.Close()
	mustAdd(t, r, constCap("sample.apply", "", "first", "sample.dep"), echoCap("sample.dep"))
	pin, err := r.View(nil).Pin("sample.apply")
	if err != nil {
		t.Fatal(err)
	}
	var once sync.Once
	all, entries := r.Inventory(func(id registry.Identity) bool {
		once.Do(func() {
			if err := r.Replace("sample", constCap("sample.apply", "", "updated")); err != nil {
				t.Fatal(err)
			}
		})
		return true
	})
	if len(all) != 2 || len(entries) != 2 || all[0].Origin.Digest != "first" || entries[0].Origin != all[0].Origin {
		t.Fatal("mixed two registration snapshots", all)
	}
	live, _ := r.Inventory(nil)
	frozen, selected := pin.View().Intersect(r.View(registry.Match("sample.apply"))).Inventory(func(registry.Identity) bool { return true })
	if len(live) != 1 || live[0].Origin.Digest != "updated" || len(frozen) != 1 || len(selected) != 1 ||
		frozen[0].Origin.Digest != "first" || selected[0].Origin != frozen[0].Origin {
		t.Fatal("lost version pin or intersected filter", live, frozen)
	}
}

func TestMetadataConcurrentReplace(t *testing.T) {
	r := registry.New()
	defer r.Close()
	def := func(name string) registry.Capability { return constCap("sample", "", "version-"+name, name) }
	mustAdd(t, r, def("one"))
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			for range 128 {
				signal := r.ChangeSignal()
				m, ok := r.Metadata("sample")
				if !ok || len(m.Requires) != 1 || "version-"+m.Requires[0] != m.Origin.Digest {
					t.Errorf("mixed snapshot %+v", m)
					return
				}
				m.Requires[0] = "mutated"
				select {
				case <-signal:
				default:
				}
			}
		})
	}
	for i := range 32 {
		if err := r.Replace("sample", def([]string{"one", "two"}[i%2])); err != nil {
			t.Fatal(err)
		}
	}
	wg.Wait()
}
