package dashboard

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/lazypanic999/CorePulse/internal/collection"
	"github.com/lazypanic999/CorePulse/internal/inference"
	"github.com/lazypanic999/CorePulse/internal/live"
	"github.com/lazypanic999/CorePulse/internal/telemetry"
)

// Hand-authored arithmetic fixture, never trained weights.
func liveEngine(t *testing.T, now time.Time) *live.Engine {
	t.Helper()
	artifact := `{"schema_version":1,"kind":"mlp","dtype":"float32","synthetic":true,"seed":1,
"source":{"windows_sha256":"` + strings.Repeat("a", 64) + `","split_sha256":"` + strings.Repeat("b", 64) + `"},
"preprocessing":{"feature_names":["cpu_millicores_mean"],"medians":[10],"means":[10],"scales":[1],"dropped_features":[],"fit_run_ids":["invented-fit"]},
"layers":[{"op":"linear","weights":[[-1],[1]],"bias":[0,0]}],
"labels":["normal","pod_crash:amf"],"task":"scenario_classification"}`
	model, err := inference.Load(strings.NewReader(artifact))
	if err != nil {
		t.Fatal(err)
	}
	engine, err := live.NewEngine(model, "abc", "model.json", live.Options{Window: 30 * time.Second, Now: func() time.Time { return now },
		Ownership: func() collection.OwnershipState { return collection.OwnershipState{Available: true} }})
	if err != nil {
		t.Fatal(err)
	}
	return engine
}

func TestLiveDisabledExplainsHowToEnable(t *testing.T) {
	handler := NewWithSession(&neuralNoClient{}, t.TempDir(), nil, "", "")
	r := httptest.NewRequest("GET", "http://127.0.0.1:8787/api/live", nil)
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, r)
	var status live.Status
	if err := json.Unmarshal(w.Body.Bytes(), &status); err != nil || w.Code != 200 {
		t.Fatal(w.Code, err)
	}
	if status.Available || status.State != "disabled" || !strings.Contains(status.Message, "--model") || status.History == nil {
		t.Fatalf("status %+v", status)
	}
	r = httptest.NewRequest("GET", "http://example.com/api/live", nil)
	w = httptest.NewRecorder()
	handler.ServeHTTP(w, r)
	if w.Code != http.StatusForbidden {
		t.Fatalf("non-loopback host got %d", w.Code)
	}
}

func TestLiveStatusAndStreamReportPredictions(t *testing.T) {
	now := time.Date(2026, 12, 1, 12, 0, 30, 0, time.UTC)
	engine := liveEngine(t, now)
	server := &Server{Client: &neuralNoClient{}, RunsDir: t.TempDir(), Live: engine, keepAlive: 10 * time.Millisecond}
	ts := httptest.NewServer(server.Handler())
	defer ts.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	request, _ := http.NewRequestWithContext(ctx, "GET", ts.URL+"/api/live/stream", nil)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatalf("content type %q", response.Header.Get("Content-Type"))
	}
	reader := bufio.NewReader(response.Body)
	next := func() live.Status {
		for {
			line, err := reader.ReadString('\n')
			if err != nil {
				t.Fatal(err)
			}
			if strings.HasPrefix(line, "data: ") {
				var status live.Status
				if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &status); err != nil {
					t.Fatal(err)
				}
				return status
			}
		}
	}
	if first := next(); !first.Available || first.State != "waiting" || first.Model.Kind != "mlp" {
		t.Fatalf("first event %+v", first)
	}
	sample := telemetry.Sample{Timestamp: now, CPUMilli: 12, PodCount: 1, MemoryBytes: 1}
	if _, err := engine.Step([]telemetry.Sample{sample}); err != nil {
		t.Fatal(err)
	}
	update := next()
	if update.State != "live" || update.Latest == nil || update.Latest.Result.Predicted != "pod_crash:amf" || update.Latest.Correct != nil {
		t.Fatalf("update %+v", update)
	}
}
