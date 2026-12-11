package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lazypanic999/CorePulse/internal/collection"
)

func TestCLICollectionRefusesBeforeClusterOrOutputAccess(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("COREPULSE_LOCK_DIR", filepath.Join(dir, "shared-lock"))
	owner, err := collection.AcquireOwnership("another-dashboard")
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := owner.Release(); err != nil {
			t.Fatal(err)
		}
	}()
	runs := filepath.Join(dir, "different-run-directory")
	raw := filepath.Join(dir, "raw.jsonl")
	for _, args := range [][]string{
		{"baseline", "--runs", "1", "--samples", "2", "--metrics-wait", "1m", "--runs-dir", runs, "--telemetry", raw},
		{"pod-crash", "--target", "amf", "--apply", "--runs-dir", runs},
	} {
		code, err := run(args)
		if code != 1 || err == nil || !strings.Contains(err.Error(), "another-dashboard") {
			t.Fatalf("CLI bypassed collection ownership: %v => %d %v", args, code, err)
		}
	}
	for _, path := range []string{runs, raw} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("contending collection wrote output: %s %v", path, err)
		}
	}
	if code, err := run([]string{"pod-crash", "--target", "amf"}); code != 0 || err != nil {
		t.Fatalf("read-only dry run was blocked: %d %v", code, err)
	}
}

func TestInvalidSessionFlagsRefuseBeforeCluster(t *testing.T) {
	for _, args := range [][]string{{"baseline", "--session-id", "bad/session"}, {"pod-crash", "--target", "amf", "--apply", "--session-id", "bad session"}, {"serve", "--session-id", "bad session"}} {
		code, err := run(args)
		if code != 1 || err == nil || !strings.Contains(err.Error(), "session-id") {
			t.Fatalf("invalid declaration was not rejected first: %v => %d %v", args, code, err)
		}
	}
}

func TestDoctorArgumentsAndLockedCollection(t *testing.T) {
	if code, err := run([]string{"doctor", "--apply"}); code != 1 || err == nil {
		t.Fatalf("doctor accepted mutation arguments: %d %v", code, err)
	}
	t.Setenv("COREPULSE_LOCK_DIR", filepath.Join(t.TempDir(), "marker"))
	owner, err := collection.AcquireOwnership("existing-collection")
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := owner.Release(); err != nil {
			t.Fatal(err)
		}
	}()
	if code, err := run([]string{"doctor"}); code != 2 || err != nil {
		t.Fatalf("locked doctor did not return diagnostic exit code: %d %v", code, err)
	}
}

func TestPacketLossDryRunNeedsNoCluster(t *testing.T) {
	if code, err := run([]string{"packet-loss", "--target", "upf", "--loss", "10", "--duration", "30s"}); code != 0 || err != nil {
		t.Fatalf("dry-run: %d %v", code, err)
	}
	for _, args := range [][]string{
		{"packet-loss", "--target", "amf", "--loss", "10"},
		{"packet-loss", "--target", "upf", "--loss", "0"},
		{"packet-loss", "--target", "upf", "--loss", "10", "--duration", "1s"},
		{"packet-loss", "--target", "upf", "--loss", "10", "extra"},
	} {
		if code, err := run(args); code != 1 || err == nil {
			t.Fatalf("%v accepted: %d %v", args, code, err)
		}
	}
}
