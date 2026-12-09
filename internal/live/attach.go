package live

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/lazypanic999/CorePulse/internal/dataset"
)

// RunPredictions groups logged live predictions under the clean run whose
// interval contains each whole window, using the same rule as Replay. Run
// records are evidence and are never rewritten; the join is a separate report
// keyed by run_id.
type RunPredictions struct {
	RunID     string    `json:"run_id"`
	Scenario  string    `json:"scenario"`
	StartedAt time.Time `json:"started_at"`
	EndedAt   time.Time `json:"ended_at"`
	ModelID   string    `json:"model_sha256"`
	// Predictions counts every logged window inside the run; Labeled only
	// those the live engine could label at the time.
	Predictions int            `json:"predictions"`
	Labeled     int            `json:"labeled"`
	Correct     int            `json:"correct"`
	Confusion   map[string]int `json:"confusion"`
	// OwnershipDisagrees counts windows whose live owner operation names a
	// different scenario than the run record. It should be zero; anything
	// else means the marker and the records tell different stories.
	OwnershipDisagrees int          `json:"ownership_disagrees"`
	Windows            []Prediction `json:"windows"`
}

type AttachReport struct {
	Log        string           `json:"log"`
	Logged     int              `json:"logged"`
	Attached   int              `json:"attached"`
	Unattached int              `json:"unattached"`
	Runs       []RunPredictions `json:"runs"`
	Note       string           `json:"note"`
}

// AttachLog reads a prediction log and joins it to clean run intervals. A
// malformed line rejects the whole log, like the telemetry readers.
func AttachLog(path string, runs []dataset.RunInterval) (AttachReport, error) {
	predictions, err := readPredictionLog(path)
	if err != nil {
		return AttachReport{}, err
	}
	report := AttachReport{
		Log: path, Logged: len(predictions), Runs: []RunPredictions{},
		Note: "Live windows overlap and share samples; per-run counts describe what the dashboard showed, not an independent evaluation.",
	}
	type key struct{ run, model string }
	groups := map[key]*RunPredictions{}
	for _, p := range predictions {
		run, ok := containingRun(p.WindowStart, p.WindowEnd, runs)
		if !ok {
			report.Unattached++
			continue
		}
		report.Attached++
		k := key{run.ID, p.ModelID}
		group := groups[k]
		if group == nil {
			group = &RunPredictions{RunID: run.ID, Scenario: run.Scenario, StartedAt: run.Started, EndedAt: run.Ended, ModelID: p.ModelID, Confusion: map[string]int{}, Windows: []Prediction{}}
			groups[k] = group
		}
		group.Predictions++
		group.Windows = append(group.Windows, p)
		if scenario := operationScenario(p.Truth.Operation); scenario != "" && scenario != run.Scenario {
			group.OwnershipDisagrees++
		}
		if p.Correct != nil {
			group.Labeled++
			if *p.Correct {
				group.Correct++
			}
			group.Confusion[p.Truth.Label+"→"+p.Result.Predicted]++
		}
	}
	for _, group := range groups {
		sort.SliceStable(group.Windows, func(i, j int) bool { return group.Windows[i].WindowEnd.Before(group.Windows[j].WindowEnd) })
		report.Runs = append(report.Runs, *group)
	}
	sort.Slice(report.Runs, func(i, j int) bool {
		a, b := report.Runs[i], report.Runs[j]
		if !a.StartedAt.Equal(b.StartedAt) {
			return a.StartedAt.Before(b.StartedAt)
		}
		if a.RunID != b.RunID {
			return a.RunID < b.RunID
		}
		return a.ModelID < b.ModelID
	})
	return report, nil
}

// containingRun applies Replay's rule: window (start, end] inside the run's
// half-open [started, ended).
func containingRun(start, end time.Time, runs []dataset.RunInterval) (dataset.RunInterval, bool) {
	for _, run := range runs {
		if !start.Before(run.Started) && end.Before(run.Ended) {
			return run, true
		}
	}
	return dataset.RunInterval{}, false
}

func operationScenario(operation string) string {
	switch operation {
	case "baseline":
		return "normal"
	case "pod-crash:amf", "pod-crash:upf":
		return "pod_crash:" + strings.TrimPrefix(operation, "pod-crash:")
	}
	return ""
}

func readPredictionLog(path string) ([]Prediction, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	predictions := []Prediction{}
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)
	line := 0
	for scanner.Scan() {
		line++
		if len(strings.TrimSpace(scanner.Text())) == 0 {
			continue
		}
		var p Prediction
		if err := json.Unmarshal(scanner.Bytes(), &p); err != nil {
			return nil, fmt.Errorf("prediction log line %d: %w", line, err)
		}
		if p.WindowStart.IsZero() || p.WindowEnd.IsZero() || !p.WindowEnd.After(p.WindowStart) {
			return nil, fmt.Errorf("prediction log line %d has no valid window", line)
		}
		if p.ModelID == "" {
			return nil, fmt.Errorf("prediction log line %d has no model_sha256", line)
		}
		predictions = append(predictions, p)
	}
	return predictions, scanner.Err()
}
