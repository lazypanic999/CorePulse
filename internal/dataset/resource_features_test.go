package dataset

import (
	"bufio"
	"encoding/csv"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/lazypanic999/CorePulse/internal/telemetry"
)

// Live prediction depends on ResourceFeatures producing the same numbers as a
// BuildWindows CSV for the same samples. The fixture is the synthetic offline
// example, so this checks arithmetic only, not lab behaviour.
func TestResourceFeaturesMatchBuildWindows(t *testing.T) {
	root := filepath.Join("..", "..", "examples", "offline")
	output := filepath.Join(t.TempDir(), "windows.csv")
	if _, err := BuildWindows(filepath.Join(root, "telemetry.jsonl"), filepath.Join(root, "run-records"), output, WindowOptions{Duration: 30 * time.Second, RequireProtocol: true}); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(output)
	if err != nil {
		t.Fatal(err)
	}
	table, err := csv.NewReader(strings.NewReader(string(raw))).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	rows := []map[string]string{}
	for _, record := range table[1:] {
		row := map[string]string{}
		for i, column := range table[0] {
			row[column] = record[i]
		}
		rows = append(rows, row)
	}
	samples := readSamples(t, filepath.Join(root, "telemetry.jsonl"))
	checked := 0
	for _, row := range rows {
		first, _ := time.Parse(time.RFC3339Nano, row["first_sample_at"])
		last, _ := time.Parse(time.RFC3339Nano, row["last_sample_at"])
		window := []telemetry.Sample{}
		for _, sample := range samples {
			if !sample.Timestamp.Before(first) && !sample.Timestamp.After(last) {
				window = append(window, sample)
			}
		}
		if strconv.Itoa(len(window)) != row["sample_count"] {
			t.Fatalf("window %s: %d samples, CSV says %s", row["window_start"], len(window), row["sample_count"])
		}
		features, err := ResourceFeatures(window)
		if err != nil {
			t.Fatal(err)
		}
		for _, signal := range WindowSignals[:resourceSignalCount] {
			for _, stat := range []string{"mean", "max", "delta", "missing_ratio"} {
				name := signal + "_" + stat
				want, got := row[name], features[name]
				if want == "" && got == nil {
					continue
				}
				if want == "" || got == nil || number(*got) != want {
					t.Fatalf("%s at %s: live %v, CSV %q", name, row["window_start"], got, want)
				}
			}
		}
		checked++
	}
	if checked == 0 {
		t.Fatal("no windows compared")
	}
}

func TestResourceFeaturesKeepMissingDistinctFromZero(t *testing.T) {
	at := time.Date(2026, 11, 9, 0, 0, 0, 0, time.UTC)
	samples := []telemetry.Sample{
		{Timestamp: at.Add(10 * time.Second), PodCount: 1, Pods: []telemetry.PodUsage{{Name: "open5gs-amf-x", CPUMilli: 0}}},
		{Timestamp: at, PodCount: 2, Pods: []telemetry.PodUsage{{Name: "open5gs-smf-x", CPUMilli: 4}}},
	}
	features, err := ResourceFeatures(samples)
	if err != nil {
		t.Fatal(err)
	}
	if features["upf_cpu_millicores_mean"] != nil || *features["upf_cpu_millicores_missing_ratio"] != 1 {
		t.Fatal("absent UPF must be missing, not zero")
	}
	if *features["amf_cpu_millicores_mean"] != 0 || *features["amf_cpu_millicores_missing_ratio"] != .5 {
		t.Fatal("observed zero AMF CPU must stay zero with half missing")
	}
	if *features["pod_count_delta"] != -1 || samples[0].PodCount != 1 {
		t.Fatal("samples must be ordered by time without changing the input")
	}
	if _, err := ResourceFeatures(nil); err == nil {
		t.Fatal("empty window accepted")
	}
}

func readSamples(t *testing.T, path string) []telemetry.Sample {
	t.Helper()
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	samples := []telemetry.Sample{}
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		var sample telemetry.Sample
		if err := json.Unmarshal(scanner.Bytes(), &sample); err != nil {
			t.Fatal(err)
		}
		samples = append(samples, sample)
	}
	return samples
}
