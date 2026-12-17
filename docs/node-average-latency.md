# Average outgoing latency per node

The NetworkTopology controller computes each node's mean outgoing latency and writes it to `status.nodeAverageLatency`. A scheduler can read the stored values when it needs to rank nodes before any matching dependency Pod has been assigned.

The installed [NetworkTopology CRD](https://github.com/diktyo-io/networktopology-api/blob/v1.0.7-alpha/manifests/crd.yaml#L233) must declare this optional field. Apply the CRD from `networktopology-api` v1.0.7-alpha or later before upgrading the controller.

## How the controller updates status

1. **Watch the measurements.** The controller [queues a refresh](../pkg/controller/node_latency.go#L39) when the ConfigMap named by `spec.configmapName` in the same namespace is created, deleted or updated with new data. It also refreshes the means when nodes join or leave the cluster.
2. **Calculate each mean.** For each source node, [`nodeAverageLatency`](../pkg/controller/node_latency.go#L81) averages the outgoing P90 latency measurements to other nodes in the cluster. It skips the source itself, missing readings and invalid values. A measured zero counts as a valid reading.
3. **Update the status.** The [controller](../pkg/controller/networktopology.go#L710) records the results by source node name. It removes a node's entry if that node has no valid outgoing readings. If the ConfigMap disappears, it clears the latency entries and retains the node count.

| Field | Meaning |
| --- | --- |
| `averageMicroseconds` | Arithmetic mean of valid outgoing measurements, rounded once to the nearest microsecond. |
| `measuredPeers` | Number of distinct destination nodes that contributed a valid reading. |

The controller logs `nodeAverageLatency calculated` when an entry changes. It logs [`nodeAverageLatency confirmed`](../pkg/controller/networktopology.go#L892) only after the API server returns the expected latency map. If the log says `nodeAverageLatency unconfirmed`, check that the installed CRD includes the new status field.

## Local controller tests

The tests use fake Kubernetes clients and run without a cluster. Go downloads [`networktopology-api` v1.0.7-alpha](../go.mod#L7) as a module. Run the following command from the controller repository root.

```sh
go test -mod=readonly -count=1 -v ./pkg/controller
```

| Test function | What it verifies |
| --- | --- |
| [`TestNodeAverageLatency`](../pkg/controller/node_latency_test.go#L27) | Checks how the controller calculates outgoing averages and counts peers, including how it handles zero, missing and invalid readings. |
| [`TestLatencyLogChanges`](../pkg/controller/node_latency_test.go#L64) | Checks that the logging code detects added and removed entries and changes in peer counts while ignoring unchanged entries. |
| [`TestNodeLatencyReconciliation`](../pkg/controller/node_latency_test.go#L82) | Checks how the controller updates status when nodes join or leave and when the ConfigMap is updated, deleted or recreated. |
| [`TestNetworkTopologyController_Run`](../pkg/controller/networktopology_test.go#L23) | Checks the node count and the number of latency entries, then verifies one node's outgoing average and peer count. |

Look for `--- PASS` beside each function and a final `ok` for `networktopology-controller/pkg/controller`. If a test fails, the message above `--- FAIL` identifies the failed check.

## KWOK validation

We ran the controller against a four-node KWOK cluster with simulated P90 measurements. We changed only the input ConfigMap, then checked the NetworkTopology status returned by the Kubernetes API. The three cases below show how to verify the results by hand.

### Test setup

The `nt-demo` NetworkTopology referenced the `netperf-demo` ConfigMap through `spec.configmapName`. Both resources were in the `diktyo-nt-test` namespace. We used this command to inspect the status after each change.

```sh
kubectl -n diktyo-nt-test get networktopology nt-demo -o yaml
```

N1 through N4 represent `widenet-node-01` through `widenet-node-04`. The ConfigMap contained 12 directed measurements. Each row represents one source node. The diagonal is excluded.

| Source | To N1 (ms) | To N2 (ms) | To N3 (ms) | To N4 (ms) | Expected mean | Observed mean |
| --- | ---: | ---: | ---: | ---: | ---: | ---: |
| N1 | — | 1 | 2 | 3 | 2 ms | 2,000 µs |
| N2 | 4 | — | 5 | 6 | 5 ms | 5,000 µs |
| N3 | 7 | 8 | — | 9 | 8 ms | 8,000 µs |
| N4 | 10 | 11 | 12 | — | 11 ms | 11,000 µs |

For example, N1's mean is `(1 + 2 + 3) / 3 = 2 ms`. The reverse measurement from N2 to N1 is 4 ms and contributes only to N2's mean. All four entries reported `measuredPeers: 3`.

### Test 1. Change one directed measurement

We changed N1 → N2 from 1 ms to 13 ms, leaving the other 11 readings unchanged. The following excerpt shows the updated key in `netperf-demo`.

```yaml
data:
  netperf.p90.latency.milliseconds.origin.widenet-node-01.destination.widenet-node-02: "13"
```

**Only N1 changed.** Its new mean was `(13 + 2 + 3) / 3 = 6 ms`, or 6,000 µs. N2 stayed at 5,000 µs because its outgoing readings did not change.

The controller logged the calculation and the confirmed write. The excerpts below show the relevant fields.

```text
"nodeAverageLatency calculated" node="widenet-node-01" oldAverageMicroseconds=2000
    sumMicroseconds=18000 measuredPeers=3 averageMicroseconds=6000
"nodeAverageLatency confirmed" resourceVersion="3120395" changedNodes=1 measuredNodes=4
```

The Kubernetes API watch reported the same NetworkTopology version, `3120395`. Its status shows that exactly one average changed.

```yaml
metadata:
  resourceVersion: "3120395"
status:
  nodeCount: 4
  nodeAverageLatency:
    widenet-node-01: {averageMicroseconds: 6000, measuredPeers: 3}
    widenet-node-02: {averageMicroseconds: 5000, measuredPeers: 3}
    widenet-node-03: {averageMicroseconds: 8000, measuredPeers: 3}
    widenet-node-04: {averageMicroseconds: 11000, measuredPeers: 3}
```

### Test 2. Remove a reading, then set it to zero

We removed the N1 → N2 key, then added it back with the value `"0"`. The other two outgoing readings from N1 stayed at 2 and 3 ms. Both cases have the same sum of 5,000 µs. The difference is how many peers contribute.

| N1 → N2 | Expected mean (µs) | Observed mean (µs) | `measuredPeers` |
| --- | --- | ---: | ---: |
| Key missing | (2,000 + 3,000) / 2 = 2,500 | 2,500 | 2 |
| Measured zero | (0 + 2,000 + 3,000) / 3 ≈ 1,667 | 1,667 | 3 |

The denominator dropped to two only when the reading was missing. Restoring the original 1 ms reading returned N1 to 2,000 µs. N2, N3 and N4 retained their baseline values throughout.

### Test 3. Delete and recreate the ConfigMap

In a separate run with the same matrix, we deleted the entire ConfigMap while keeping all four nodes. We expected the controller to clear stale measurements and rebuild the averages when the data returned.

| ConfigMap state | Observed `status.nodeCount` | Entries in `status.nodeAverageLatency` | Observed means for N1 through N4 (µs) |
| --- | ---: | ---: | --- |
| Before deletion | 4 | 4 | 2,000 / 5,000 / 8,000 / 11,000 |
| Deleted | 4 | 0 | No entries |
| Recreated | 4 | 4 | 2,000 / 5,000 / 8,000 / 11,000 |

The node count stayed at four even when no measurements were available. Each restored entry again reported three measured peers.
