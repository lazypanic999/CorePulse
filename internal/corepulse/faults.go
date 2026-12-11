package corepulse

import (
	"crypto/rand"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
)

const LabContext = "open5gs-lab"

var allowedTargets = map[string]string{"amf": "open5gs-amf", "upf": "open5gs-upf"}

// StableLabPods checks the essential registration and user-plane workloads.
func StableLabPods(client Client) (map[string]string, error) {
	names := []string{"open5gs-amf", "open5gs-smf", "open5gs-udr", "open5gs-upf", "ueransim-gnb", "ueransim-ue"}
	pods := make(map[string]string, len(names))
	for _, name := range names {
		pod, err := selectedPod(client, name)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		pods[name] = pod
	}
	return pods, nil
}

func PlanPodCrash(target string) (map[string]any, error) {
	deployment, ok := allowedTargets[target]
	if !ok {
		return nil, fmt.Errorf("target must be one of: amf, upf")
	}
	return map[string]any{
		"fault": "pod_crash", "target": target, "namespace": LabNamespace, "deployment": deployment,
		"effect":   "Delete one ready, deployment-owned pod; Kubernetes creates its replacement.",
		"recovery": "Wait for the deployment to become available again.",
	}, nil
}

func selectedPod(client Client, deployment string) (string, error) {
	name, _, err := selectedPodInfo(client, deployment)
	return name, err
}

// selectedPodInfo is selectedPod that also returns the pod IP it read. It
// serves read-only checks; mutation uses verifiedTargetPod instead.
func selectedPodInfo(client Client, deployment string) (string, string, error) {
	_, pod, err := selectedPodObjects(client, deployment)
	if err != nil {
		return "", "", err
	}
	metadata := object(pod["metadata"])
	name := stringValue(metadata["name"])
	if name == "" {
		return "", "", fmt.Errorf("target pod has no name")
	}
	owned := false
	for _, raw := range array(metadata["ownerReferences"]) {
		owner := object(raw)
		if owner["kind"] == "ReplicaSet" && strings.HasPrefix(stringValue(owner["name"]), deployment+"-") {
			owned = true
		}
	}
	if !owned {
		return "", "", fmt.Errorf("matching pod is not owned by the expected deployment")
	}
	return name, stringValue(object(pod["status"])["podIP"]), nil
}

// selectedPodObjects reads the deployment and its single running, ready pod
// selected by the deployment's matchLabels.
func selectedPodObjects(client Client, deployment string) (map[string]any, map[string]any, error) {
	data, err := client.GetJSON("get", "deployment/"+deployment, "--namespace", LabNamespace)
	if err != nil {
		return nil, nil, err
	}
	spec, status := object(data["spec"]), object(data["status"])
	selector := object(spec["selector"])
	labels := object(selector["matchLabels"])
	if len(labels) == 0 || len(array(selector["matchExpressions"])) > 0 {
		return nil, nil, fmt.Errorf("deployment selector is missing or has unsupported expressions")
	}
	replicas := spec["replicas"]
	if replicas == nil {
		replicas = float64(1)
	}
	if replicas != float64(1) && replicas != 1 {
		return nil, nil, fmt.Errorf("target deployment must have exactly one ready replica")
	}
	if status["readyReplicas"] != float64(1) && status["readyReplicas"] != 1 {
		return nil, nil, fmt.Errorf("target deployment must have exactly one ready replica")
	}
	keys := make([]string, 0, len(labels))
	for key := range labels {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, key := range keys {
		value, ok := labels[key].(string)
		if !ok || key == "" || value == "" || strings.ContainsAny(key+value, ",= ") {
			return nil, nil, fmt.Errorf("deployment selector has invalid labels")
		}
		parts = append(parts, key+"="+value)
	}
	pods, err := client.GetJSON("get", "pods", "--namespace", LabNamespace, "--selector", strings.Join(parts, ","))
	if err != nil {
		return nil, nil, err
	}
	items := array(pods["items"])
	if len(items) != 1 {
		return nil, nil, fmt.Errorf("expected exactly one matching pod")
	}
	pod := object(items[0])
	podStatus := object(pod["status"])
	if podStatus["phase"] != "Running" {
		return nil, nil, fmt.Errorf("target pod is not running")
	}
	ready := false
	for _, raw := range array(podStatus["conditions"]) {
		c := object(raw)
		if c["type"] == "Ready" && c["status"] == "True" {
			ready = true
		}
	}
	if !ready {
		return nil, nil, fmt.Errorf("target pod is not ready")
	}
	return data, pod, nil
}

func newRunID() (string, error) {
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		return "", err
	}
	id[6] = (id[6] & 0x0f) | 0x40
	id[8] = (id[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", id[:4], id[4:6], id[6:8], id[8:10], id[10:]), nil
}

// RunPodCrash checks the lab context and workload before any mutation.
func RunPodCrash(client Client, target string) (map[string]any, error) {
	return RunPodCrashWithObserver(client, target, nil)
}

// RunPodCrashWithObserver invokes a read-only sampler after each fault step.
func RunPodCrashWithObserver(client Client, target string, observe func()) (map[string]any, error) {
	return RunPodCrashWithCheckpoint(client, target, observe, nil)
}

// RunPodCrashWithCheckpoint requires the initial checkpoint to succeed before
// deletion and persists each completed step before starting the next wait.
func RunPodCrashWithCheckpoint(client Client, target string, observe func(), checkpoint func(map[string]any) error) (result map[string]any, runErr error) {
	plan, err := PlanPodCrash(target)
	if err != nil {
		return nil, err
	}
	context, err := client.Run(30*time.Second, "config", "current-context")
	if err != nil {
		return nil, err
	}
	if context != LabContext {
		return nil, fmt.Errorf("current context %q differs from lab context %q", context, LabContext)
	}
	deployment := stringValue(plan["deployment"])
	chain, err := verifiedTargetPod(client, deployment)
	if err != nil {
		return nil, err
	}
	pod := chain.Name
	id, err := newRunID()
	if err != nil {
		return nil, err
	}
	result = map[string]any{
		"schema_version": 1, "run_id": id, "fault": "pod_crash", "target": target,
		"context": context, "namespace": LabNamespace, "pod_deleted": pod, "pod_deleted_uid": chain.UID,
		"replica_set": chain.ReplicaSet, "replica_set_uid": chain.ReplicaSetUID, "deployment_uid": chain.DeploymentUID,
		"started_at": time.Now().UTC().Format(time.RFC3339Nano), "ended_at": nil, "status": "recovery_pending",
		"quality": "excluded", "phase": "prepared",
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
	defer func() {
		result["ended_at"] = time.Now().UTC().Format(time.RFC3339Nano)
		if runErr != nil {
			result["status"], result["error"] = "recovery_unverified", runErr.Error()
		}
		runErr = errors.Join(runErr, persist())
	}()
	// Record any failure after the delete attempt so the caller can persist it.
	steps := []struct {
		phase   string
		timeout time.Duration
		args    []string
	}{
		{"delete_requested", 30 * time.Second, nil},
		{"delete_observed", 210 * time.Second, []string{"wait", "--for=delete", "pod/" + pod, "--namespace", LabNamespace, "--timeout=180s"}},
		{"deployment_available", 210 * time.Second, []string{"rollout", "status", "deployment/" + deployment, "--namespace", LabNamespace, "--timeout=180s"}},
	}
	for _, step := range steps {
		if step.phase == "delete_requested" {
			result["phase"] = "delete_attempted"
			result["injection_requested_at"] = time.Now().UTC().Format(time.RFC3339Nano)
			if err := persist(); err != nil {
				return result, err
			}
		}
		var err error
		if step.phase == "delete_requested" {
			// The UID precondition refuses a replacement that took the name.
			err = deletePodWithUID(client, step.timeout, chain)
			if err != nil && strings.Contains(err.Error(), "precondition") {
				err = fmt.Errorf("pod %s UID changed before deletion; nothing was deleted: %w", pod, err)
			}
		} else {
			_, err = client.Run(step.timeout, step.args...)
		}
		if err != nil {
			result["status"], result["error"] = "recovery_unverified", err.Error()
			return result, nil
		}
		if step.phase == "delete_requested" {
			// This bounds API acceptance; it does not claim the exact instant
			// the container process stopped executing.
			result["injected_at"] = time.Now().UTC().Format(time.RFC3339Nano)
		}
		result["phase"] = step.phase
		if err := persist(); err != nil {
			return result, err
		}
		if observe != nil {
			observe()
			if err := persist(); err != nil {
				return result, err
			}
		}
	}
	replacement, err := verifiedTargetPod(client, deployment)
	if err == nil && (replacement.UID == chain.UID || replacement.Name == pod) {
		err = fmt.Errorf("no replacement pod was observed")
	}
	if err == nil && replacement.DeploymentUID != chain.DeploymentUID {
		err = fmt.Errorf("deployment %s was replaced during the run", deployment)
	}
	if err != nil {
		result["status"], result["error"] = "recovery_unverified", err.Error()
		return result, nil
	}
	result["replacement_pod"], result["replacement_pod_uid"], result["status"] = replacement.Name, replacement.UID, "recovered"
	result["phase"] = "deployment_recovered"
	return result, nil
}
