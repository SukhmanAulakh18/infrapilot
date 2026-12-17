# Packaging and hosting

InfraPilot ships as two signed container images (the API and the reconciler) and runs on a laptop,
a single server or a Kubernetes cluster. The same images and the same settings are used in all three.

| Where | Use it for | How |
|---|---|---|
| Docker Compose | Trying it, a demo, one small server | [below](#docker-compose) |
| Kubernetes | A team or company, several replicas | [below](#kubernetes) |
| A cloud | The same Kubernetes files on a managed cluster | [below](#a-cloud-later) |

## The package

Every release publishes two images to GitHub's container registry, signed and attested (see
[RELEASING.md](RELEASING.md)). Run them by digest, not by tag, so you know which build you have.

| Image | What it is |
|---|---|
| `ghcr.io/sukhmanaulakh18/infrapilot` | The API, the console and the audit checker |
| `ghcr.io/sukhmanaulakh18/infrapilot` with tag prefix `reconciler-` | The applier that makes approved changes |

Both are small distroless images that run as a non-root user with a read-only filesystem.

**Architecture:** from v0.3.14 each image is one multi-architecture manifest (`linux/amd64` and `linux/arm64`), so
Apple Silicon and ARM servers (for example AWS Graviton) pull the native build. The pinned digest is the manifest list.
Releases before v0.3.14 are amd64 only. The arm64 image is cross-compiled and was checked to start on a real arm64
Kubernetes node (see below).

## Docker Compose

Needs Docker with Compose, and Go (only to sign sign-in tokens). Tested on an Apple Silicon Mac: the
registered Redis namespace appeared in the Redis container (a record; a password user is created only when a person asks for one, see [APPLIED.md](APPLIED.md)).

Port 8080 busy? `PORT=8085 deploy/compose/init.sh`.

```bash
deploy/compose/init.sh
```

It generates random database and Redis passwords and a signing key pair, starts Postgres, Redis, the
API and the reconciler, creates two demo teams and prints a token for each of four people. Then open
http://127.0.0.1:8080/console/ and paste a token.

- **Secrets:** they live in `deploy/compose/.env` and `.keys.env`, both git-ignored and readable only by you.
  The private signing key is never given to a container; the API holds only the public half.
- **Data:** Postgres and Redis use Docker volumes, so a restart keeps your requests. Stop with
  `docker compose -f deploy/compose/compose.yaml --env-file deploy/compose/.env down`; add `-v` to wipe everything.
- **Who can reach it:** the API is bound to `127.0.0.1` only. To let other machines on your network in, run
  `BIND=0.0.0.0 deploy/compose/init.sh` on a fresh setup, or edit `BIND` in `.env`. Tokens and the console
  travel in clear text over plain HTTP, so put HTTPS in front first (a reverse proxy such as Caddy or nginx).
- **What the reconciler can apply:** Redis namespaces, registered in the Redis in this Compose file (a record, not credentials; see [APPLIED.md](APPLIED.md)). Kafka and
  Elasticsearch need `KAFKA_BROKERS` and `ES_URL` on the reconciler; without them those requests are
  marked `apply_failed` (nothing is created, no quota is held) and the audit log says so; fix the setting and submit again.
- **Real Kafka and Elasticsearch on one machine:** `BACKENDS=1 deploy/compose/init.sh` also starts one Kafka broker and one
  Elasticsearch node (pinned images, reachable only inside the Compose network), points the reconciler at them and creates an
  Elasticsearch lifecycle policy named `demo`. Then an approved topic or index request becomes a real topic or index template:
  `scripts/walkthrough.sh` step 11 checks it on the broker and in Elasticsearch. Single nodes cannot hold production's
  replication factor 3, so use dev there. Needs about 1 GB of memory more. `BACKENDS=0` turns it off again.
- **Monitoring:** `MONITORING=1 deploy/compose/init.sh` also starts Prometheus, Alertmanager and Grafana
  (images pinned by digest, bound like the API). Grafana is at http://127.0.0.1:3030 (user `admin`, the password
  is `GRAFANA_PASSWORD` in `.env`) with the InfraPilot dashboard already loaded; Prometheus is on 9095 and
  Alertmanager on 9096 (`PROMETHEUS_PORT`, `ALERTMANAGER_PORT`, `GRAFANA_PORT` change them). Prometheus scrapes the
  API and the reconciler and loads all 16 rules from `deploy/prometheus/alerts.yml`. Prometheus and Alertmanager have no login of their own, so with `BIND=0.0.0.0` put
  them behind a reverse proxy that does (Grafana has no default password: Compose refuses to start it without `GRAFANA_PASSWORD`). Alertmanager only logs by
  default: put Slack, PagerDuty or email in `deploy/observability/alertmanager.yml`. Checked here: both targets up,
  the rules healthy, the dashboard and data source provisioned.
- **Limits:** `deploy/compose/limits.json` holds illustrative numbers. Replace them with measurements of your
  own clusters ([LIMITS.md](LIMITS.md)).

## Kubernetes

The manifests in `deploy/k8s` are the production shape: restricted Pod Security, read-only filesystem,
network policies, a disruption budget, probes and digest-pinned images. Tests enforce all of that.

Try them on your own computer with kind:

```bash
kind create cluster --name infrapilot
kubectl apply -f deploy/k8s/namespace.yaml
# Create the secrets the Deployments expect (database URL, Redis password, public key), then:
kubectl apply -k deploy/k8s
kubectl -n infrapilot port-forward svc/infrapilot 8080:80
```

**Monitoring in Kubernetes.** With the Prometheus Operator installed (for example kube-prometheus-stack in a
`monitoring` namespace, which the network policies already allow):

```bash
kubectl apply -k deploy/k8s/observability
```

This adds a PodMonitor for the API and the reconciler, a PrometheusRule with the same 16 rules the Compose profile
uses, and a ConfigMap labelled `grafana_dashboard=1` that Grafana's dashboard sidecar picks up. Tests keep these
copies identical to `deploy/prometheus/alerts.yml` and `grafana-dashboard.json`. If your Prometheus selects monitors
by a label other than `release: prometheus`, change it in the two files. See [OPERATIONS.md](OPERATIONS.md) for what each alert means.

Read the comments at the top of each manifest for the secret names and keys. You supply Postgres and
Redis (a managed service, or an operator such as CloudNativePG). Create the teams in Postgres the way
`deploy/compose/init.sh` does (`INSERT INTO tenants(id, tier) ...`, or the `infrapilot-tenant` tool); until a team exists every request for it answers 404.

**What a real cluster run showed (v0.3.25, the signed release images).** Checked on a throwaway kind cluster
(Kubernetes 1.37, one node, Apple Silicon), with a Postgres and a Redis Deployment in a `data` namespace:

- `kubectl apply -k deploy/k8s` was accepted under the restricted Pod Security profile; both Deployments
  (two API pods, two reconcilers) became ready, and the readiness probes passed once the processes were up.
- `scripts/walkthrough.sh` with `KUBE_CONTEXT=kind-... BASE=...` (through a port-forward) went from a forged token
  (401) and a policy denial, through tenant isolation, nobody approving their own request, approval, and the Redis
  record appearing in the cluster's Redis, to the two-human prod rule and a verified audit chain.
- **Leader election and fencing:** one reconciler became leader with fencing token 1. Deleting that pod made the
  other become leader with token 2 within about 45 seconds.
- **Network policies:** a pod in another namespace could not reach the API. With every policy deleted (the control) it
  could, and with the policies reapplied it could not again. kind's default network plugin enforced them.

What was **not** checked: Kafka and Elasticsearch in the cluster (those requests would end as `apply_failed`, since
the reconciler's endpoints point at services that were not installed), a running Prometheus Operator, ingress, a
multi-node cluster, load, and any cloud. The test used the release images' arm64 content re-tagged
(`infrapilot-local/...`) and loaded into the node, because the manifests pin digests of the multi-arch index, which
`kind load` cannot import; so the pinned digests themselves were not exercised on a cluster.

## A cloud, later

The Kubernetes files work on any managed cluster (GKE, EKS, AKS). What changes in the cloud:

1. **Managed Postgres and Redis** instead of containers. Point `DATABASE_URL` and `REDIS_ADDR` at them.
2. **HTTPS and a name:** an Ingress or gateway with a certificate (for example cert-manager).
3. **Real identity:** tokens from your company's login system, published as a key set the API reads
   (`INFRAPILOT_JWKS`), instead of the development token tool. See the configuration table in the README.
4. **Backups** of Postgres: the audit log lives there.
5. **Readiness checks:** the API's readiness probe currently cannot fail when the database is down (an open
   audit finding); fix that before relying on rolling deploys.
