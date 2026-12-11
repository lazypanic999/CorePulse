package corepulse

import (
	"testing"
	"time"
)

func TestInjectionTimestampBoundsSuccessfulDeleteAcceptance(t *testing.T) {
	f := newFake()
	var requested time.Time
	result, err := RunPodCrashWithCheckpoint(f, "amf", nil, func(r map[string]any) error {
		if r["phase"] == "delete_attempted" {
			var err error
			requested, err = time.Parse(time.RFC3339Nano, r["injection_requested_at"].(string))
			if err != nil || r["injected_at"] != nil || containsAction(f.commands, "delete") {
				t.Fatal("request boundary must precede the delete")
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	accepted, err := time.Parse(time.RFC3339Nano, result["injected_at"].(string))
	if err != nil || requested.IsZero() || accepted.Before(requested) {
		t.Fatalf("invalid injection bounds: %v", result)
	}
}

func TestFailedDeleteCannotClaimAnInjectionTime(t *testing.T) {
	f := newFake()
	f.failedAction = "delete"
	result, err := RunPodCrashWithCheckpoint(f, "amf", nil, func(map[string]any) error { return nil })
	if err != nil || result["injected_at"] != nil || result["injection_requested_at"] == nil {
		t.Fatalf("failed delete claimed injection: %v %v", result, err)
	}
}
