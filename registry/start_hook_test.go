package registry

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
)

type startOrderKey struct{}

// OnStart hooks run in the caller's goroutine, in call order, before the
// job's goroutine starts: what they put in the job context is fixed by the
// order of Start calls, not by goroutine scheduling.
func TestOnStartRunsSynchronouslyInCallOrder(t *testing.T) {
	var mu sync.Mutex
	next := 0
	hook := func(ctx context.Context, c Capability) context.Context {
		mu.Lock()
		defer mu.Unlock()
		next++
		return context.WithValue(ctx, startOrderKey{}, next)
	}
	r := New(OnStart(hook, nil))
	defer r.Close()

	release := make(chan struct{})
	type out struct {
		Order int `json:"order"`
	}
	if err := r.Add(Func("test.order", "Reports the order its hook gave it", func(ctx context.Context, _ struct{}) (out, error) {
		<-release
		o, _ := ctx.Value(startOrderKey{}).(int)
		return out{Order: o}, nil
	})); err != nil {
		t.Fatal(err)
	}

	const n = 16
	jobs := make([]*Job, n)
	for i := range jobs {
		j, err := r.Start(context.Background(), "test.order", json.RawMessage(`{}`))
		if err != nil {
			t.Fatal(err)
		}
		// The hook has already run when Start returns.
		mu.Lock()
		got := next
		mu.Unlock()
		if got != i+1 {
			t.Fatalf("after Start %d the hook had run %d times, want %d", i, got, i+1)
		}
		jobs[i] = j
	}
	close(release)
	for i, j := range jobs {
		raw, err := j.Wait(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		var o out
		if err := json.Unmarshal(raw, &o); err != nil {
			t.Fatal(err)
		}
		if o.Order != i+1 {
			t.Fatalf("job %d saw order %d, want %d", i, o.Order, i+1)
		}
	}
}

// A hook returning nil leaves the job context as it was.
func TestOnStartNilContextKeepsJobContext(t *testing.T) {
	r := New(OnStart(func(ctx context.Context, c Capability) context.Context { return nil }))
	defer r.Close()
	if err := r.Add(Func("test.view", "Sees its view", func(ctx context.Context, _ struct{}) (struct{}, error) {
		if ViewFrom(ctx) == nil {
			t.Error("the job context lost its view")
		}
		return struct{}{}, nil
	})); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Invoke(context.Background(), "test.view", json.RawMessage(`{}`)); err != nil {
		t.Fatal(err)
	}
}
