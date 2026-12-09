package live

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lazypanic999/CorePulse/internal/dataset"
	"github.com/lazypanic999/CorePulse/internal/inference"
)

func writeLog(t *testing.T, predictions []Prediction) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "predictions.jsonl")
	var data []byte
	for _, p := range predictions {
		line, err := json.Marshal(p)
		if err != nil {
			t.Fatal(err)
		}
		data = append(data, append(line, '\n')...)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func logged(start time.Time, operation, label, predicted, model string) Prediction {
	p := Prediction{WindowStart: start, WindowEnd: start.Add(30 * time.Second), Result: inference.Result{Predicted: predicted}, ModelID: model, Truth: Truth{Operation: operation, Label: label}}
	if label != "" {
		correct := label == predicted
		p.Correct = &correct
	}
	return p
}

func TestAttachLogGroupsWholeWindowsByRunAndModel(t *testing.T) {
	runs := []dataset.RunInterval{
		{ID: "base-1", Scenario: "normal", Started: base, Ended: base.Add(2 * time.Minute)},
		{ID: "amf-1", Scenario: "pod_crash:amf", Started: base.Add(2 * time.Minute), Ended: base.Add(4 * time.Minute)},
	}
	path := writeLog(t, []Prediction{
		logged(base, "baseline", "normal", "normal", "m1"),
		logged(base.Add(30*time.Second), "baseline", "normal", "pod_crash:amf", "m1"),
		logged(base.Add(30*time.Second), "baseline", "normal", "normal", "m2"),
		// Crosses the shared boundary: belongs to neither run.
		logged(base.Add(100*time.Second), "", "", "normal", "m1"),
		// Ends exactly at the run end: excluded by the half-open interval.
		logged(base.Add(210*time.Second), "pod-crash:amf", "pod_crash:amf", "pod_crash:amf", "m1"),
		// Unlabeled live, but inside the AMF run; marker disagrees.
		logged(base.Add(150*time.Second), "baseline", "", "normal", "m1"),
		logged(base.Add(10*time.Minute), "", "", "normal", "m1"),
	})
	report, err := AttachLog(path, runs)
	if err != nil {
		t.Fatal(err)
	}
	if report.Logged != 7 || report.Attached != 4 || report.Unattached != 3 || len(report.Runs) != 3 {
		t.Fatalf("report %+v", report)
	}
	first := report.Runs[0]
	if first.RunID != "base-1" || first.ModelID != "m1" || first.Predictions != 2 || first.Labeled != 2 || first.Correct != 1 || first.Confusion["normal→pod_crash:amf"] != 1 || first.OwnershipDisagrees != 0 {
		t.Fatalf("base-1/m1 %+v", first)
	}
	if second := report.Runs[1]; second.RunID != "base-1" || second.ModelID != "m2" || second.Predictions != 1 {
		t.Fatalf("base-1/m2 %+v", second)
	}
	amf := report.Runs[2]
	if amf.RunID != "amf-1" || amf.Predictions != 1 || amf.Labeled != 0 || amf.OwnershipDisagrees != 1 || len(amf.Windows) != 1 {
		t.Fatalf("amf-1 %+v", amf)
	}
}

func TestAttachLogRejectsMalformedLines(t *testing.T) {
	dir := t.TempDir()
	cases := map[string]string{
		"not json":   "{\n",
		"no window":  `{"model_sha256":"m"}` + "\n",
		"no model":   `{"window_start":"2026-12-01T12:00:00Z","window_end":"2026-12-01T12:00:30Z"}` + "\n",
		"empty span": `{"window_start":"2026-12-01T12:00:00Z","window_end":"2026-12-01T12:00:00Z","model_sha256":"m"}` + "\n",
	}
	for name, content := range cases {
		path := filepath.Join(dir, strings.ReplaceAll(name, " ", "-")+".jsonl")
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := AttachLog(path, nil); err == nil || !strings.Contains(err.Error(), "line 1") {
			t.Fatalf("%s: %v", name, err)
		}
	}
	if _, err := AttachLog(filepath.Join(dir, "missing.jsonl"), nil); err == nil {
		t.Fatal("missing log accepted")
	}
}

// A replayed log must attach exactly the windows Replay labeled from the same
// run records, since both use the same containment rule.
func TestAttachLogMatchesReplayTruth(t *testing.T) {
	root := filepath.Join("..", "..", "examples", "offline")
	runs, err := dataset.LoadRunIntervals(filepath.Join(root, "run-records"))
	if err != nil {
		t.Fatal(err)
	}
	predictions, err := Replay(handModel(t), "abc", filepath.Join(root, "telemetry.jsonl"), ReplayOptions{Window: 30 * time.Second, Runs: runs})
	if err != nil {
		t.Fatal(err)
	}
	inRun := 0
	for _, p := range predictions {
		if p.Truth.RunID != "" {
			inRun++
		}
	}
	report, err := AttachLog(writeLog(t, predictions), runs)
	if err != nil {
		t.Fatal(err)
	}
	if inRun == 0 || report.Attached != inRun || report.Attached+report.Unattached != len(predictions) {
		t.Fatalf("attached=%d unattached=%d inRun=%d total=%d", report.Attached, report.Unattached, inRun, len(predictions))
	}
	for _, group := range report.Runs {
		for _, w := range group.Windows {
			if w.Truth.RunID != group.RunID {
				t.Fatalf("window from %s attached to %s", w.Truth.RunID, group.RunID)
			}
		}
	}
}
