package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPredictRequiresModelAndRefusesInvalidArtifacts(t *testing.T) {
	if code, err := run([]string{"predict"}); code != 1 || err == nil || !strings.Contains(err.Error(), "--model") {
		t.Fatalf("predict without --model: %d %v", code, err)
	}
	bad := filepath.Join(t.TempDir(), "model.json")
	if err := os.WriteFile(bad, []byte(`{"schema_version":2}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, err := run([]string{"predict", "--model", bad, "--telemetry", filepath.Join("..", "..", "examples", "offline", "telemetry.jsonl")}); code != 1 || err == nil {
		t.Fatalf("invalid artifact accepted: %d %v", code, err)
	}
	if code, err := run([]string{"serve", "--model", bad, "--addr", "127.0.0.1:0"}); code != 1 || err == nil || !strings.Contains(err.Error(), "model artifact") {
		t.Fatalf("serve accepted an invalid model: %d %v", code, err)
	}
}

func TestRunPredictionsWritesJoinedReport(t *testing.T) {
	dir := t.TempDir()
	log := filepath.Join(dir, "predictions.jsonl")
	line := `{"window_start":"2026-11-09T00:00:10Z","window_end":"2026-11-09T00:00:40Z","model_sha256":"m","result":{"predicted":"normal"},"truth":{"source":"collection ownership","operation":"baseline","label":"normal"},"correct":true}`
	if err := os.WriteFile(log, []byte(line+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	output := filepath.Join(dir, "reports", "run-predictions.json")
	runs := filepath.Join("..", "..", "examples", "offline", "run-records")
	if code, err := run([]string{"run-predictions", "--log", log, "--runs-dir", runs, "--output", output}); code != 0 || err != nil {
		t.Fatalf("run-predictions: %d %v", code, err)
	}
	data, err := os.ReadFile(output)
	if err != nil || !strings.Contains(string(data), `"attached": 1`) || !strings.Contains(string(data), `"run_id": "synthetic-normal-1"`) {
		t.Fatalf("report %s %v", data, err)
	}
	if code, err := run([]string{"run-predictions", "--log", filepath.Join(dir, "missing.jsonl"), "--runs-dir", runs, "--output", output}); code != 1 || err == nil {
		t.Fatalf("missing log accepted: %d %v", code, err)
	}
}
