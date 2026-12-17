# Load and scaling: what was measured

`cmd/infrapilot-load` is a small load tool (standard library only). Workers send requests back to back for a fixed time and the
summary prints throughput, latency percentiles and every status code. The API limits each person to 10 requests a second
(burst 20, shared by all API replicas through Redis), so the tool spreads calls over many tokens: one token is one person.
A 429 is counted and shown, never hidden.

These are single-machine numbers from one laptop run each. They show the shape (what scales, what does not, where it
bends), not what a cloud cluster will do. Run them again on the machine you care about.

## Re-run it

```bash
set -a; . deploy/compose/.keys.env; set +a
go build -o /tmp/tokgen ./cmd/infrapilot-token && go build -o /tmp/load ./cmd/infrapilot-load
for i in $(seq 1 5000); do { /tmp/tokgen -sub "load-$i" -roles tenant-developer -tenant acme -ttl 2h 2>/dev/null; echo; } >> /tmp/tokens.txt; done
/tmp/load -base http://127.0.0.1:8085 -tokens /tmp/tokens.txt -mode me -workers 32 -duration 20s
```

Modes: `me`, `quota`, `requests` (reads), `plan` (the dry run: policy, quota, capacity and cost), `submit` (stores a real request
every call: use a throwaway install only). The Kubernetes runs generated load from a pod in the `ingress-nginx` namespace (the one
the network policy lets in) through the Service, with the tool and tokens copied in by `kubectl cp`.

## Docker Compose, one API replica

Load from the host, 32 workers, 15 s, 1,000 tokens, with Kafka, Elasticsearch, Prometheus and Grafana running on the same Docker VM
(10 CPUs, 12 GB). No errors, no 429s.

| Mode | Throughput | p50 | p95 | p99 |
|---|---|---|---|---|
| `me` | 9,171/s | 2.7 ms | 7.5 ms | 13.5 ms |
| `quota` | 3,032/s | 8.1 ms | 25.6 ms | 45.1 ms |
| `requests` | 1,638/s | 13.6 ms | 38.1 ms | 66.8 ms |
| `plan` | 1,477/s | 18.9 ms | 38.1 ms | 61.5 ms |

## Kubernetes (kind, one node), API replicas 1, 2, 4

32 workers, 20 s, 5,000 tokens, load from inside the cluster. Each API pod is limited to 0.5 CPU by the manifest. The node's 10 CPUs
are shared with Postgres, Redis, the reconcilers and the load tool itself. No errors and no 429s in any row below.

| API replicas | `me` (read) | `plan` (dry run) |
|---|---|---|
| 1 | 2,916/s, p95 49 ms | 838/s, p95 85 ms |
| 2 | 9,228/s, p95 22 ms | 1,195/s, p95 63 ms |
| 4 | 9,512/s, p95 13 ms | 1,323/s, p95 57 ms |

What it shows, and what it does not:

- Going from 1 to 2 replicas more than tripled read throughput, because one 0.5 CPU pod was the limit. Going from 2 to 4 added
  almost nothing in throughput (latency still fell), because the one node was out of spare CPU. That is a limit of this test
  machine, not proof about a real cluster. A first, noisier run with 1,000 tokens measured 5,672/s at one replica, so treat any
  single number as plus or minus a factor of two.
- Dry runs are write-bound, not CPU-bound: `plan` flattens near 1,200 to 1,300 per second whatever the replica count, and the audit
  log is a single ordered chain: every plan is audited (the cluster's `audit` table held 159,990 `plan` rows after these runs), and
  appends are serialized by one Postgres advisory lock (`pg_advisory_xact_lock(7001)` in `internal/service/pgstore.go`). That lock is the
  likely limit; it was not isolated here.
- **Writes:** `submit` at 4 replicas, 32 workers, 20 s: 2,269 requests created, 110/s, p50 225 ms, p95 660 ms, all `201`. Afterward
  Postgres held exactly 2,269 new pending requests (no losses, no duplicates) and `GET /v1/audit/verify` returned
  `ok: true` for the 162,287-entry chain.
- **Audit growth:** every plan and submit writes audit rows, so a person calling the dry run at their limit of 10 a second adds
  about 860,000 rows a day. Plan capacity and retention for the audit table before real traffic.
- The reconciler was not part of the load: it applies approved requests, one leader at a time, every 15 s. Its throughput under a
  large backlog is not measured.

## Not measured

A real cloud, more than one node, network latency between the load and the API, a managed Postgres or Redis, TLS, and long runs
(only 15 to 20 seconds each, so no memory growth or garbage-collection behaviour over hours).

## Kubernetes autoscaling (kind, one node)

`deploy/k8s/hpa.yaml` scales the API between 2 and 6 pods on CPU (target 60% of the 100m request; at most two new pods every 15 s; scale-down waits
five minutes). It needs a metrics source: `deploy/metrics-server` (v0.8.0, pinned by digest) adds one to a cluster that lacks it, with `--kubelet-insecure-tls`
because kind's kubelet certificates are self-signed. Remove that flag wherever the certificates are proper.

Run: API at 2 pods, 48 workers, 150 s, 3,000 tokens, `plan` mode (the dry run: policy, quota, capacity, cost), load from a pod inside the cluster.

| What | Result |
|---|---|
| Pods over time | 2 at the start, 4 after about 30 s, 6 after about 45 s (the ceiling), and still 6 when the run ended |
| Requests | 308,606, all `200`; no errors, no 429s |
| Throughput | 2,057/s |
| Latency | p50 21.6 ms, p95 35.9 ms, p99 53.5 ms, max 143 ms |

An earlier run of the same shape saw average CPU reach 371% of the request while two pods were up, then settle near 140% at six, so six pods at 0.5 CPU each was
the limit of what this node gave the API under that load, not headroom. Scale-down after the load stopped was **not** watched to completion. This is one
laptop-sized node shared with Postgres, Redis, both reconcilers and the load tool, so read it for the shape (it reacts in seconds and does not drop requests), not as a capacity figure.
