package dataset

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lazypanic999/CorePulse/internal/corepulse"
	"github.com/lazypanic999/CorePulse/internal/telemetry"
)

// A clean packet-loss record is real evidence, but no model label space has
// it yet: run intervals keep it, model inputs leave it out and say so.
func TestPacketLossRunsAreRecordedButNotModelInputs(t *testing.T) {
	dir := t.TempDir()
	raw, runs := filepath.Join(dir, "raw.jsonl"), filepath.Join(dir, "runs")
	start := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	windowRun(t, runs, "base", "normal", "", start, time.Minute, true)
	windowRun(t, runs, "loss", "packet_loss", "upf", start.Add(time.Minute), time.Minute, true)
	var lines []byte
	for offset := 0; offset < 120; offset += 10 {
		s := telemetry.Sample{Timestamp: start.Add(time.Duration(offset) * time.Second), Source: telemetry.Source, Context: corepulse.LabContext, Namespace: corepulse.LabNamespace, PodCount: 1, CPUMilli: 5, MemoryBytes: 10,
			Pods: []telemetry.PodUsage{{Name: "open5gs-upf-pod", CPUMilli: 5, MemoryBytes: 10}}}
		b, _ := json.Marshal(s)
		lines = append(lines, append(b, '\n')...)
	}
	if err := os.WriteFile(raw, lines, 0o644); err != nil {
		t.Fatal(err)
	}

	curated := filepath.Join(dir, "dataset.csv")
	if _, err := Build(raw, runs, curated); err != nil {
		t.Fatal(err)
	}
	curatedBytes, err := os.ReadFile(curated)
	if err != nil || !strings.Contains(string(curatedBytes), "packet_loss") {
		t.Fatalf("packet-loss samples missing from curated CSV: %v", err)
	}

	out := filepath.Join(dir, "windows.csv")
	summary, err := BuildWindows(raw, runs, out, WindowOptions{Duration: 30 * time.Second, RequireProtocol: true})
	if err != nil || summary.Runs != 1 || summary.ExcludedScenarioRuns["packet_loss:upf"] != 1 || summary.ClassWindows["packet_loss:upf"] != 0 {
		t.Fatalf("windows summary=%+v err=%v", summary, err)
	}
	data, err := os.ReadFile(out)
	if err != nil || strings.Contains(string(data), "packet_loss") {
		t.Fatalf("packet loss leaked into model windows: %v", err)
	}

	seq, err := BuildSequences(raw, runs, filepath.Join(dir, "seq.csv"), SequenceOptions{Step: 10 * time.Second, RequireProtocol: true})
	if err != nil || seq.Runs != 1 || seq.ExcludedScenarioRuns["packet_loss:upf"] != 1 {
		t.Fatalf("sequence summary=%+v err=%v", seq, err)
	}
}
