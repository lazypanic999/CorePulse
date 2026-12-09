package live

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lazypanic999/CorePulse/internal/collection"
	"github.com/lazypanic999/CorePulse/internal/dataset"
	"github.com/lazypanic999/CorePulse/internal/inference"
	"github.com/lazypanic999/CorePulse/internal/telemetry"
)

// Hand-authored arithmetic fixture, never trained weights: logit(normal) is
// -cpu and logit(pod_crash:amf) is +cpu after standardization around 10 m.
func handModel(t *testing.T) *inference.Model {
	t.Helper()
	artifact := map[string]any{
		"schema_version": 1, "kind": "mlp", "dtype": "float32", "synthetic": true, "seed": 1,
		"source":        map[string]any{"windows_sha256": strings.Repeat("a", 64), "split_sha256": strings.Repeat("b", 64)},
		"preprocessing": map[string]any{"feature_names": []string{"cpu_millicores_mean", "amf_cpu_millicores_missing_ratio"}, "medians": []float64{10, 0}, "means": []float64{10, 0}, "scales": []float64{1, 1}, "dropped_features": []string{}, "fit_run_ids": []string{"invented-fit"}},
		"layers":        []any{map[string]any{"op": "linear", "weights": [][]float64{{-1, 0}, {1, 0}}, "bias": []float64{0, 0}}},
		"labels":        []string{"normal", "pod_crash:amf"}, "task": "scenario_classification",
	}
	raw, err := json.Marshal(artifact)
	if err != nil {
		t.Fatal(err)
	}
	model, err := inference.Load(strings.NewReader(string(raw)))
	if err != nil {
		t.Fatal(err)
	}
	return model
}

var base = time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)

func sample(offset time.Duration, cpu float64) telemetry.Sample {
	return telemetry.Sample{Timestamp: base.Add(offset), CPUMilli: cpu, PodCount: 1, MemoryBytes: 1, Pods: []telemetry.PodUsage{{Name: "open5gs-amf-x", CPUMilli: cpu, MemoryBytes: 1}}}
}

func owner(operation string, started time.Time) func() collection.OwnershipState {
	return func() collection.OwnershipState {
		return collection.OwnershipState{Available: true, Locked: true, Owner: &collection.OwnerSummary{Operation: operation, StartedAt: started}}
	}
}

func free() collection.OwnershipState { return collection.OwnershipState{Available: true} }

func engine(t *testing.T, now *time.Time, ownership func() collection.OwnershipState, logPath string) *Engine {
	t.Helper()
	e, err := NewEngine(handModel(t), "abc", "model.json", Options{Window: 30 * time.Second, LogPath: logPath, Ownership: ownership, Now: func() time.Time { return *now }})
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func TestStepUsesTrailingWindowAndPredictsOncePerSample(t *testing.T) {
	now := base.Add(41 * time.Second)
	e := engine(t, &now, free, "")
	samples := []telemetry.Sample{sample(0, 100), sample(20*time.Second, 14), sample(40*time.Second, 16)}
	p, err := e.Step(samples)
	if err != nil || p == nil {
		t.Fatalf("prediction=%v err=%v", p, err)
	}
	// (10s, 40s] holds the samples at 20 s and 40 s only: mean 15 m.
	if p.SampleCount != 2 || *p.Features["cpu_millicores_mean"] != 15 || p.Result.Predicted != "pod_crash:amf" {
		t.Fatalf("unexpected window %+v", p)
	}
	if p.Truth.Label != "" || p.Correct != nil || p.Truth.Source != "no CorePulse run owns the lab" {
		t.Fatalf("a free lab must stay unlabeled: %+v", p.Truth)
	}
	if again, _ := e.Step(samples); again != nil {
		t.Fatal("the same window was predicted twice")
	}
	if status := e.Snapshot(10); status.State != "live" || status.Summary.Predictions != 1 || status.Summary.Labeled != 0 {
		t.Fatalf("status %+v", status)
	}
}

func TestStaleTelemetryPausesPredictions(t *testing.T) {
	now := base.Add(5 * time.Minute)
	e := engine(t, &now, free, "")
	if p, err := e.Step([]telemetry.Sample{sample(0, 10)}); p != nil || err != nil {
		t.Fatal("stale sample produced a prediction")
	}
	if status := e.Snapshot(0); status.State != "stale" || status.Latest != nil {
		t.Fatalf("status %+v", status)
	}
}

func TestTruthComesOnlyFromAnOwningRunThatCoversTheWindow(t *testing.T) {
	now := base.Add(time.Minute)
	samples := []telemetry.Sample{sample(time.Minute, 5)}

	e := engine(t, &now, owner("pod-crash:amf", base), "")
	p, _ := e.Step(samples)
	if p.Truth.Label != "pod_crash:amf" || p.Correct == nil || *p.Correct {
		t.Fatalf("wrong prediction must stay visible as incorrect: %+v %v", p.Truth, p.Result.Predicted)
	}
	if s := e.Snapshot(0).Summary; s.Labeled != 1 || s.Correct != 0 || s.Confusion["pod_crash:amf→normal"] != 1 {
		t.Fatalf("summary %+v", s)
	}

	late := engine(t, &now, owner("pod-crash:amf", base.Add(45*time.Second)), "")
	if p, _ := late.Step(samples); p.Truth.Label != "" || p.Truth.Source != "window began before the run" {
		t.Fatalf("window overlapping run start was labeled: %+v", p.Truth)
	}
	unknown := engine(t, &now, owner("offline-neural-training", base), "")
	if p, _ := unknown.Step(samples); p.Truth.Label != "" {
		t.Fatal("non-collection owner produced a label")
	}
	upf := engine(t, &now, owner("pod-crash:upf", base), "")
	if p, _ := upf.Step(samples); p.Truth.Label != "" || p.Truth.Source != "scenario is outside the model's labels" {
		t.Fatalf("scenario outside the label space was labeled: %+v", p.Truth)
	}
	baseline := engine(t, &now, owner("baseline", base), "")
	if p, _ := baseline.Step(samples); p.Truth.Label != "normal" || !*p.Correct {
		t.Fatalf("baseline truth %+v", p.Truth)
	}
}

func TestMapScenarioForAutoencoderLabels(t *testing.T) {
	ae := []string{"normal", "fault"}
	if MapScenario("normal", ae) != "normal" || MapScenario("pod_crash:upf", ae) != "fault" {
		t.Fatal("autoencoder mapping")
	}
	if MapScenario("pod_crash:upf", []string{"normal", "pod_crash:amf"}) != "" {
		t.Fatal("unknown classifier scenario mapped")
	}
}

func TestPredictionLogAppendsOneLinePerPrediction(t *testing.T) {
	now := base.Add(21 * time.Second)
	path := filepath.Join(t.TempDir(), "data", "predictions.jsonl")
	e := engine(t, &now, free, path)
	if _, err := e.Step([]telemetry.Sample{sample(10*time.Second, 9)}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Step([]telemetry.Sample{sample(10*time.Second, 9), sample(20*time.Second, 11)}); err != nil {
		t.Fatal(err)
	}
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	lines := 0
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		var p Prediction
		if err := json.Unmarshal(scanner.Bytes(), &p); err != nil || p.ModelID != "abc" {
			t.Fatalf("bad log line %q", scanner.Text())
		}
		lines++
	}
	if lines != 2 || e.Snapshot(0).LogFile != "predictions.jsonl" {
		t.Fatalf("lines=%d", lines)
	}
}

func TestSubscribersAreNotifiedOfNewPredictions(t *testing.T) {
	now := base.Add(time.Second)
	e := engine(t, &now, free, "")
	ch, cancel := e.Subscribe()
	defer cancel()
	if _, err := e.Step([]telemetry.Sample{sample(0, 10)}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-ch:
	default:
		t.Fatal("no notification")
	}
}

func TestReplayLabelsWindowsFromRunRecords(t *testing.T) {
	root := filepath.Join("..", "..", "examples", "offline")
	runs, err := dataset.LoadRunIntervals(filepath.Join(root, "run-records"))
	if err != nil || len(runs) != 9 {
		t.Fatalf("runs=%d err=%v", len(runs), err)
	}
	predictions, err := Replay(handModel(t), "abc", filepath.Join(root, "telemetry.jsonl"), ReplayOptions{Window: 30 * time.Second, Runs: runs})
	if err != nil {
		t.Fatal(err)
	}
	labeled, outside := 0, 0
	for _, p := range predictions {
		if p.Truth.Label != "" {
			labeled++
			if p.Truth.Source != "run record" || p.Correct == nil {
				t.Fatalf("truth %+v", p.Truth)
			}
		}
		if p.Truth.Source == "scenario is outside the model's labels" {
			outside++
		}
	}
	if len(predictions) == 0 || labeled == 0 || outside == 0 {
		t.Fatalf("predictions=%d labeled=%d outside-label-space=%d", len(predictions), labeled, outside)
	}
}
