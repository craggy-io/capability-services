package registry

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/google/jsonschema-go/jsonschema"
)

func bigResult(n int) Capability {
	return Capability{Name: "big.x", Title: "big", Input: &jsonschema.Schema{}, Handler: func(context.Context, json.RawMessage) (any, error) {
		return strings.Repeat("a", n), nil
	}}
}

func runAll(t *testing.T, r *Registry, n int) []string {
	t.Helper()
	var ids []string
	for range n {
		job, err := r.Start(context.Background(), "big.x", nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := job.Wait(context.Background()); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, job.ID())
		time.Sleep(2 * time.Millisecond) // each ends after the one before
	}
	return ids
}

// Finished jobs are kept for KeepJobs, and a host whose calls answer in
// megabytes would hold every answer of that hour: KeepJobBytes drops the
// oldest once their results pass it.
func TestKeepJobBytesDropsTheOldestResultsFirst(t *testing.T) {
	r := New(KeepJobs(0), KeepJobBytes(2500), CheckEvery(0))
	defer r.Close()
	r.cfg.keepJobGrace = 0
	if err := r.Add(bigResult(1000)); err != nil {
		t.Fatal(err)
	}
	ids := runAll(t, r, 5)
	r.purgeJobs()
	for i, id := range ids {
		_, kept := r.Job(id)
		if want := i >= 3; kept != want {
			t.Errorf("job %d kept = %v, want %v (the two newest fit in 2500 bytes)", i, kept, want)
		}
	}
}

// One that only just finished is never dropped for room: its caller is
// about to read it.
func TestKeepJobBytesLeavesWhatJustFinished(t *testing.T) {
	r := New(KeepJobs(0), KeepJobBytes(2500), CheckEvery(0))
	defer r.Close()
	if err := r.Add(bigResult(1000)); err != nil {
		t.Fatal(err)
	}
	ids := runAll(t, r, 5)
	r.purgeJobs()
	for _, id := range ids {
		if _, ok := r.Job(id); !ok {
			t.Fatalf("job %s was dropped inside its grace", id)
		}
	}
}

func TestKeepJobBytesOffKeepsEverything(t *testing.T) {
	r := New(KeepJobs(0), KeepJobBytes(0), CheckEvery(0))
	defer r.Close()
	r.cfg.keepJobGrace = 0
	if err := r.Add(bigResult(1000)); err != nil {
		t.Fatal(err)
	}
	ids := runAll(t, r, 5)
	r.purgeJobs()
	for _, id := range ids {
		if _, ok := r.Job(id); !ok {
			t.Fatalf("job %s dropped with no bound set", id)
		}
	}
}

// A job Invoke has answered is dropped for room even inside the grace: its
// caller has the result and no id to read it with again.
func TestKeepJobBytesDropsWhatInvokeAnsweredAtOnce(t *testing.T) {
	r := New(KeepJobs(0), KeepJobBytes(2500), CheckEvery(0))
	defer r.Close()
	if err := r.Add(bigResult(1000)); err != nil {
		t.Fatal(err)
	}
	for range 5 {
		if _, err := r.Invoke(context.Background(), "big.x", nil); err != nil {
			t.Fatal(err)
		}
		time.Sleep(2 * time.Millisecond)
	}
	r.purgeJobs()
	if kept := len(r.Jobs(JobFilter{})); kept != 2 {
		t.Fatalf("%d answered jobs kept, want the 2 that fit in 2500 bytes", kept)
	}
}
