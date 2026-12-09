package live

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"time"

	"github.com/lazypanic999/CorePulse/internal/dataset"
	"github.com/lazypanic999/CorePulse/internal/inference"
	"github.com/lazypanic999/CorePulse/internal/telemetry"
)

// ReplayOptions replays saved telemetry through the same trailing-window path
// the dashboard uses. Truth comes from clean run records: a window is labeled
// only when it lies entirely inside one run.
type ReplayOptions struct {
	Window time.Duration
	Runs   []dataset.RunInterval
}

// Replay returns one prediction per sample, in time order. It never reads the
// cluster or the ownership marker.
func Replay(model *inference.Model, sha, telemetryPath string, options ReplayOptions) ([]Prediction, error) {
	samples, err := readTelemetry(telemetryPath)
	if err != nil {
		return nil, err
	}
	sort.SliceStable(samples, func(i, j int) bool { return samples[i].Timestamp.Before(samples[j].Timestamp) })
	var clock time.Time
	engine, err := NewEngine(model, sha, telemetryPath, Options{Window: options.Window, Now: func() time.Time { return clock }})
	if err != nil {
		return nil, err
	}
	labels := engine.info.Labels
	engine.truthFor = func(windowStart time.Time) Truth {
		return replayTruth(windowStart, windowStart.Add(options.Window), options.Runs, labels)
	}
	predictions := []Prediction{}
	first := 0
	for i, sample := range samples {
		clock = sample.Timestamp
		// Only samples inside the trailing window matter; keep the slice short.
		for first < i && !samples[first].Timestamp.After(clock.Add(-options.Window)) {
			first++
		}
		prediction, err := engine.Step(samples[first : i+1])
		if err != nil {
			return nil, err
		}
		if prediction != nil {
			predictions = append(predictions, *prediction)
		}
	}
	return predictions, nil
}

func replayTruth(start, end time.Time, runs []dataset.RunInterval, labels []string) Truth {
	for _, run := range runs {
		// Window (start, end] inside the run's [started, ended).
		if !start.Before(run.Started) && end.Before(run.Ended) {
			started := run.Started
			label := MapScenario(run.Scenario, labels)
			if label == "" {
				return Truth{Source: "scenario is outside the model's labels", RunID: run.ID, StartedAt: &started}
			}
			return Truth{Label: label, Source: "run record", RunID: run.ID, StartedAt: &started}
		}
	}
	return Truth{Source: "window is not inside one clean run"}
}

func readTelemetry(path string) ([]telemetry.Sample, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	samples := []telemetry.Sample{}
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)
	line := 0
	for scanner.Scan() {
		line++
		var sample telemetry.Sample
		if err := json.Unmarshal(scanner.Bytes(), &sample); err != nil {
			return nil, fmt.Errorf("telemetry row %d: %w", line, err)
		}
		if sample.Timestamp.IsZero() {
			return nil, fmt.Errorf("telemetry row %d has no timestamp", line)
		}
		samples = append(samples, sample)
	}
	return samples, scanner.Err()
}

// ReplayReport is printed by `corepulse predict`. Accuracy covers labeled
// windows only and is not an evaluation report: consecutive trailing windows
// overlap and share samples, so they are not independent.
type ReplayReport struct {
	Model       ModelInfo      `json:"model"`
	Predictions int            `json:"predictions"`
	Labeled     int            `json:"labeled"`
	Correct     int            `json:"correct"`
	Accuracy    *float64       `json:"labeled_accuracy,omitempty"`
	Confusion   map[string]int `json:"confusion"`
	Note        string         `json:"note"`
	Windows     []Prediction   `json:"windows"`
}

func Summarize(predictions []Prediction, meta inference.Metadata, sha string, window time.Duration) ReplayReport {
	report := ReplayReport{
		Model:     ModelInfo{Kind: meta.Kind, Task: meta.Task, Synthetic: meta.Synthetic, Labels: meta.Labels, FeatureNames: meta.FeatureNames, SHA256: sha, WindowSeconds: window.Seconds()},
		Confusion: map[string]int{}, Windows: predictions,
		Note: "Trailing windows overlap and share samples; this replay checks the live path and is not an independent evaluation.",
	}
	for _, p := range predictions {
		report.Predictions++
		if p.Correct == nil {
			continue
		}
		report.Labeled++
		if *p.Correct {
			report.Correct++
		}
		report.Confusion[p.Truth.Label+"→"+p.Result.Predicted]++
	}
	if report.Labeled > 0 {
		accuracy := float64(report.Correct) / float64(report.Labeled)
		report.Accuracy = &accuracy
	}
	if meta.Synthetic {
		report.Note += " The artifact declares itself synthetic; its outputs say nothing about lab performance."
	}
	return report
}
