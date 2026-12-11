package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/lazypanic999/CorePulse/internal/collection"
	"github.com/lazypanic999/CorePulse/internal/corepulse"
	"github.com/lazypanic999/CorePulse/internal/dashboard"
	"github.com/lazypanic999/CorePulse/internal/dataset"
	"github.com/lazypanic999/CorePulse/internal/evaluation"
	"github.com/lazypanic999/CorePulse/internal/neural"
	"github.com/lazypanic999/CorePulse/internal/runrecord"
	"github.com/lazypanic999/CorePulse/internal/telemetry"
)

// Set by release builds; source builds report dev.
var version = "dev"

func printJSON(value any) error {
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(value)
}

func saveJSON(path string, value any) error {
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(data, '\n'), 0644)
}

func run(args []string) (int, error) {
	if len(args) == 0 {
		return 1, errors.New("usage: corepulse <version|discover|doctor|hold|signals|verify-service|pod-crash|packet-loss|baseline|dataset|windows|sequences|source-frames|split|evaluate|serve> [options]")
	}
	client := corepulse.Kubectl{}
	switch args[0] {
	case "doctor":
		if len(args) != 1 {
			return 1, errors.New("doctor takes no arguments")
		}
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		ctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
		defer cancel()
		report := collection.Diagnose(ctx, corepulse.Kubectl{Context: ctx})
		if err := printJSON(report); err != nil {
			return 1, err
		}
		if !report.Ready {
			return 2, nil
		}
		return 0, nil
	case "signals":
		if len(args) != 1 {
			return 1, errors.New("signals takes no arguments")
		}
		result, err := corepulse.InspectSignals(client)
		if err != nil {
			return 1, err
		}
		return 0, printJSON(result)
	case "verify-service":
		if len(args) != 1 {
			return 1, errors.New("verify-service takes no arguments")
		}
		probe, err := corepulse.ProbeService(client)
		if err != nil {
			return 1, err
		}
		if err := printJSON(probe); err != nil {
			return 1, err
		}
		if probe.Status != "healthy" {
			return 2, nil
		}
		return 0, nil
	case "hold":
		flags := flag.NewFlagSet("hold", flag.ContinueOnError)
		flags.SetOutput(os.Stderr)
		operation := flags.String("operation", "", "name recorded in the ownership marker, e.g. recover-service")
		if err := flags.Parse(args[1:]); err != nil {
			return 1, err
		}
		return collection.Hold(*operation, flags.Args(), os.Stdout, os.Stderr)
	case "ownership-check":
		if len(args) != 1 {
			return 1, errors.New("ownership-check takes no arguments")
		}
		// Silent on success: the exit code is the contract for helpers.
		if _, err := collection.CheckHeld(os.Getenv(collection.HeldTokenEnv)); err != nil {
			return 1, err
		}
		return 0, nil
	case "version":
		if len(args) != 1 {
			return 1, errors.New("version takes no arguments")
		}
		fmt.Println(version)
		return 0, nil
	case "baseline":
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		client := corepulse.Kubectl{Context: ctx}
		flags := flag.NewFlagSet("baseline", flag.ContinueOnError)
		flags.SetOutput(os.Stderr)
		sessionID := flags.String("session-id", "", "explicit collection session declaration; absent means unknown")
		runs := flags.Int("runs", 3, "number of separate verified baseline runs")
		samples := flags.Int("samples", 4, "samples per run")
		interval := flags.Duration("interval", 10*time.Second, "interval between samples")
		metricsWait := flags.Duration("metrics-wait", 0, "optional pre-run wait for current pod metric coverage (up to 5m)")
		telemetryPath := flags.String("telemetry", filepath.Join("data", "telemetry.jsonl"), "raw telemetry JSONL")
		runsDir := flags.String("runs-dir", "runs", "run record directory")
		output := flags.String("output", filepath.Join("data", "dataset.csv"), "curated CSV output")
		if err := flags.Parse(args[1:]); err != nil {
			return 1, err
		}
		if err := runrecord.ValidateSessionID(*sessionID); err != nil {
			return 1, err
		}
		if flags.NArg() != 0 || *runs < 1 || *runs > 100 {
			return 1, errors.New("baseline needs 1 to 100 runs and no positional arguments")
		}
		if *samples < 2 || *interval < time.Second || *metricsWait < 0 || *metricsWait > 5*time.Minute {
			return 1, errors.New("baseline needs at least two samples, interval >= 1s, and metrics-wait between 0 and 5m")
		}
		return collection.WithOwnership("baseline", func() (int, error) {
			store := telemetry.NewStore(*telemetryPath)
			for i := 0; i < *runs; i++ {
				if *metricsWait > 0 {
					ready, err := collection.WaitForMetrics(ctx, client, *metricsWait)
					if err != nil {
						if errors.Is(err, context.Canceled) {
							return 130, err
						}
						return 1, err
					}
					fmt.Fprintf(os.Stderr, "Resource metrics cover %d essential pods after %d checks.\n", len(ready.Pods), ready.Checks)
				}
				record, err := collection.BaselineSessionContext(ctx, client, store, *runsDir, *samples, *interval, *sessionID)
				if record.RunID != "" {
					_ = printJSON(record)
				}
				if err != nil {
					if errors.Is(err, context.Canceled) {
						return 130, err
					}
					return 1, err
				}
			}
			summary, err := dataset.Build(*telemetryPath, *runsDir, *output)
			if err != nil {
				return 1, err
			}
			return 0, printJSON(summary)
		})
	case "dataset":
		flags := flag.NewFlagSet("dataset", flag.ContinueOnError)
		flags.SetOutput(os.Stderr)
		telemetryPath := flags.String("telemetry", filepath.Join("data", "telemetry.jsonl"), "raw telemetry JSONL")
		runsDir := flags.String("runs-dir", "runs", "run record directory")
		output := flags.String("output", filepath.Join("data", "dataset.csv"), "labeled CSV output")
		if err := flags.Parse(args[1:]); err != nil {
			return 1, err
		}
		if flags.NArg() != 0 {
			return 1, errors.New("unexpected positional arguments")
		}
		summary, err := dataset.Build(*telemetryPath, *runsDir, *output)
		if err != nil {
			return 1, err
		}
		return 0, printJSON(summary)
	case "windows":
		flags := flag.NewFlagSet("windows", flag.ContinueOnError)
		flags.SetOutput(os.Stderr)
		raw := flags.String("telemetry", filepath.Join("data", "telemetry.jsonl"), "raw telemetry JSONL")
		runs := flags.String("runs-dir", "runs", "run record directory")
		output := flags.String("output", filepath.Join("data", "windows.csv"), "run-aligned feature windows")
		duration := flags.Duration("window", 30*time.Second, "non-overlapping window duration (1s to 1h)")
		legacy := flags.Bool("allow-legacy", false, "include clean runs without protocol starting evidence (exploration only)")
		if err := flags.Parse(args[1:]); err != nil {
			return 1, err
		}
		if flags.NArg() != 0 {
			return 1, errors.New("unexpected positional arguments")
		}
		summary, err := dataset.BuildWindows(*raw, *runs, *output, dataset.WindowOptions{Duration: *duration, RequireProtocol: !*legacy})
		if err != nil {
			return 1, err
		}
		return 0, printJSON(summary)
	case "sequences":
		flags := flag.NewFlagSet("sequences", flag.ContinueOnError)
		flags.SetOutput(os.Stderr)
		raw := flags.String("telemetry", filepath.Join("data", "telemetry.jsonl"), "raw telemetry JSONL")
		runs := flags.String("runs-dir", "runs", "run record directory")
		output := flags.String("output", filepath.Join("data", "sequences.csv"), "run-aligned masked sequence steps")
		step := flags.Duration("step", 5*time.Second, "non-overlapping sequence step (1s to 1h)")
		legacy := flags.Bool("allow-legacy", false, "include clean runs without protocol starting evidence (exploration only)")
		if err := flags.Parse(args[1:]); err != nil {
			return 1, err
		}
		if flags.NArg() != 0 {
			return 1, errors.New("unexpected positional arguments")
		}
		summary, err := dataset.BuildSequences(*raw, *runs, *output, dataset.SequenceOptions{Step: *step, RequireProtocol: !*legacy})
		if err != nil {
			return 1, err
		}
		return 0, printJSON(summary)
	case "source-frames":
		flags := flag.NewFlagSet("source-frames", flag.ContinueOnError)
		flags.SetOutput(os.Stderr)
		raw := flags.String("telemetry", filepath.Join("data", "telemetry.jsonl"), "raw telemetry JSONL")
		output := flags.String("output", filepath.Join("reports", "source-frames.json"), "read-only source-frame diagnostic report")
		if err := flags.Parse(args[1:]); err != nil {
			return 1, err
		}
		if flags.NArg() != 0 {
			return 1, errors.New("unexpected positional arguments")
		}
		report, err := telemetry.AnalyzeFrames(*raw)
		if err != nil {
			return 1, err
		}
		if err := telemetry.WriteFrameReport(*output, report); err != nil {
			return 1, err
		}
		return 0, printJSON(report)
	case "split":
		flags := flag.NewFlagSet("split", flag.ContinueOnError)
		flags.SetOutput(os.Stderr)
		input := flags.String("input", filepath.Join("data", "windows.csv"), "window or masked sequence CSV input")
		output := flags.String("output", filepath.Join("data", "split.json"), "whole-run or whole-session split manifest")
		fraction := flags.Float64("test-fraction", 0.25, "held-out fraction per scenario in run mode, or of whole sessions")
		groupBy := flags.String("group-by", "run", "holdout grouping: run or session")
		seed := flags.Int64("seed", 42, "deterministic holdout seed")
		embargo := flags.Duration("embargo", 0, "purge training groups near held-out capture ranges (up to 24h)")
		legacy := flags.Bool("allow-legacy", false, "allow unverified protocol starts (exploration only)")
		if err := flags.Parse(args[1:]); err != nil {
			return 1, err
		}
		if flags.NArg() != 0 {
			return 1, errors.New("unexpected positional arguments")
		}
		manifest, err := dataset.Split(*input, *output, dataset.SplitOptions{TestFraction: *fraction, Seed: *seed, RequireProtocol: !*legacy, Embargo: *embargo, GroupBy: *groupBy})
		if err != nil {
			return 1, err
		}
		return 0, printJSON(manifest)
	case "serve":
		flags := flag.NewFlagSet("serve", flag.ContinueOnError)
		flags.SetOutput(os.Stderr)
		sessionID := flags.String("session-id", "", "explicit collection session declaration; absent means unknown")
		addr := flags.String("addr", "127.0.0.1:8787", "local dashboard address")
		runsDir := flags.String("runs-dir", "runs", "run record directory")
		evaluationPath := flags.String("evaluation", filepath.Join("reports", "evaluation.json"), "saved offline evaluation report to display")
		mlPython := flags.String("ml-python", "", "absolute locked Python 3.12 executable; enables offline synthetic neural training")
		if err := flags.Parse(args[1:]); err != nil {
			return 1, err
		}
		if err := runrecord.ValidateSessionID(*sessionID); err != nil {
			return 1, err
		}
		if flags.NArg() != 0 {
			return 1, errors.New("unexpected positional arguments")
		}
		host, _, err := net.SplitHostPort(*addr)
		if err != nil {
			return 1, fmt.Errorf("invalid dashboard address: %w", err)
		}
		ip := net.ParseIP(host)
		if host != "localhost" && (ip == nil || !ip.IsLoopback()) {
			return 1, errors.New("dashboard must bind to a loopback address")
		}
		var manager *neural.Manager
		if *mlPython != "" {
			root, err := os.Getwd()
			if err != nil {
				return 1, err
			}
			binary, err := os.Executable()
			if err != nil {
				return 1, err
			}
			manager, err = neural.New(root, *mlPython, binary)
			if err != nil {
				return 1, err
			}
		}
		fmt.Fprintf(os.Stderr, "CorePulse dashboard: http://%s\n", *addr)
		store := telemetry.NewStore(filepath.Join("data", "telemetry.jsonl"))
		store.Start(context.Background(), client, 10*time.Second)
		return 1, http.ListenAndServe(*addr, dashboard.NewWithNeural(client, *runsDir, store, *evaluationPath, *sessionID, manager))
	case "evaluate":
		flags := flag.NewFlagSet("evaluate", flag.ContinueOnError)
		flags.SetOutput(os.Stderr)
		input := flags.String("input", filepath.Join("data", "windows.csv"), "window CSV input")
		split := flags.String("split", filepath.Join("data", "split.json"), "whole-run or whole-session split manifest")
		output := flags.String("output", filepath.Join("reports", "evaluation.json"), "offline baseline evaluation report")
		threshold := flags.Float64("z-threshold", 3, "normal-only maximum absolute z-score threshold")
		synthetic := flags.Bool("synthetic", false, "explicitly mark invented example inputs; scores are not lab performance")
		legacy := flags.Bool("allow-legacy", false, "allow explicitly exploratory legacy splits")
		if err := flags.Parse(args[1:]); err != nil {
			return 1, err
		}
		if flags.NArg() != 0 {
			return 1, errors.New("unexpected positional arguments")
		}
		report, err := evaluation.Evaluate(*input, *split, *output, evaluation.Options{Threshold: *threshold, AllowLegacy: *legacy, Synthetic: *synthetic})
		if err != nil {
			return 1, err
		}
		return 0, printJSON(report)
	case "discover":
		flags := flag.NewFlagSet("discover", flag.ContinueOnError)
		flags.SetOutput(os.Stderr)
		snapshot := flags.String("snapshot", "", "analyze a saved Kubernetes List")
		output := flags.String("output", "", "save the JSON report")
		if err := flags.Parse(args[1:]); err != nil {
			return 1, err
		}
		if flags.NArg() != 0 {
			return 1, errors.New("unexpected positional arguments")
		}
		var result map[string]any
		var err error
		if *snapshot == "" {
			result, err = corepulse.Discover(client)
		} else {
			data, readErr := os.ReadFile(*snapshot)
			if readErr != nil {
				return 1, readErr
			}
			var source map[string]any
			if err = json.Unmarshal(data, &source); err == nil {
				result, err = corepulse.AnalyzeSnapshot(source, "offline-snapshot")
			}
		}
		if err != nil {
			return 1, err
		}
		if *output != "" {
			if err := saveJSON(*output, result); err != nil {
				return 1, err
			}
		}
		return 0, printJSON(result)
	case "packet-loss":
		flags := flag.NewFlagSet("packet-loss", flag.ContinueOnError)
		flags.SetOutput(os.Stderr)
		sessionID := flags.String("session-id", "", "explicit collection session declaration; absent means unknown")
		target := flags.String("target", "", "upf")
		loss := flags.Float64("loss", 0, "percent of egress user-plane packets to drop on the UPF tunnel device, (0, 100]")
		duration := flags.Duration("duration", time.Minute, "how long the loss stays in place (10s to 10m)")
		apply := flags.Bool("apply", false, "add the netem qdisc in the lab; rollback is always attempted")
		runsDir := flags.String("runs-dir", "runs", "run record directory")
		if err := flags.Parse(args[1:]); err != nil {
			return 1, err
		}
		if err := runrecord.ValidateSessionID(*sessionID); err != nil {
			return 1, err
		}
		if flags.NArg() != 0 {
			return 1, errors.New("unexpected positional arguments")
		}
		spec, err := corepulse.ValidatePacketLoss(*target, *loss, *duration)
		if err != nil {
			return 1, err
		}
		if !*apply {
			plan, err := corepulse.PlanPacketLoss(spec.Target, spec.LossPercent, spec.Duration)
			if err != nil {
				return 1, err
			}
			plan["mode"] = "dry-run"
			if *sessionID != "" {
				plan["session_id"] = *sessionID
			}
			return 0, printJSON(plan)
		}
		return collection.WithOwnership("packet-loss:"+spec.Target, func() (int, error) {
			preProbe, err := corepulse.ProbeService(client)
			if err != nil {
				return 1, err
			}
			if preProbe.Status != "healthy" {
				return 1, fmt.Errorf("fault run requires a healthy UE-to-UPF path before injection: %s", preProbe.Detail)
			}
			if _, err := corepulse.StableLabPods(client); err != nil {
				return 1, fmt.Errorf("fault run requires ready essential workloads: %w", err)
			}
			// An interrupt ends the hold early; the client is not bound to this
			// context, so rollback and the record still complete.
			ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			store := telemetry.NewStore(filepath.Join("data", "telemetry.jsonl"))
			result, err := collection.RunPacketLossSession(ctx, client, spec, *runsDir, preProbe, func() error { return store.Capture(client) }, *sessionID)
			if result != nil {
				result["run_record"] = filepath.Join(*runsDir, fmt.Sprint(result["run_id"])+".json")
				if printErr := printJSON(result); printErr != nil && err == nil {
					err = printErr
				}
			}
			if err != nil {
				return 1, err
			}
			if result["status"] == "rollback_unverified" {
				return 1, fmt.Errorf("packet loss may still be active: %v", result["error"])
			}
			recovery, _ := result["service_recovery"].(collection.Recovery)
			if result["status"] != "recovered" || recovery.Status != "service_recovered" || collection.ControlPlaneLost(result) {
				return 2, nil
			}
			return 0, nil
		})
	case "pod-crash":
		flags := flag.NewFlagSet("pod-crash", flag.ContinueOnError)
		flags.SetOutput(os.Stderr)
		sessionID := flags.String("session-id", "", "explicit collection session declaration; absent means unknown")
		target := flags.String("target", "", "amf or upf")
		apply := flags.Bool("apply", false, "delete one lab pod")
		runsDir := flags.String("runs-dir", "runs", "run record directory")
		if err := flags.Parse(args[1:]); err != nil {
			return 1, err
		}
		if err := runrecord.ValidateSessionID(*sessionID); err != nil {
			return 1, err
		}
		if flags.NArg() != 0 {
			return 1, errors.New("unexpected positional arguments")
		}
		if !*apply {
			plan, err := corepulse.PlanPodCrash(*target)
			if err != nil {
				return 1, err
			}
			plan["mode"] = "dry-run"
			if *sessionID != "" {
				plan["session_id"] = *sessionID
			}
			return 0, printJSON(plan)
		}
		return collection.WithOwnership("pod-crash:"+*target, func() (int, error) {
			preProbe, err := corepulse.ProbeService(client)
			if err != nil {
				return 1, err
			}
			if preProbe.Status != "healthy" {
				return 1, fmt.Errorf("fault run requires a healthy UE-to-UPF path before injection: %s", preProbe.Detail)
			}
			if _, err := corepulse.StableLabPods(client); err != nil {
				return 1, fmt.Errorf("fault run requires ready essential workloads: %w", err)
			}
			store := telemetry.NewStore(filepath.Join("data", "telemetry.jsonl"))
			result, err := collection.RunFaultSession(client, *target, *runsDir, preProbe, func() error { return store.Capture(client) }, *sessionID)
			if err != nil {
				return 1, err
			}
			path := filepath.Join(*runsDir, result["run_id"].(string)+".json")
			result["run_record"] = path
			if err := printJSON(result); err != nil {
				return 1, err
			}
			if result["status"] != "recovered" || result["service_recovery"].(collection.Recovery).Status != "service_recovered" || collection.ControlPlaneLost(result) {
				return 2, nil
			}
			return 0, nil
		})
	default:
		return 1, fmt.Errorf("unknown command %q; use version, discover, doctor, hold, signals, verify-service, pod-crash, baseline, dataset, windows, sequences, source-frames, split, evaluate, or serve", args[0])
	}
}

func main() {
	code, err := run(os.Args[1:])
	if err != nil {
		fmt.Fprintln(os.Stderr, "corepulse:", err)
	}
	os.Exit(code)
}
