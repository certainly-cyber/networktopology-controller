package controller

import (
	"context"
	"reflect"
	"testing"
	"time"

	agfake "github.com/diktyo-io/appgroup-api/pkg/generated/clientset/versioned/fake"
	aginformers "github.com/diktyo-io/appgroup-api/pkg/generated/informers/externalversions"
	"github.com/diktyo-io/networktopology-api/pkg/apis/networktopology/v1alpha1"
	ntfake "github.com/diktyo-io/networktopology-api/pkg/generated/clientset/versioned/fake"
	ntinformers "github.com/diktyo-io/networktopology-api/pkg/generated/informers/externalversions"
	v1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/informers"
	"k8s.io/client-go/kubernetes/fake"
)

// ===== BEGIN M2 =====

func latencyNode(name string) *v1.Node {
	return &v1.Node{ObjectMeta: metav1.ObjectMeta{Name: name}}
}

func TestNodeAverageLatency(t *testing.T) {
	nodes := []*v1.Node{latencyNode("a"), latencyNode("b"), latencyNode("c"), latencyNode("d")}
	data := map[string]string{
		"netperf.p90.latency.milliseconds.origin.a.destination.a":    "999",
		"netperf.p90.latency.milliseconds.origin.a.destination.b":    "0",
		"netperf.p90.latency.milliseconds.origin.a.destination.c":    "1.125",
		"netperf.p90.latency.milliseconds.origin.a.destination.d":    "2.250",
		"netperf.p90.latency.milliseconds.origin.a.destination.gone": "999",
		"netperf.p90.latency.milliseconds.origin.b.destination.a":    "8",
		"netperf.p90.latency.milliseconds.origin.b.destination.c":    "-2",
		"netperf.p90.latency.milliseconds.origin.c.destination.a":    "NaN",
		"netperf.p90.latency.milliseconds.origin.c.destination.b":    "bad",
		"netperf.p90.latency.milliseconds.origin.c.destination.d":    "+Inf",
		"netperf.p90.latency.milliseconds.origin.d.destination.c":    "0",
	}
	want := map[string]v1alpha1.NodeLatency{
		"a": {AverageMicroseconds: 1125, MeasuredPeers: 3},
		"b": {AverageMicroseconds: 8000, MeasuredPeers: 1},
		"d": {AverageMicroseconds: 0, MeasuredPeers: 1},
	}
	for i := 0; i < 2; i++ {
		got, sums := nodeAverageLatency(nodes, data)
		// Check the sums used in the logs against the same directed samples that determine status.
		if !reflect.DeepEqual(sums, map[string]float64{"a": 3375, "b": 8000, "d": 0}) {
			t.Fatalf("unexpected sums: %v", sums)
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("pass %d: got %v, want %v", i, got, want)
		}
	}
	single, _ := nodeAverageLatency(nodes[:1], data)
	empty, _ := nodeAverageLatency(nodes, nil)
	if single != nil || empty != nil {
		t.Fatal("a self measurement or missing data must not produce a latency table")
	}
}

func TestLatencyLogChanges(t *testing.T) {
	// A zero sample counts as a peer. Log peer count changes even if the mean stays the same, and ignore weight-only updates.
	old := &v1alpha1.NetworkTopology{}
	old.Status.NodeAverageLatency = map[string]v1alpha1.NodeLatency{
		"same": {MeasuredPeers: 1}, "removed": {MeasuredPeers: 1}, "count": {MeasuredPeers: 2},
	}
	next := old.DeepCopy()
	if n := logLatencyCalculation(old, next, "1", nil); n != 0 {
		t.Fatalf("identical map has %d changes", n)
	}
	delete(next.Status.NodeAverageLatency, "removed")
	next.Status.NodeAverageLatency["added"] = v1alpha1.NodeLatency{MeasuredPeers: 1}
	next.Status.NodeAverageLatency["count"] = v1alpha1.NodeLatency{MeasuredPeers: 1}
	if n := logLatencyCalculation(old, next, "2", nil); n != 3 {
		t.Fatalf("add, remove and peer count change: got %d", n)
	}
}

func TestNodeLatencyReconciliation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	const ns = "default"
	cm := &v1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: "netperf", Namespace: ns},
		Data: map[string]string{
			"netperf.p90.latency.milliseconds.origin.a.destination.b": "0",
			"netperf.p90.latency.milliseconds.origin.b.destination.a": "2",
			"netperf.p90.latency.milliseconds.origin.a.destination.c": "4",
			"netperf.p90.latency.milliseconds.origin.c.destination.a": "0",
		},
	}
	nt := &v1alpha1.NetworkTopology{
		ObjectMeta: metav1.ObjectMeta{Name: "cluster", Namespace: ns},
		Spec:       v1alpha1.NetworkTopologySpec{ConfigmapName: cm.Name},
	}
	core := fake.NewSimpleClientset(latencyNode("a"), latencyNode("b"), cm)
	client := ntfake.NewSimpleClientset(nt)
	kf := informers.NewSharedInformerFactory(core, 0)
	nf := ntinformers.NewSharedInformerFactory(client, 0)
	af := aginformers.NewSharedInformerFactory(agfake.NewSimpleClientset(), 0)
	v := kf.Core().V1()
	ctrl := NewNetworkTopologyController(core, nf.Networktopology().V1alpha1().NetworkTopologies(),
		af.Appgroup().V1alpha1().AppGroups(), v.Nodes(), v.Pods(), v.ConfigMaps(), client, time.Hour)
	kf.Start(ctx.Done())
	nf.Start(ctx.Done())
	af.Start(ctx.Done())
	go ctrl.Run(1, ctx.Done())

	// A one-hour calculation period makes each transition depend on an informer event.
	check := func(step string, want map[string]v1alpha1.NodeLatency) {
		t.Helper()
		var got map[string]v1alpha1.NodeLatency
		err := wait.PollImmediate(20*time.Millisecond, 10*time.Second, func() (bool, error) {
			current, err := client.NetworktopologyV1alpha1().NetworkTopologies(ns).Get(ctx, nt.Name, metav1.GetOptions{})
			if err != nil {
				return false, err
			}
			got = current.Status.NodeAverageLatency
			return reflect.DeepEqual(got, want), nil
		})
		if err != nil {
			t.Fatalf("%s: %v, got %#v, want %#v", step, err, got, want)
		}
	}
	check("initial", map[string]v1alpha1.NodeLatency{
		"a": {AverageMicroseconds: 0, MeasuredPeers: 1},
		"b": {AverageMicroseconds: 2000, MeasuredPeers: 1},
	})
	cms := core.CoreV1().ConfigMaps(ns)
	cm = cm.DeepCopy()
	cm.Data["netperf.p90.latency.milliseconds.origin.a.destination.b"] = "7"
	if _, err := cms.Update(ctx, cm, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	check("measurements updated", map[string]v1alpha1.NodeLatency{
		"a": {AverageMicroseconds: 7000, MeasuredPeers: 1},
		"b": {AverageMicroseconds: 2000, MeasuredPeers: 1},
	})
	nodes := core.CoreV1().Nodes()
	if _, err := nodes.Create(ctx, latencyNode("c"), metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	check("unlabeled node added", map[string]v1alpha1.NodeLatency{
		"a": {AverageMicroseconds: 5500, MeasuredPeers: 2},
		"b": {AverageMicroseconds: 2000, MeasuredPeers: 1},
		"c": {AverageMicroseconds: 0, MeasuredPeers: 1},
	})
	if err := nodes.Delete(ctx, "b", metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	remaining := map[string]v1alpha1.NodeLatency{
		"a": {AverageMicroseconds: 4000, MeasuredPeers: 1},
		"c": {AverageMicroseconds: 0, MeasuredPeers: 1},
	}
	check("removed source and destination", remaining)
	if err := cms.Delete(ctx, cm.Name, metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	check("ConfigMap deleted", nil)
	if _, err := cms.Create(ctx, cm, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	check("ConfigMap recreated", remaining)
	cm = cm.DeepCopy()
	cm.Data = nil
	if _, err := cms.Update(ctx, cm, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	check("no remaining measurements", nil)
}

// ===== END M2 =====
