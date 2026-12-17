/*
Copyright 2026 The Kubernetes Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package controller

import (
	"math"
	"sort"
	"strconv"
	"strings"

	v1alpha1 "github.com/diktyo-io/networktopology-api/pkg/apis/networktopology/v1alpha1"
	v1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/util/runtime"
	"k8s.io/client-go/tools/cache"
	"k8s.io/klog/v2"

	"networktopology-controller/util"
)

// ===== BEGIN M2 =====

// enqueueMeasurementNTs enqueues NetworkTopologies that reference this ConfigMap in the same namespace.
// A delete notification may carry only a tombstone with the namespace and name.
func (ctrl *NetworkTopologyController) enqueueMeasurementNTs(event string, obj interface{}) {
	key, err := cache.DeletionHandlingMetaNamespaceKeyFunc(obj)
	if err != nil {
		runtime.HandleError(err)
		return
	}
	ns, name, err := cache.SplitMetaNamespaceKey(key)
	if err != nil {
		runtime.HandleError(err)
		return
	}
	nts, err := ctrl.ntLister.NetworkTopologies(ns).List(labels.Everything())
	if err != nil {
		runtime.HandleError(err)
		return
	}
	// The event version identifies the trigger. The worker reads the latest version after queued updates coalesce.
	cmRV := ""
	if cm, ok := obj.(*v1.ConfigMap); ok {
		cmRV = cm.ResourceVersion
	}
	for _, nt := range nts {
		if nt.Spec.ConfigmapName == name {
			klog.InfoS("nodeAverageLatency event", "networkTopology", klog.KObj(nt),
				"event", event, "configMap", name, "eventRV", cmRV)
			ctrl.ntAdded(nt)
		}
	}
}

// measurementMilliseconds parses a directed P90 sample in milliseconds.
// Accept zero and reject missing, negative, nonfinite, or overflowing values.
func measurementMilliseconds(raw string) (float64, bool) {
	if raw == "" {
		return 0, false
	}
	ms, err := strconv.ParseFloat(strings.TrimSpace(raw), 64)
	return ms, err == nil && ms >= 0 && ms*1000 < float64(math.MaxInt64)
}

// nodeAverageLatency computes the mean outgoing P90 latency for each source node.
// Return both the status entries and the unrounded sums so logging needs no second pass.
func nodeAverageLatency(nodes []*v1.Node, data map[string]string) (map[string]v1alpha1.NodeLatency, map[string]float64) {
	if len(nodes) < 2 || len(data) == 0 {
		return nil, nil
	}
	names := make([]string, 0, len(nodes))
	for _, node := range nodes {
		names = append(names, node.Name)
	}
	// Sort node names to keep floating-point addition deterministic across cache reads.
	sort.Strings(names)
	var result map[string]v1alpha1.NodeLatency
	var sums map[string]float64
	for _, src := range names {
		var sum float64
		var count int64
		// Count each peer once. Skip the source and use only direct, outgoing measurements.
		for _, dst := range names {
			if src == dst {
				continue
			}
			ms, ok := measurementMilliseconds(data[util.GetConfigmapCostQuery(src, dst)])
			if !ok {
				continue
			}
			// Accumulate microseconds and count every valid peer, including those with zero latency.
			sum += ms * 1000
			count++
		}
		// Omit sources without valid samples so missing data cannot be mistaken for zero cost.
		if count == 0 {
			continue
		}
		// Round only the final mean. For example, 0, 2 and 3 ms average to 1667 microseconds.
		mean := math.Round(sum / float64(count))
		if mean >= float64(math.MaxInt64) {
			continue
		}
		if result == nil {
			result = make(map[string]v1alpha1.NodeLatency)
			sums = make(map[string]float64)
		}
		sums[src] = sum
		result[src] = v1alpha1.NodeLatency{
			AverageMicroseconds: int64(mean),
			MeasuredPeers:       count,
		}
	}
	return result, sums
}

// logLatencyCalculation reports changed averages, peer counts and removals in node name order.
// Log persistence separately after the API server returns the updated object.
func logLatencyCalculation(old, next *v1alpha1.NetworkTopology, cmRV string, sums map[string]float64) int {
	before, after := old.Status.NodeAverageLatency, next.Status.NodeAverageLatency
	var changed []string
	for node, value := range after {
		if prev, ok := before[node]; !ok || prev != value {
			changed = append(changed, node)
		}
	}
	for node := range before {
		if _, ok := after[node]; !ok {
			changed = append(changed, node)
		}
	}
	sort.Strings(changed)
	for _, node := range changed {
		prev, had := before[node]
		value, has := after[node]
		action := "update"
		var oldUS, newUS interface{} = prev.AverageMicroseconds, value.AverageMicroseconds
		if !had {
			action, oldUS = "add", "missing"
		}
		if !has {
			action, newUS = "remove", "missing"
		}
		klog.InfoS("nodeAverageLatency calculated", "networkTopology", klog.KObj(next),
			"configMap", next.Spec.ConfigmapName, "configMapRV", cmRV, "previousRV", old.ResourceVersion,
			"node", node, "action", action, "oldAverageMicroseconds", oldUS, "oldMeasuredPeers", prev.MeasuredPeers,
			"sumMicroseconds", sums[node], "measuredPeers", value.MeasuredPeers, "averageMicroseconds", newUS)
	}
	return len(changed)
}

// ===== END M2 =====
