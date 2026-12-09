package live

import (
	"sync"
	"testing"
	"time"

	"github.com/lazypanic999/CorePulse/internal/telemetry"
)

func TestPredictionAndSnapshotsCannotMutateEngineHistory(t *testing.T) {
	now := base.Add(time.Minute)
	e := engine(t, &now, owner("baseline", base), "")
	p, err := e.Step([]telemetry.Sample{sample(time.Minute, 5)})
	if err != nil || p == nil {
		t.Fatalf("prediction=%v err=%v", p, err)
	}
	corrupt := func(p *Prediction) {
		*p.Features["cpu_millicores_mean"] = 999
		p.Features["invented"] = nil
		p.Result.Outputs[0] = 999
		p.Result.Scores[0] = 999
		*p.Correct = false
		*p.Truth.StartedAt = time.Time{}
	}
	corrupt(p)
	s := e.Snapshot(0)
	assertOriginal := func(s Status) {
		t.Helper()
		if s.Summary.Correct != 1 || s.Model.Labels[0] != "normal" || s.Model.FeatureNames[0] != "cpu_millicores_mean" {
			t.Fatalf("engine metadata/summary changed: %+v", s)
		}
		for _, p := range []*Prediction{s.Latest, &s.History[0]} {
			if *p.Features["cpu_millicores_mean"] != 5 || len(p.Features) != 2 || p.Result.Outputs[0] == 999 || p.Result.Scores[0] == 999 || !*p.Correct || !p.Truth.StartedAt.Equal(base) {
				t.Fatalf("engine prediction changed: %+v", p)
			}
		}
	}
	assertOriginal(s)
	corrupt(s.Latest)
	// Latest and history are independent even within one snapshot.
	if *s.History[0].Features["cpu_millicores_mean"] != 5 || !*s.History[0].Correct {
		t.Fatal("snapshot latest aliases history")
	}
	corrupt(&s.History[0])
	s.Model.Labels[0] = "changed"
	s.Model.FeatureNames[0] = "changed"
	assertOriginal(e.Snapshot(0))
}

func TestConcurrentStepsPublishEachWindowOnce(t *testing.T) {
	now := base.Add(time.Minute)
	e := engine(t, &now, free, "")
	const callers = 32
	start := make(chan struct{})
	results := make(chan *Prediction, callers)
	errors := make(chan error, callers)
	var workers sync.WaitGroup
	for range callers {
		workers.Add(1)
		go func() {
			defer workers.Done()
			<-start
			p, err := e.Step([]telemetry.Sample{sample(time.Minute, 5)})
			results <- p
			errors <- err
		}()
	}
	close(start)
	workers.Wait()
	close(results)
	close(errors)
	for err := range errors {
		if err != nil {
			t.Fatal(err)
		}
	}
	count := 0
	for p := range results {
		if p != nil {
			count++
		}
	}
	if count != 1 || e.Snapshot(0).Summary.Predictions != 1 {
		t.Fatalf("one sample published %d times; history=%d", count, e.Snapshot(0).Summary.Predictions)
	}
}
