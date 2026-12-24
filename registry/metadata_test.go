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
