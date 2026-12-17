# networktopology-controller
This repository contains an implementation for the NetworkTopology Controller (https://github.com/kubernetes-sigs/scheduler-plugins/tree/master/kep/260-network-aware-scheduling)

## Documentation

- [Average outgoing latency per node](docs/node-average-latency.md) explains how the controller updates `status.nodeAverageLatency` and how to verify the results with Go tests and a four-node KWOK example.
