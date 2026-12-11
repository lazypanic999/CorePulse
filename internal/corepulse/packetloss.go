package corepulse

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
)

// Packet loss is injected with tc netem on the egress queue of the UPF's
// user-plane tunnel device. Downlink user-plane packets, including the
// replies to the service probe's UE-to-UPF ping, leave through this queue;
// PFCP (N4) and NGAP (N2) traffic do not, so the fault stays on the user
// plane. The qdisc lives in the pod's network namespace and disappears with
// the pod.
const (
	PacketLossDevice = "ogstun"
	// netemHandle marks the qdisc as CorePulse's own; rollback removes only a
	// root qdisc with this handle.
	netemHandle = "cf01:"

	MinPacketLossDuration  = 10 * time.Second
	MaxPacketLossDuration  = 10 * time.Minute
	packetLossObserveEvery = 10 * time.Second
)

var packetLossTargets = map[string]string{"upf": "open5gs-upf"}

// PacketLossSpec is a validated packet-loss request.
type PacketLossSpec struct {
	Target      string
	Deployment  string
	LossPercent float64
	Duration    time.Duration
}

// ValidatePacketLoss checks the request without contacting the cluster. Loss
// is a percentage in (0, 100] with at most two decimals, so the value tc
// reports back can be compared exactly.
func ValidatePacketLoss(target string, lossPercent float64, duration time.Duration) (PacketLossSpec, error) {
	deployment, ok := packetLossTargets[target]
	if !ok {
		return PacketLossSpec{}, fmt.Errorf("packet-loss target must be: upf")
	}
	if math.IsNaN(lossPercent) || lossPercent <= 0 || lossPercent > 100 {
		return PacketLossSpec{}, fmt.Errorf("loss must be greater than 0 and at most 100 percent")
	}
	if math.Abs(lossPercent*100-math.Round(lossPercent*100)) > 1e-6 {
		return PacketLossSpec{}, fmt.Errorf("loss may have at most two decimals")
	}
	if duration < MinPacketLossDuration || duration > MaxPacketLossDuration {
		return PacketLossSpec{}, fmt.Errorf("duration must be between %s and %s", MinPacketLossDuration, MaxPacketLossDuration)
	}
	return PacketLossSpec{Target: target, Deployment: deployment, LossPercent: math.Round(lossPercent*100) / 100, Duration: duration}, nil
}

func formatPercent(value float64) string {
	return strconv.FormatFloat(value, 'f', -1, 64) + "%"
}

func (s PacketLossSpec) applyCommand() []string {
	return []string{"tc", "qdisc", "add", "dev", PacketLossDevice, "root", "handle", netemHandle, "netem", "loss", formatPercent(s.LossPercent)}
}

func showCommand() []string { return []string{"tc", "qdisc", "show", "dev", PacketLossDevice} }

func deleteCommand() []string {
	return []string{"tc", "qdisc", "del", "dev", PacketLossDevice, "root", "handle", netemHandle}
}

// ManualRollback is the command an operator can run when automatic rollback
// could not be verified.
func ManualRollback(pod string) string {
	return "kubectl --context " + LabContext + " exec pod/" + pod + " --namespace " + LabNamespace + " -- " + strings.Join(deleteCommand(), " ")
}

func PlanPacketLoss(target string, lossPercent float64, duration time.Duration) (map[string]any, error) {
	spec, err := ValidatePacketLoss(target, lossPercent, duration)
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"fault": "packet_loss", "target": spec.Target, "namespace": LabNamespace, "deployment": spec.Deployment,
		"device": PacketLossDevice, "loss_percent": spec.LossPercent, "duration_seconds": spec.Duration.Seconds(),
		"effect":   fmt.Sprintf("Add a netem qdisc dropping %s of egress packets on %s in the UPF pod for %s.", formatPercent(spec.LossPercent), PacketLossDevice, spec.Duration),
		"command":  strings.Join(spec.applyCommand(), " "),
		"rollback": strings.Join(deleteCommand(), " ") + " (only when the root qdisc is CorePulse's " + netemHandle + " netem; verified afterwards)",
		"requires": "tc (iproute2) in the UPF container and an unmodified default root qdisc on " + PacketLossDevice,
	}, nil
}

// rootQdisc parses `tc qdisc show dev X` and returns the root qdisc's kind,
// handle and line. The kernel default root qdisc has handle 0:.
func rootQdisc(output string) (kind, handle, line string, err error) {
	for _, raw := range strings.Split(output, "\n") {
		fields := strings.Fields(raw)
		if len(fields) >= 4 && fields[0] == "qdisc" && fields[3] == "root" {
			if kind != "" {
				return "", "", "", fmt.Errorf("tc reported more than one root qdisc")
			}
			kind, handle, line = fields[1], fields[2], strings.TrimSpace(raw)
		}
	}
	if kind == "" {
		return "", "", "", fmt.Errorf("tc reported no root qdisc for %s", PacketLossDevice)
	}
	return kind, handle, line, nil
}

// qdiscIsDefault reports whether the device carries only the kernel default
// root qdisc and no netem anywhere.
func qdiscIsDefault(output string) (bool, string, error) {
	_, handle, line, err := rootQdisc(output)
	if err != nil {
		return false, "", err
	}
	return handle == "0:" && !strings.Contains(output, "netem"), line, nil
}

// ourNetem reports whether the root qdisc is CorePulse's netem and, if so,
// the loss it reports.
func ourNetem(output string) (bool, float64, string) {
	kind, handle, line, err := rootQdisc(output)
	if err != nil || kind != "netem" || handle != netemHandle {
		return false, 0, line
	}
	fields := strings.Fields(line)
	for i, field := range fields {
		if field == "loss" && i+1 < len(fields) {
			value := fields[i+1]
			if value == "random" && i+2 < len(fields) { // older tc prints "loss random 10%"
				value = fields[i+2]
			}
			loss, err := strconv.ParseFloat(strings.TrimSuffix(value, "%"), 64)
			if err == nil {
				return true, loss, line
			}
		}
	}
	return true, -1, line
}

func execInPod(client Client, timeout time.Duration, pod string, command []string) (string, error) {
	args := append([]string{"exec", "pod/" + pod, "--namespace", LabNamespace, "--"}, command...)
	return client.Run(timeout, args...)
}

// RunPacketLossWithCheckpoint injects packet loss, holds it for the requested
// duration while calling observe about every 10 s, and always attempts a
// verified rollback, including after ctx is cancelled. The client must not be
// bound to ctx, or the rollback after an interrupt would be cancelled too.
//
// The first checkpoint must succeed before anything is changed. The result's
// status is "recovered" only when the qdisc is verified gone from the same
// pod; "rollback_unverified" means an operator must check the lab and the
// record carries the manual command.
func RunPacketLossWithCheckpoint(ctx context.Context, client Client, spec PacketLossSpec, observe func(), checkpoint func(map[string]any) error) (result map[string]any, runErr error) {
	return runPacketLoss(ctx, client, spec, observe, checkpoint, waitFor, time.Now)
}

func waitFor(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func runPacketLoss(ctx context.Context, client Client, spec PacketLossSpec, observe func(), checkpoint func(map[string]any) error, wait func(context.Context, time.Duration) error, now func() time.Time) (result map[string]any, runErr error) {
	if _, err := ValidatePacketLoss(spec.Target, spec.LossPercent, spec.Duration); err != nil {
		return nil, err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	current, err := client.Run(30*time.Second, "config", "current-context")
	if err != nil {
		return nil, err
	}
	if current != LabContext {
		return nil, fmt.Errorf("current context %q differs from lab context %q", current, LabContext)
	}
	chain, err := verifiedTargetPod(client, spec.Deployment)
	if err != nil {
		return nil, err
	}
	before, err := execInPod(client, 30*time.Second, chain.Name, showCommand())
	if err != nil {
		return nil, fmt.Errorf("cannot read qdiscs on %s in pod %s (is tc installed in the UPF container?): %w", PacketLossDevice, chain.Name, err)
	}
	clean, beforeLine, err := qdiscIsDefault(before)
	if err != nil {
		return nil, err
	}
	if !clean {
		return nil, fmt.Errorf("%s in pod %s already has a non-default qdisc (%s); refusing to change it", PacketLossDevice, chain.Name, beforeLine)
	}
	id, err := newRunID()
	if err != nil {
		return nil, err
	}
	result = map[string]any{
		"schema_version": 1, "run_id": id, "fault": "packet_loss", "target": spec.Target,
		"context": current, "namespace": LabNamespace, "deployment": spec.Deployment, "deployment_uid": chain.DeploymentUID,
		"pod": chain.Name, "pod_uid": chain.UID, "device": PacketLossDevice,
		"loss_percent": spec.LossPercent, "duration_seconds": spec.Duration.Seconds(),
		"qdisc_before": beforeLine, "rollback_command": ManualRollback(chain.Name),
		"started_at": time.Now().UTC().Format(time.RFC3339Nano), "ended_at": nil,
		"status": "recovery_pending", "quality": "excluded", "phase": "prepared",
	}
	persist := func() error {
		if checkpoint == nil {
			return nil
		}
		if err := checkpoint(result); err != nil {
			return fmt.Errorf("save fault checkpoint: %w", err)
		}
		return nil
	}
	if err := persist(); err != nil {
		return result, err
	}
	injected := false
	defer func() {
		if injected {
			rollbackErr := rollbackPacketLoss(client, chain, result, persist, wait)
			runErr = errors.Join(runErr, rollbackErr)
		}
		result["ended_at"] = time.Now().UTC().Format(time.RFC3339Nano)
		if runErr != nil && result["status"] == "recovery_pending" {
			result["status"], result["error"] = "recovery_unverified", runErr.Error()
		}
		runErr = errors.Join(runErr, persist())
	}()

	result["phase"] = "injection_attempted"
	if err := persist(); err != nil {
		return result, err
	}
	// From here on the qdisc may exist, so rollback is always attempted.
	injected = true
	if _, err := execInPod(client, 30*time.Second, chain.Name, spec.applyCommand()); err != nil {
		result["injection_error"] = err.Error()
		return result, nil
	}
	shown, err := execInPod(client, 30*time.Second, chain.Name, showCommand())
	ours, loss, line := ourNetem(shown)
	if err != nil || !ours || math.Abs(loss-spec.LossPercent) > 0.005 {
		result["injection_error"] = fmt.Sprintf("netem not verified after add: %s", line)
		if err != nil {
			result["injection_error"] = err.Error()
		}
		return result, nil
	}
	result["qdisc_applied"] = line
	result["injected_at"] = time.Now().UTC().Format(time.RFC3339Nano)
	result["phase"] = "injected"
	if err := persist(); err != nil {
		return result, err
	}
	deadline := now().Add(spec.Duration)
	for {
		if observe != nil {
			observe()
			if err := persist(); err != nil {
				return result, err
			}
		}
		remaining := deadline.Sub(now())
		if remaining <= 0 {
			break
		}
		if remaining > packetLossObserveEvery {
			remaining = packetLossObserveEvery
		}
		if err := wait(ctx, remaining); err != nil {
			result["interrupted"] = true
			result["interrupted_at"] = time.Now().UTC().Format(time.RFC3339Nano)
			break
		}
	}
	result["phase"] = "held"
	return result, persist()
}

// rollbackPacketLoss removes CorePulse's qdisc from the same pod and verifies
// the device is back to its default root qdisc. It never deletes a qdisc it
// does not recognize as its own.
//
// A failing checkpoint never stops the rollback itself: the lab is restored
// first and the persistence errors are returned afterwards.
func rollbackPacketLoss(client Client, chain podIdentity, result map[string]any, save func() error, wait func(context.Context, time.Duration) error) error {
	var saveErrs error
	persist := func() error {
		saveErrs = errors.Join(saveErrs, save())
		return saveErrs
	}
	result["phase"] = "rollback_attempted"
	_ = persist()
	rollback := map[string]any{"attempted_at": time.Now().UTC().Format(time.RFC3339Nano)}
	result["rollback"] = rollback
	fail := func(reason string) error {
		rollback["status"] = "unverified"
		rollback["detail"] = reason
		result["status"], result["error"] = "rollback_unverified", reason+"; check the lab and run: "+ManualRollback(chain.Name)
		return persist()
	}
	current, err := verifiedTargetPod(client, chain.Deployment)
	if err != nil {
		return fail("could not re-identify the target pod: " + err.Error())
	}
	if current.UID != chain.UID {
		// The qdisc died with the old network namespace. The run had a second,
		// unplanned fault, so it must not count as a clean packet-loss run.
		shown, err := execInPod(client, 30*time.Second, current.Name, showCommand())
		clean, line, parseErr := qdiscIsDefault(shown)
		rollback["replacement_pod"], rollback["replacement_pod_uid"] = current.Name, current.UID
		if err != nil || parseErr != nil || !clean {
			return fail(fmt.Sprintf("pod was replaced during the run and the replacement's qdisc could not be confirmed as default (%s)", line))
		}
		rollback["status"], rollback["qdisc_after"] = "pod_replaced", line
		result["status"], result["error"] = "pod_replaced", "the target pod was replaced during the packet-loss run"
		return persist()
	}
	var lastLine string
	for attempt := 0; attempt < 3; attempt++ {
		if attempt > 0 {
			_ = wait(context.Background(), 2*time.Second)
		}
		shown, err := execInPod(client, 30*time.Second, chain.Name, showCommand())
		if err != nil {
			lastLine = err.Error()
			continue
		}
		if clean, line, err := qdiscIsDefault(shown); err == nil && clean {
			rollback["status"], rollback["qdisc_after"] = "removed", line
			rollback["verified_at"] = time.Now().UTC().Format(time.RFC3339Nano)
			result["phase"] = "fault_removed"
			delete(result, "error")
			// Only a fully held fault is a usable experiment. A failed
			// injection or an interrupted hold is restored but excluded.
			switch {
			case result["injection_error"] != nil:
				result["status"] = "injection_failed"
			case result["interrupted"] == true:
				result["status"] = "interrupted"
			default:
				result["status"] = "recovered"
			}
			return persist()
		}
		ours, _, line := ourNetem(shown)
		lastLine = line
		if !ours {
			return fail("root qdisc is not CorePulse's netem and was left untouched: " + line)
		}
		if _, err := execInPod(client, 30*time.Second, chain.Name, deleteCommand()); err != nil {
			lastLine = err.Error()
		}
	}
	return fail("netem still present or unreadable after three attempts: " + lastLine)
}
