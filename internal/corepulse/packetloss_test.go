package corepulse

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

// netemFake models one UPF pod and the root qdisc on its ogstun device.
type netemFake struct {
	context  string
	podName  string
	podUID   string
	qdisc    string // current `tc qdisc show` output
	noTC     bool
	addFails bool
	delFails bool
	// replaceAfterAdd swaps the pod (fresh namespace, default qdisc) once
	// netem has been added.
	replaceAfterAdd bool
	commands        [][]string
}

const defaultQdisc = "qdisc noqueue 0: root refcnt 2"

func newNetemFake() *netemFake {
	return &netemFake{context: LabContext, podName: "open5gs-upf-abc-123", podUID: "pod-1", qdisc: defaultQdisc}
}

func (f *netemFake) Run(_ time.Duration, args ...string) (string, error) {
	f.commands = append(f.commands, args)
	if len(args) == 2 && args[0] == "config" {
		return f.context, nil
	}
	if args[0] != "exec" {
		return "", errors.New("unexpected command " + strings.Join(args, " "))
	}
	if args[1] != "pod/"+f.podName {
		return "", errors.New("pod not found")
	}
	tc := args[5:]
	if f.noTC {
		return "", errors.New(`exec: "tc": executable file not found in $PATH`)
	}
	switch strings.Join(tc[:3], " ") {
	case "tc qdisc show":
		return f.qdisc, nil
	case "tc qdisc add":
		if f.addFails {
			return "", errors.New("RTNETLINK answers: Operation not permitted")
		}
		if f.qdisc != defaultQdisc {
			return "", errors.New("RTNETLINK answers: Exclusivity flag on, cannot modify")
		}
		f.qdisc = "qdisc netem cf01: root refcnt 2 limit 1000 loss " + tc[len(tc)-1]
		if f.replaceAfterAdd {
			f.podName, f.podUID, f.qdisc = "open5gs-upf-def-456", "pod-2", defaultQdisc
		}
		return "", nil
	case "tc qdisc del":
		if f.delFails {
			return "", errors.New("RTNETLINK answers: Device or resource busy")
		}
		if strings.Contains(f.qdisc, "netem cf01:") {
			f.qdisc = defaultQdisc
			return "", nil
		}
		return "", errors.New("RTNETLINK answers: Invalid handle")
	}
	return "", errors.New("unexpected tc command")
}

func (f *netemFake) GetJSON(args ...string) (map[string]any, error) {
	f.commands = append(f.commands, args)
	switch {
	case args[1] == "deployment/open5gs-upf":
		return map[string]any{
			"metadata": map[string]any{"name": "open5gs-upf", "namespace": LabNamespace, "uid": "deploy-uid"},
			"spec":     map[string]any{"replicas": float64(1), "selector": map[string]any{"matchLabels": map[string]any{"app": "upf"}}},
			"status":   map[string]any{"readyReplicas": float64(1)},
		}, nil
	case strings.HasPrefix(args[1], "replicaset/"):
		name := strings.TrimPrefix(args[1], "replicaset/")
		return map[string]any{"metadata": map[string]any{
			"name": name, "namespace": LabNamespace, "uid": name + "-uid",
			"ownerReferences": []any{ref("Deployment", "open5gs-upf", "deploy-uid")},
		}}, nil
	}
	rs := f.podName[:strings.LastIndex(f.podName, "-")]
	return map[string]any{"items": []any{map[string]any{
		"metadata": map[string]any{"name": f.podName, "namespace": LabNamespace, "uid": f.podUID,
			"ownerReferences": []any{ref("ReplicaSet", rs, rs+"-uid")}},
		"status": map[string]any{"phase": "Running", "conditions": []any{map[string]any{"type": "Ready", "status": "True"}}},
	}}}, nil
}

func (f *netemFake) ran(verb string) int {
	n := 0
	for _, c := range f.commands {
		if len(c) > 7 && c[0] == "exec" && c[5] == "tc" && c[7] == verb {
			n++
		}
	}
	return n
}

// fakeClock advances only when the fault waits.
type fakeClock struct{ t time.Time }

func (c *fakeClock) now() time.Time { return c.t }
func (c *fakeClock) wait(ctx context.Context, d time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	c.t = c.t.Add(d)
	return nil
}

func spec(t *testing.T) PacketLossSpec {
	t.Helper()
	s, err := ValidatePacketLoss("upf", 12.5, 30*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func runFake(t *testing.T, ctx context.Context, f *netemFake, observe func(), checkpoint func(map[string]any) error) (map[string]any, error) {
	t.Helper()
	clock := &fakeClock{t: time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)}
	return runPacketLoss(ctx, f, spec(t), observe, checkpoint, clock.wait, clock.now)
}

func TestValidatePacketLoss(t *testing.T) {
	bad := []struct {
		target string
		loss   float64
		d      time.Duration
	}{
		{"amf", 10, time.Minute}, {"upf", 0, time.Minute}, {"upf", -1, time.Minute}, {"upf", 100.5, time.Minute},
		{"upf", 10.125, time.Minute}, {"upf", 10, 5 * time.Second}, {"upf", 10, 11 * time.Minute},
	}
	for _, c := range bad {
		if _, err := ValidatePacketLoss(c.target, c.loss, c.d); err == nil {
			t.Fatalf("accepted %+v", c)
		}
	}
	if s, err := ValidatePacketLoss("upf", 100, 10*time.Second); err != nil || s.Deployment != "open5gs-upf" {
		t.Fatalf("%+v %v", s, err)
	}
	plan, err := PlanPacketLoss("upf", 12.5, time.Minute)
	if err != nil || plan["command"] != "tc qdisc add dev ogstun root handle cf01: netem loss 12.5%" || plan["fault"] != "packet_loss" {
		t.Fatalf("plan %v %v", plan, err)
	}
}

func TestRootQdiscParsing(t *testing.T) {
	cases := map[string]bool{
		"qdisc noqueue 0: root refcnt 2":                                    true,
		"qdisc fq_codel 0: root refcnt 2 limit 10240p flows 1024":           true,
		"qdisc mq 0: root\nqdisc fq_codel 0: parent :1 limit 10240p":        true,
		"qdisc netem cf01: root refcnt 2 limit 1000 loss 5%":                false,
		"qdisc tbf 1: root refcnt 2 rate 1Mbit":                             false,
		"qdisc prio 1: root\nqdisc netem 10: parent 1:1 limit 1000 loss 1%": false,
	}
	for output, want := range cases {
		got, _, err := qdiscIsDefault(output)
		if err != nil || got != want {
			t.Fatalf("%q: got %v err %v", output, got, err)
		}
	}
	if _, _, err := qdiscIsDefault(""); err == nil {
		t.Fatal("empty output accepted")
	}
	if ok, loss, _ := ourNetem("qdisc netem cf01: root refcnt 2 limit 1000 loss random 7.5%"); !ok || loss != 7.5 {
		t.Fatalf("old tc format: %v %v", ok, loss)
	}
	if ok, _, _ := ourNetem("qdisc netem 1: root refcnt 2 limit 1000 loss 5%"); ok {
		t.Fatal("foreign netem treated as ours")
	}
}

func TestPacketLossInjectsHoldsAndRollsBack(t *testing.T) {
	f := newNetemFake()
	phases := []string{}
	observed := 0
	result, err := runFake(t, context.Background(), f, func() { observed++ }, func(r map[string]any) error {
		if r["quality"] != "excluded" {
			t.Fatalf("unfinished run marked %v", r["quality"])
		}
		if p := r["phase"].(string); len(phases) == 0 || phases[len(phases)-1] != p {
			phases = append(phases, p)
		}
		return nil
	})
	if err != nil || result["status"] != "recovered" || f.qdisc != defaultQdisc {
		t.Fatalf("result=%v err=%v qdisc=%q", result, err, f.qdisc)
	}
	want := "prepared,injection_attempted,injected,held,rollback_attempted,fault_removed"
	if got := strings.Join(phases, ","); got != want {
		t.Fatalf("phases %s", got)
	}
	// 30 s at a 10 s cadence: observed at 0, 10, 20 and 30 s.
	if observed != 4 || f.ran("add") != 1 || f.ran("del") != 1 {
		t.Fatalf("observed=%d add=%d del=%d", observed, f.ran("add"), f.ran("del"))
	}
	if result["qdisc_applied"] != "qdisc netem cf01: root refcnt 2 limit 1000 loss 12.5%" || result["loss_percent"] != 12.5 {
		t.Fatalf("record %v", result)
	}
}

func TestPacketLossPreflightRefusalsNeverMutate(t *testing.T) {
	cases := map[string]func(*netemFake){
		"wrong context":    func(f *netemFake) { f.context = "production" },
		"tc missing":       func(f *netemFake) { f.noTC = true },
		"existing qdisc":   func(f *netemFake) { f.qdisc = "qdisc tbf 1: root refcnt 2 rate 1Mbit" },
		"leftover netem":   func(f *netemFake) { f.qdisc = "qdisc netem cf01: root refcnt 2 limit 1000 loss 5%" },
		"unparsable qdisc": func(f *netemFake) { f.qdisc = "garbage" },
	}
	for name, setup := range cases {
		f := newNetemFake()
		setup(f)
		saved := 0
		_, err := runFake(t, context.Background(), f, nil, func(map[string]any) error { saved++; return nil })
		if err == nil || f.ran("add") != 0 || f.ran("del") != 0 || saved != 0 {
			t.Fatalf("%s: err=%v add=%d del=%d saved=%d", name, err, f.ran("add"), f.ran("del"), saved)
		}
	}
}

func TestPacketLossFirstCheckpointFailureNeverMutates(t *testing.T) {
	f := newNetemFake()
	_, err := runFake(t, context.Background(), f, nil, func(map[string]any) error { return errors.New("disk full") })
	if err == nil || f.ran("add") != 0 {
		t.Fatalf("err=%v add=%d", err, f.ran("add"))
	}
}

func TestPacketLossRollsBackWhenCheckpointsFailAfterInjection(t *testing.T) {
	f := newNetemFake()
	_, err := runFake(t, context.Background(), f, nil, func(r map[string]any) error {
		if r["phase"] != "prepared" && r["phase"] != "injection_attempted" {
			return errors.New("disk full")
		}
		return nil
	})
	if err == nil || f.ran("add") != 1 || f.ran("del") != 1 || f.qdisc != defaultQdisc {
		t.Fatalf("err=%v add=%d del=%d qdisc=%q", err, f.ran("add"), f.ran("del"), f.qdisc)
	}
}

func TestPacketLossInterruptRollsBackAndExcludes(t *testing.T) {
	f := newNetemFake()
	ctx, cancel := context.WithCancel(context.Background())
	observed := 0
	result, err := runFake(t, ctx, f, func() {
		observed++
		if observed == 2 {
			cancel()
		}
	}, nil)
	if err != nil || result["status"] != "interrupted" || result["interrupted"] != true || f.qdisc != defaultQdisc {
		t.Fatalf("result=%v err=%v qdisc=%q", result, err, f.qdisc)
	}
}

func TestPacketLossFailedInjectionIsNotARun(t *testing.T) {
	f := newNetemFake()
	f.addFails = true
	result, err := runFake(t, context.Background(), f, nil, nil)
	if err != nil || result["status"] != "injection_failed" || f.ran("del") != 0 || !strings.Contains(result["injection_error"].(string), "not permitted") {
		t.Fatalf("result=%v err=%v", result, err)
	}
}

func TestPacketLossNeverDeletesAForeignQdisc(t *testing.T) {
	f := newNetemFake()
	result, err := runFake(t, context.Background(), f, func() {
		f.qdisc = "qdisc tbf 1: root refcnt 2 rate 1Mbit" // someone replaced ours
	}, nil)
	if err != nil || result["status"] != "rollback_unverified" || f.ran("del") != 0 {
		t.Fatalf("result=%v err=%v del=%d", result, err, f.ran("del"))
	}
	if !strings.Contains(result["error"].(string), "kubectl --context open5gs-lab exec pod/open5gs-upf-abc-123") {
		t.Fatalf("manual rollback missing: %v", result["error"])
	}
}

func TestPacketLossReportsUnverifiedRollback(t *testing.T) {
	f := newNetemFake()
	f.delFails = true
	result, err := runFake(t, context.Background(), f, nil, nil)
	if err != nil || result["status"] != "rollback_unverified" || f.ran("del") != 3 {
		t.Fatalf("result=%v err=%v del=%d", result, err, f.ran("del"))
	}
}

func TestPacketLossReplacedPodIsExcluded(t *testing.T) {
	f := newNetemFake()
	f.replaceAfterAdd = true
	result, err := runFake(t, context.Background(), f, nil, nil)
	// The fake replaces the pod straight after add, so verification fails on
	// the old pod; the run must end excluded and never touch the new pod's qdisc.
	if err != nil || result["status"] == "recovered" || f.ran("del") != 0 {
		t.Fatalf("result=%v err=%v del=%d", result, err, f.ran("del"))
	}
}
