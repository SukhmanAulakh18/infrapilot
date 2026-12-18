# InfraPilot

[![CI](https://github.com/SukhmanAulakh18/infrapilot/actions/workflows/ci.yml/badge.svg)](https://github.com/SukhmanAulakh18/infrapilot/actions/workflows/ci.yml)
[![Kubernetes](https://github.com/SukhmanAulakh18/infrapilot/actions/workflows/kubernetes.yml/badge.svg)](https://github.com/SukhmanAulakh18/infrapilot/actions/workflows/kubernetes.yml)
![Go](https://img.shields.io/badge/go-1.27-00ADD8?logo=go&logoColor=white)
![License: MIT](https://img.shields.io/badge/license-MIT-green.svg)
[![Project page](https://img.shields.io/badge/project%20page-live-2f5d8a)](https://sukhmanaulakh18.github.io/infrapilot/)
[![Test it in the sandbox](https://img.shields.io/badge/test%20it-live%20sandbox-2f8f4e)](https://infrapilot-sandbox.onrender.com/console/)
[![Deploy the sandbox to Render](https://render.com/images/deploy-to-render-button.svg)](https://render.com/deploy?repo=https://github.com/SukhmanAulakh18/infrapilot)

### Give every team the keys to shared infrastructure. Keep the lock.

**Self-service Kafka, Elasticsearch, Redis and Kubernetes where an AI agent can propose a change, and only a person can approve it.**

> **Ask in an API** · **checked by code, not by memory** · **approved by people** · **applied by one fenced leader** · **remembered in a chain of hashes**
>
> No ticket queue. No shared admin credential. No agent that can approve its own work.

<p align="center"><a href="docs/assets/console-request.png"><img src="docs/assets/console-request.png" alt="The InfraPilot console: a production Kafka topic with two human approvals, its journey and its history" width="900"></a></p>

<p align="center"><img src="docs/assets/replay.svg" alt="An animated replay of one request: refused with a fix, checked, approved by two people while an agent is refused, applied by one leader, a hand edit reported as drift, and every step in a hash chain" width="900"></p>

## Test it yourself in the sandbox

> **Temporarily down:** the hosted sandbox runs on Render's free tier, and Render has an open incident where free services are not spinning up ([status](https://status.render.com/)). The sandbox has nothing wrong with it and will answer again when Render recovers. To run the same demo yourself, see [Quick start](#quick-start).

No account, no token and no key. The sandbox is a live copy with made-up people and made-up requests.

**[Open the sandbox](https://infrapilot-sandbox.onrender.com/console/)**, then click one of the six people on the sign-in page. Dana is marked "Start here". You can switch person at any time from the top bar.

> The sandbox sleeps when nobody uses it, so the first load can take about a minute. Nothing in it is real, and it resets itself when it restarts.

<p align="center"><img src="docs/assets/live-sandbox.gif" alt="A full-resolution recording of the live sandbox: choosing Dana on the sign-in page, opening a production Redis request that needs two approvals, approving it as Pat and then as Paul, and watching it move to Approved" width="900"></p>

The recording above is that exact path. To do it yourself:

| Step | Click | What you should see |
|---|---|---|
| 1 | **Dana** (developer, team acme) | Her team's requests, her quota, and the journey every request takes. |
| 2 | Open **acme:cache** (a production request) | It needs **two** human approvals. Dana asked for it, so she cannot approve it. |
| 3 | Switch person to **Pat**, open it, press **Approve**, then **Confirm: approve** | One of two approvals. The request stays pending. |
| 4 | Switch to **Paul** and approve the same request | Two different people: it moves to **Approved** and goes to the reconciler. |
| 5 | Switch to **Ada** (auditor), open **Audit**, press **Verify chain** | Your own approvals are in the log, and the chain reports intact. |
| 6 | Switch to **Gia** (a different team) | An empty list. She cannot see team acme's requests. |

### Where AI helps, and where it does not

The use case is faster asking with people still deciding. AI sits at the edges, and plain code sits in the middle.

| AI does | AI never does | Code decides |
|---|---|---|
| Turns plain words into a draft request. Lets an agent propose through the API or MCP, as a named agent in the audit log. Summarises what an approver needs and orders what to fix first when something drifts. | Approves a request, submits for you, applies or retires anything. | Naming and size rules, quota and capacity, who may approve (never the requester, two different people in production), what the reconciler applies, and the audit chain. |

The agent interface works without any model key. The drafting and summaries need one.

### The AI assistant

The console also has an **Assistant**: describe what you need in plain words ("a Redis cache for the orders team, dev, 2 GB") and it drafts a request, which the platform then checks against policy. It can propose and explain, but it **cannot submit or approve anything**; you review the draft on the New request page and submit it yourself. It can also order what to fix first when something has drifted, and write a plain-words summary beside the facts an approver reads.

In the hosted sandbox the assistant is on only when its owner has added a model key, and it is capped at 150 model calls a day, so if it says it is off, the daily budget or the key is the reason. It is always off in `scripts/sandbox.sh`, which runs with a clean environment. To use it locally, give the local Compose stack your own `ASSISTANT_API_KEY`. The key is read by the API only and never stored or logged. Setup, the safety rules and what it can and cannot do are in [docs/ASSISTANT.md](docs/ASSISTANT.md).

Two approvals from the same person do not count twice, and an AI agent can never approve. Those rules are tested in the real stack: run `scripts/walkthrough.sh` for a terminal version of the same story, with a forged token refused, an agent refused, two people for production, Kafka and Elasticsearch created for real, and the audit chain verified. Its latest output is on the [project page](https://sukhmanaulakh18.github.io/infrapilot/#watch).

## See the system run

**[Open the animated walkthrough](https://sukhmanaulakh18.github.io/infrapilot/built.html)**: the whole system, the layers, one request traced hop by hop and an agent refused, with light and dark themes. Or read it as three pictures: the parts, one request traced hop by hop, and the threats with the control and the test for each.

<p align="center"><a href="https://sukhmanaulakh18.github.io/infrapilot/built.html"><img src="docs/assets/built-system.png" alt="The animated walkthrough, first scene: callers, the control plane, the reconciler behind a trust boundary, and Kafka, Elasticsearch, Redis and Kubernetes, with the step list beside it" width="900"></a></p>

### The system

<p align="center"><img src="docs/assets/architecture.svg" alt="Architecture: callers reach an API that decides and records in Postgres; one fenced reconciler, the only part holding platform credentials, applies approved work to Kafka, Elasticsearch, Redis and Kubernetes" width="900"></p>

### One request, traced

<p align="center"><img src="docs/assets/request-trace.svg" alt="Ten numbered steps: plan, check, submit, record, approve, count, pick up, apply, remember and watch for drift, across the developer, API, Postgres, approvers, reconciler and platform" width="900"></p>

### Security: threat, control, proof

<p align="center"><img src="docs/assets/security.svg" alt="Eight threats, the control in the code that stops each and the test that proves it" width="900"></p>

The full model, including what is not defended, is in [SECURITY.md](SECURITY.md). The same flow as text that GitHub renders is under [How it works](#how-it-works) and [Architecture](#architecture).

## At a glance

| If you are... | Read this | The short version |
|---|---|---|
| **Deciding whether it is worth it** | [The problem](#the-problem-and-the-answer) | Teams get a topic, an index, a cache namespace or a Kubernetes namespace in minutes instead of days, and the platform team still decides what is allowed. Every step is recorded. |
| **Reviewing the design** | [How it works](#how-it-works) and [Guarantees](#what-it-guarantees-and-how-that-is-checked) | A fenced, leader-elected reconciler applies only what people approved. Each safety rule names the test or script that proves it. |
| **On call for it** | [Observability](#observability-and-monitoring) and [docs/RUNBOOK.md](docs/RUNBOOK.md) | Every alert links to a runbook section. Failure injection results are in [docs/CHAOS.md](docs/CHAOS.md). |
| **Just want to see it** | [Quick start](#quick-start) | `scripts/sandbox.sh` opens a console with made-up people you can switch between. No token, no account. |

| Platform | What a request becomes | Proven against |
|---|---|---|
| **Kafka** | A topic with approved partitions, replication, retention | A real broker (CI and the Compose stack) |
| **Elasticsearch** | An index template | A real node (CI and the Compose stack) |
| **Redis** | A namespace, and on request a password limited to its prefix | A real Redis |
| **Kubernetes** | A namespace with CPU, memory and pod quotas, safe defaults, network policies and a team role | A real kind cluster, including the admission policy |

What "applied" means for each, and what it does not do, is in [docs/APPLIED.md](docs/APPLIED.md).

> **Status: a working control plane, verified end to end on a laptop and in CI, not yet run in production.**
> The governance core is heavily tested. Backends are exercised against real services, and Kubernetes against a real test
> cluster. Read [Verification status](#verification-status) before quoting any capability.

**Jump to:** [test it](#test-it-yourself-in-the-sandbox) · [see it run](#see-the-system-run) · [monitoring](#observability-and-monitoring) · [for the company](#for-the-company) · [for engineers](#for-engineers) · [the problem](#the-problem-and-the-answer) · [how it works](#how-it-works) · [observability](#observability-and-monitoring) · [guarantees](#what-it-guarantees-and-how-that-is-checked) · [quick start](#quick-start) · [API](#api) · [architecture](#architecture) · [quality](#quality-and-evidence) · [status](#verification-status) · [roadmap](#roadmap)

## For the company

**What you get**

| Outcome | How |
|---|---|
| **Teams move without waiting** | A request is checked in seconds with a concrete fix for every denial. Dev needs one approval, production two. After that it is applied with no further ticket. |
| **Fewer shared-cluster incidents** | Naming, size, quota and cluster room are enforced before anything is created, and one team cannot exhaust another's share. |
| **Audit evidence you can hand over** | Every request, approval, denial and automated action is in one log where an edited, deleted or reordered entry is detected. Two different people approved each production change. |
| **A safe way to adopt AI agents** | Agents get tools to look up, plan and propose. They have no tool to approve or apply, and their tokens are checked again before every call. |
| **Cost visibility** | Each request shows its estimated monthly cost, and each team sees its quota use before it is full. |
| **Little to run** | One Go binary for the API, one for the reconciler, Postgres and Redis. No new cluster to operate. |

**What to measure once it is in use** (InfraPilot reports the raw numbers; this README does not claim any, because they depend on your organisation):
time from request to a live resource, the share of requests refused with a fix versus approved first time, how long requests wait for approval, drift events per week, and whether the audit chain verifies.

**What it is not.** It supports separation of duties and a tamper-evident change record. It is not a compliance certification, it does not replace your identity provider (it plugs into one: [docs/AUTH.md](docs/AUTH.md)),
and it has not yet run in a production cluster ([status](#verification-status)).

## For engineers

The parts worth arguing with, and where each trade-off is written down.

| Decision | Chosen | Rejected, and why | Cost accepted |
|---|---|---|---|
| **Who may write to a platform** | One leader-elected reconciler, with a Redis fencing token the backends check | A lock alone: a paused process can still write after its lease ends | Fencing is checked just before a write, not inside it, so a tiny window remains ([roadmap](docs/ROADMAP.md)) |
| **How convergence works** | Level-triggered: each pass asks the platform whether the resource exists | Remembering what was applied: a restart can believe something false | A platform read every pass; full checks only every Nth pass |
| **Drift** | Reported; repair is an ordinary approved request | Auto-repair: silently undoes an on-call's deliberate change | A person must act on drift |
| **Policy** | Plain Go rule functions with table and property tests | OPA/Rego or Cedar: a runtime and a language for about 20 rules | Non-developers cannot edit rules |
| **Audit** | Hash chain over an append-only trigger, in one transaction with the state change | Shipping logs elsewhere: new infrastructure | One chain, so writes serialise (measured near 1,200 to 1,300 a second) |
| **What it may touch** | Only what it created: ownership is recorded before the create; the Kubernetes role is bounded by a cluster admission policy | Trusting the code to be right | A pre-existing resource needs an approved adoption |
| **Capacity races** | A Postgres advisory lock around check-then-reserve | A new coordination service | The lock serialises submissions |
| **Revocation** | A list checked on every request, cached per replica | Short tokens only, or a database read per request | Up to one refresh of lag on other replicas |

The full reasoning, with prior art, is in [docs/DESIGN.md](docs/DESIGN.md).

**Failure model.** Each row was broken on purpose by [`scripts/chaos.sh`](docs/CHAOS.md) and observed, not assumed.

| Failure | What happens |
|---|---|
| Reconciler leader killed | The standby takes the lease with a higher fencing token and applies the waiting work; nothing is created twice |
| Kafka down | Requests stay approved and are applied when it returns; nothing is resubmitted |
| Redis down | Authenticated calls return 503 and submissions are refused rather than risk an unchecked write; nothing is applied; it resumes on return |
| A resource edited by hand | Reported as drift and left alone until a repair is approved |
| Every API pod deleted under load | The deployment recovers; 0.5% to 1.3% of requests failed during the gap in three runs |
| Not tested | Multi-node Kafka or Elasticsearch, network partitions, Postgres failover, a slow (not dead) backend, disk full, clock skew |

**Trust boundaries.** Who can do what, and which side holds credentials:

```mermaid
flowchart LR
    subgraph U[Untrusted input]
      H[Humans]
      AG[AI agents]
    end
    subgraph T[Decides and records, holds no platform credentials]
      API[API: authn, authz, policy,<br/>quota, approvals]
      DB[(Postgres: requests,<br/>hash-chained audit, ownership)]
    end
    subgraph E[Acts, and only on approved work]
      REC[Reconciler<br/>fenced leader]
    end
    P[(Kafka, Elasticsearch,<br/>Redis, Kubernetes)]
    H -->|propose, approve| API
    AG -->|propose only| API
    API --> DB
    DB --> REC
    REC -->|narrow credentials| P
```

**At ten times the load.** The API scales horizontally and was measured autoscaling from 2 to 6 pods ([docs/LOAD.md](docs/LOAD.md)). The first thing to give is the single audit chain, then capacity from a limits file instead of live telemetry.
Both are listed with their fixes in the [roadmap](docs/ROADMAP.md).

## The problem and the answer

Shared Kafka, search, cache and Kubernetes clusters are efficient and risky: one team's oversized topic or runaway namespace can hurt everyone else.
The usual control is a ticket queue, which is slow, inconsistent and hard to audit. Self-service removes the queue, but only works if the platform team can trust the guardrails,
and if the AI agents that now file many of the requests can never approve or apply their own work.

| | A ticket queue | InfraPilot |
|---|---|---|
| **Time to a resource** | Waits for a person to read and do it | Checked in seconds; approved by one person in dev, two in production; then applied automatically |
| **Rules** | Whatever the person on duty remembers | Written as code: naming, size, quota, cluster room, each denial with a concrete fix |
| **AI agents** | Either blocked or trusted with too much | Can look up, plan and propose. There is no tool to approve or apply, and tokens are checked on every call |
| **Who did what** | Scattered across tickets and chat | One hash-chained log where a changed entry is found |
| **Drift** | Discovered when something breaks | Compared against what was approved on every pass, reported, repaired only after approval |
| **What already existed** | Overwritten or deleted by mistake | Never repaired or deleted unless a person adopts it on purpose |

## How it works

```mermaid
flowchart LR
    A[Console, REST or<br/>MCP agent] --> B[Authenticate<br/>signed token, 24h max]
    B --> C[Authorize<br/>roles and tenant isolation]
    C --> D[Policy<br/>naming, size, safety]
    D --> E[Quota, capacity,<br/>fair share, cost]
    E --> F[Approvals<br/>1 in dev, 2 in prod]
    F --> G[(Postgres<br/>hash-chained audit)]
    G --> H[Reconciler<br/>one leader, fenced]
    H --> K[Kafka]
    H --> L[Elasticsearch]
    H --> M[Redis]
    H --> N[Kubernetes]
```

The same request over time, showing who is trusted with what:

```mermaid
sequenceDiagram
    autonumber
    actor Dev as Developer or agent
    participant API as InfraPilot API
    participant DB as Postgres
    actor Ap as Approver(s)
    participant Rec as Reconciler (leader)
    participant P as Platform
    Dev->>API: plan, then submit
    API->>API: policy, quota, capacity, cost
    API->>DB: request + audit entry (one transaction)
    Ap->>API: approve (humans only, never the requester)
    API->>DB: approved + audit entry
    loop every pass
        Rec->>DB: what is approved?
        Rec->>P: does it exist? (asks the platform)
        Rec->>DB: record that InfraPilot owns it
        Rec->>P: create it (idempotent, fenced)
    end
    Rec->>DB: drift, repairs and retirements as audited events
```

What can happen to a request afterwards:

```mermaid
stateDiagram-v2
    [*] --> pending_approval: submitted
    pending_approval --> approved: enough different humans approve
    pending_approval --> declined: declined or withdrawn
    pending_approval --> expired: approval window passes
    approved --> apply_failed: platform could not create it
    approved --> retired: retirement approved and carried out
    approved --> approved: a repair or an adoption runs
    retired --> [*]
```

Every allow and deny, including reads of the audit log itself, is recorded. Every denial carries a concrete, actionable fix.

## Observability and monitoring

It ships with its own monitoring, and the alerts are wired to runbooks, not just to a pager.

```mermaid
flowchart LR
    API[API<br/>/metrics] --> PR[Prometheus<br/>16 alert rules]
    REC[Reconciler<br/>/metrics] --> PR
    PR --> AM[Alertmanager<br/>page or ticket]
    PR --> GF[Grafana<br/>10-panel dashboard]
    AM --> RB[docs/RUNBOOK.md<br/>one section per alert]
    API --> AU[(Hash-chained audit log<br/>verified every 5 min)]
```

| What is watched | Alert (page or ticket) | Why it matters |
|---|---|---|
| Availability and speed | `ErrorBudgetFastBurn` (page), `ErrorBudgetSlowBurn`, `SlowRequests`, `Down` (page) | Burn-rate alerts on the error budget, and p95 latency by route |
| Security | `AuditChainBroken` (page), `RevocationListStale` (page) | A failed hash chain is treated as a security incident; a stale revocation list means a revoked token may still work |
| Applying changes | `ReconcilerNoLeader` (page), `ReconcilerSplitLeaders`, `ReconcilerFailing` (page), `ReconcilerPassErrors`, `ReconcilerDeadLetter` | Approved work must be applied by exactly one leader, and stuck work must reach a person |
| Reality vs approval | `ReconcilerDrift`, `ReconcilerUnmanaged` | A live resource that differs from what was approved, or that InfraPilot did not create |
| Workflow and capacity | `ApprovalsStuck`, `PoolNearlyFull`, `OpsSnapshotFailing` (page) | Requests waiting over 4 hours, shared pools above 80%, stale queue gauges |

Every alert links to a section of [docs/RUNBOOK.md](docs/RUNBOOK.md), and a test fails if one does not. The dashboard (`deploy/prometheus/grafana-dashboard.json`) shows request rate, error ratio, p95 latency,
the approval queue and its oldest wait, audit-chain health, pool use, reconciler leadership, drift, and what was applied, repaired or dead-lettered in the last hour.

<p align="center"><img src="docs/assets/monitoring-grafana.jpg" alt="The InfraPilot Grafana dashboard: request rate, error ratio, p95 latency, approval queue, audit chain, pool use, reconciler leader and drift" width="900"></p>
<p align="center"><sub>The shipped Grafana dashboard on the local Compose stack while a load tool ran against it. The hosted sandbox has no Prometheus.</sub></p>

<p align="center"><img src="docs/assets/monitoring-alerts.jpg" alt="Prometheus with the 16 InfraPilot alert rules; drift is firing and an unmanaged resource is pending" width="900"></p>
<p align="center"><sub>The 16 alert rules in Prometheus. Drift is firing and an unmanaged resource is pending because resources were changed by hand during failure tests.</sub></p>

The same view is in the console under **Monitoring** (in the sandbox: [open it](https://infrapilot-sandbox.onrender.com/console/#/monitoring) after picking a person), and operators also get it linked from **Operations**.

**See it locally:** `MONITORING=1 deploy/compose/init.sh` starts Prometheus, Alertmanager and Grafana beside the stack (Grafana on `127.0.0.1:3030`; the generated admin password is in `deploy/compose/.env`).
**On Kubernetes:** `deploy/k8s/observability/` has a `PodMonitor`, the same rules as a `PrometheusRule` (a test keeps the two identical) and the dashboard.
Not done yet: tracing across the API, the reconciler and the backends. Details: [docs/OPERATIONS.md](docs/OPERATIONS.md).

## What it guarantees, and how that is checked

| Guarantee | How it is enforced | How it is proven |
|---|---|---|
| An agent can never approve or apply | No such tool exists, and agent tokens cannot hold the roles | A test pins the tool list; the walkthrough checks the 403 |
| Nobody approves their own request; production needs two different people | Server-side, per request | Stateful property tests over random sequences of 13 actors |
| One team cannot see another's resources | Another team's id answers "not found", never "forbidden" | Walkthrough and unit tests |
| Only one process applies changes | Leader lock plus a fencing token the backends check | Killing the leader in [docs/CHAOS.md](docs/CHAOS.md) hands over with a higher token and no duplicates |
| It never changes what it did not create | An ownership record written before the first create; unmanaged resources are reported, never repaired or deleted | Unit, Postgres and a live run against a hand-made topic |
| The Kubernetes role cannot delete other namespaces | A cluster admission policy, plus a delete that checks the namespace's id | A real-cluster test sends a direct delete and is refused |
| The audit log shows tampering | Each entry commits to the previous hash | A test edits history as a database superuser and verification finds it |
| The cluster token is never sent in clear text | The Kubernetes address must be https, or this machine | Unit tests over twelve addresses |

## Design principles

| Principle | What it means here |
|---|---|
| **Agents propose, humans approve** | Agent tokens cannot hold approve or apply permissions, and the MCP server exposes no such tool. A service token cannot approve either. Approval requires a human identity. |
| **Separation of duties** | Nobody approves their own request. Production needs two distinct approvers, neither the requester. |
| **Server cannot mint identities** | With EdDSA tokens the server holds only the public key. A verifier accepts exactly one algorithm, which closes algorithm-confusion attacks. |
| **Deny by default** | A token that lists no environments can use none. Unknown tenants, types and tiers are refusals. |
| **Tenants cannot see each other** | Access to another tenant's resource returns "not found", never "forbidden", so existence is not leaked. |
| **Decisions are deterministic** | Policy, capacity and fair share are plain, testable code. No language model decides anything: an opt-in assistant drafts and orders, and a person acts. Text written by users reaches agents only as sanitized, flagged data. |
| **Level-triggered reconciliation** | The reconciler compares desired and actual state on every pass and holds no memory it depends on, so crashes and restarts converge. |
| **Fenced writes** | Leadership is a Redis lock that issues monotonically increasing fencing tokens; backends reject writes from stale leaders. |
| **Never touch what you did not create** | Ownership is recorded before the first create. Anything else is shown as unmanaged until people approve an adoption, which changes nothing on the platform. |
| **Tamper-evident history** | Each audit entry commits to the previous entry's SHA-256 hash. The server checks new entries every five minutes and re-reads the whole chain every hour, and alerts if it breaks. |

## Quick start

Shortest way to see it: run `scripts/demo.sh`. It starts InfraPilot with sample requests and prints a token for a developer, two approvers and an auditor. Open http://127.0.0.1:8080/console/, paste a token, and the page explains what you are looking at.

Requires Go 1.27 or newer. The default configuration uses an in-memory store and is for local
development only.

```bash
# Terminal 1: tokens are signed with Ed25519; the server holds only the public key.
go run ./cmd/infrapilot-token -keygen > .dev-keys.env 2>/dev/null    # git-ignored
set -a; source .dev-keys.env; set +a
go run ./cmd/infrapilot
# API:     http://127.0.0.1:8080
# Metrics: http://127.0.0.1:9090/metrics   (separate port by design)
```

Mint a development token in a second terminal (the issuer needs the private key, which the
server never uses) and ask the platform to plan a request:

```bash
set -a; source .dev-keys.env; set +a
TOKEN=$(go run ./cmd/infrapilot-token -sub dana -roles tenant-developer -tenant acme)

curl -s -X POST localhost:8080/v1/plan -H "Authorization: Bearer $TOKEN" -d '{
  "type": "kafka_topic", "tenant": "acme", "env": "prod", "name": "acme.orders.events",
  "partitions": 6, "replication_factor": 1, "min_isr": 1,
  "retention_days": 7, "cleanup_policy": "delete"
}'
# -> denied, with a concrete fix for each violation
```

For key rotation, publish a JWKS (`infrapilot-token -jwks` prints the entry for a private key) and set `INFRAPILOT_JWKS`; the server picks up changes without a restart.

A shared-secret mode exists for quick experiments: set `INFRAPILOT_SECRET` (32+ bytes) on both
the server and the token tool instead of the key pair. Setting both modes is refused at startup.

```bash
go test -race ./...            # unit + property + fuzz tests, no services needed
./scripts/pg-test.sh -v        # Postgres tests in a throwaway container (local image)
./scripts/redis-test.sh -v     # Redis limiter, lock and backend tests (local image)
./scripts/e2e-test.sh -v       # submit -> approve -> leader reconciles, Postgres + Redis
```

CI also runs Kafka and Elasticsearch integration tests against real service
containers (the `integration` job); those two have not been run on a developer
machine. Tokens live at most 24 hours (`auth.MaxTTL`).

## API

All endpoints except `/healthz` and `/readyz` require `Authorization: Bearer <token>`. Request bodies are
strict JSON capped at 64 KiB. Each subject is rate limited, and the limiter fails closed.

| Method and path | Purpose |
|---|---|
| `POST /v1/plan` | Dry run: policy, quota, capacity, fair share and cost showback, with fixes for any denial. |
| `GET /v1/me` | Who the token says you are, with hints for what a UI may offer (the server still authorises every action). |
| `GET /v1/requests` | The newest requests the caller may read, newest first (their tenant's; all tenants for all-tenant roles). `?limit=` 1 to 1000, default 200; `X-Truncated: true` when older ones were left out. Not audited, because the console polls it. |
| `POST /v1/requests` | Submit a request. Capacity is reserved atomically across replicas. |
| `GET /v1/requests/{id}` | Request status and approvers. |
| `GET /v1/requests/{id}/brief` | What an approver reads first: the platform's own facts and "look twice" flags for a waiting request (no model). Add `?summary=1` for a short plain-words summary from the assistant, if it is on. |
| `GET /v1/requests/{id}/history` | What happened to the request, oldest first: submitted, approved, declined or withdrawn, repaired, expired. Same access as the status. |
| `POST /v1/requests/{id}/approve` | Approve as a human with an approving role. |
| `POST /v1/requests/{id}/decline` | Close a pending request: the requester withdraws it, or a human approver declines it. Optional body `{"reason": "..."}` (200 characters at most). It is audited and frees the quota and capacity it reserved. An approved request cannot be declined. |
| `POST /v1/tokens/revoke` | Admin humans only. Revoke one token (`jti` or `token`) or every token a `subject` holds up to now. Audited. |
| `POST /v1/requests/{id}/adopt` | Propose taking over an approved resource that already existed and so shows as unmanaged. Needs the same approvals as the original; the body is ignored. Approving changes nothing on the platform: it only records that InfraPilot now manages it. |
| `POST /v1/requests/{id}/repair` | Propose restoring a drifted, approved resource to its approved settings. Needs the same approvals as the original; the body is ignored. |
| `POST /v1/requests/{id}/access` | A password for an approved Redis namespace, shown once and never stored (only its hash is). A person on the owning team only; agents get 403. The reconciler turns it into a Redis ACL user limited to the namespace's prefix. See [docs/APPLIED.md](docs/APPLIED.md). |
| `GET /v1/requests/{id}/access` | Whether that password is `none`, `pending` or `ready`. Never the password. |
| `GET /v1/requests/{id}/retire-plan` | Dry run of retiring an approved resource: what is deleted, what is left behind, what it frees, how many approvals. Changes nothing. Same team access as the status. |
| `POST /v1/requests/{id}/retire` | Propose deleting an approved resource. Body `{"confirm_name": "<the exact resource name>"}`. Needs the same approvals as the original (two people in production); the requester cannot approve. Nothing is deleted until they have, and the quota is freed only when the reconciler has really deleted it. |
| `GET /v1/audit` | The newest audit entries, oldest first (auditor role). `?limit=` 1 to 1000, default 200; `X-Truncated: true` when older ones were left out. |
| `GET /v1/audit/verify` | Walk the whole hash chain in batches (memory stays flat) and report the first inconsistency, if any. |
| `POST /v1/assistant` | The console assistant (off unless the server has `ANTHROPIC_API_KEY`): plain words in, a policy-checked draft out. It cannot submit or approve. See [docs/ASSISTANT.md](docs/ASSISTANT.md). |
| `POST /v1/assistant/triage` | What to fix first: the team's drifted, missing and failed items, ordered by the assistant, each with one action the platform allows (repair, wait, investigate, leave). Creates nothing. Same switch and limits as the assistant. |
| `GET /v1/quota` | The caller's team: reserved storage in each pool against its tier's quota, with a level (ok, warning over 80%, critical over 90%, over). Empty for a caller without a team. |
| `GET /v1/backend` | What was approved set against what the reconciler last found on Kafka, Elasticsearch, Redis and Kubernetes, per resource: matches, drifted (with what differs), missing, could not check, or not checked yet. A team sees its own; a platform role sees all. Read only. See [docs/OPERATIONS.md](docs/OPERATIONS.md). |
| `GET /v1/ops` | Operations summary (platform operator role, and agents, which may view capacity): queue, oldest pending request, pool use, and whether the limits are only illustrative. See [docs/OPERATIONS.md](docs/OPERATIONS.md). |
| `GET /healthz` | Liveness. |
| `GET /readyz` | Readiness, no token needed: 200 when the database answers, 503 when it does not (the answer is reused for one second). |

### Web console

`/console/` serves a browser UI from the same binary: requests with their approval **quorum** (one seat per
required human, filled as each signs), a per-request approval trail, plan-before-submit with policy, cost and
capacity, the audit log with chain verification, a role-aware **Take the tour** page whose every step opens the real thing (it can
fill a Redis, Kafka or Elasticsearch sample for your team), and an approver's brief on each waiting request. It is static files embedded in the binary: no build step,
nothing loaded from another origin. You paste a bearer token; it lives in that tab's memory and is never
stored, so a reload signs you out. A strict Content-Security-Policy forbids inline script and style, and the
code builds the page with `textContent` only. The look uses IBM's open-source Carbon design tokens (Gray 100 dark and White light, following your system setting): blue for a person acting, teal for times, purple for production; text and control colours are checked against WCAG contrast by a test. Every request shows its journey (submitted, checks, approvals, approved, reconciler) and every plan shows which check it stopped at. The server derives these stages (`flow` on `/v1/plan`, `/v1/requests`, `/v1/requests/{id}`); an approved request is never shown as applied, because the record cannot prove it. Set `CONSOLE=off` to stop serving it. Filters and the selected
request live in the URL, so a link opens the same view. Approve, repair and adoption are two-step buttons (an unmanaged resource on the **On the platforms** page has a **Request adoption** button), and retiring a resource shows what it deletes and asks for its name to be typed; the server
enforces who may do what, so a button that appears for someone who cannot act simply gets a 403.

The MCP server (`cmd/infrapilot-mcp`) exposes twelve tools to an agent acting for one identity:
`list_my_resources`, `check_quota`, `check_backend`, `plan_request`, `explain_denial`, `forecast_capacity`,
`submit_request`, `request_repair`, `plan_retire`, `request_retire`, `request_status`, `request_history`. There is no approve, apply or
delete tool: `request_retire` only proposes, naming the resource twice (id and exact name), and a person still approves it. A test pins
the tool list. Set `DATABASE_URL` (and `LIMITS_FILE`) to the same values as the API and the agent sees the real platform; without
`DATABASE_URL` it runs on an empty in-memory demo and says so on standard error. The agent's token is checked again before every call, so it
stops working when it expires or is revoked.

## Configuration

Configuration is environment only. Secrets are never flags.

| Variable | Used by | Meaning |
|---|---|---|
| `REVOCATION_REFRESH` | API | How often to reload the token revocation list from the database; default `10s`, minimum `1s`. |
| `AUDIT_ANCHOR_FILE` | API | Append-only file of audit anchors; enables truncation detection. Put it outside the database owner's reach. |
| `INFRAPILOT_JWKS` | API | Path or URL of a JWKS of Ed25519 keys (rotation). Exactly one of this, the public key and the secret. |
| `INFRAPILOT_OIDC_JWKS` and `INFRAPILOT_OIDC_*` | API, MCP | Sign in with a company identity provider (RS256); see [docs/AUTH.md](docs/AUTH.md). |
| `INFRAPILOT_JWKS_REFRESH` | API | How often to re-read the JWKS; default `1m`, minimum `10s`. |
| `INFRAPILOT_PUBLIC_KEY` | API, MCP | Base64 Ed25519 public key; selects EdDSA, the server cannot mint tokens. Recommended. |
| `INFRAPILOT_SECRET` | API, MCP, token tool | HS256 shared secret (32+ bytes) for development. Exactly one of this and the public key. |
| `INFRAPILOT_PRIVATE_KEY` | token tool only | Base64 Ed25519 private key. Never give it to the server. |
| `DATABASE_URL` | API, reconciler | Postgres DSN. API falls back to an in-memory store if unset (dev only). |
| `REDIS_ADDR`, `REDIS_PASSWORD` | API, reconciler | Shared rate limiter, leader lock, fencing and Redis namespaces. |
| `LISTEN_ADDR`, `METRICS_ADDR` | API | Defaults `127.0.0.1:8080` and `127.0.0.1:9090`. |
| `KAFKA_BROKERS` | reconciler | Comma-separated brokers. Kafka requests are marked `apply_failed` if unset. |
| `ES_URL`, `ES_API_KEY` | reconciler | Elasticsearch endpoint and optional API key. |
| `RECONCILE_INTERVAL`, `INSTANCE_ID` | reconciler | Default `15s` and `hostname-pid`. |
| `INFRAPILOT_APPROVAL_WINDOW` | API, MCP server | How long a request may wait for its approvals, as a Go duration (`24h`). Default `1h`, allowed 5 minutes to 7 days. Set the same value on both. |
| `ANTHROPIC_API_KEY`, `ASSISTANT_MODEL`, `ASSISTANT_DAILY_LIMIT`, `ANTHROPIC_BASE_URL` | API | Turn on the console assistant and choose its model (default `claude-sonnet-5-5`); a free local model through Ollama works too (in Compose the key and URL are `ASSISTANT_API_KEY` and `ASSISTANT_BASE_URL`). Unset: off. See [docs/ASSISTANT.md](docs/ASSISTANT.md). |
| `FULL_SWEEP_EVERY` | reconciler | Default `20`. Every Nth pass checks that each approved resource still exists and has not drifted; the passes in between only create new ones. So a deleted or drifted resource is noticed within `20 × 15s`, about 5 minutes. |

## Architecture

```mermaid
flowchart TB
    subgraph Entry
      REST[cmd/infrapilot<br/>REST API, console, metrics]
      MCP[cmd/infrapilot-mcp<br/>agent tools]
    end
    subgraph Core[Governance core]
      AUTH[auth]-->RBAC[rbac]-->POL[policy]
      POL-->CAP[capacity, quota<br/>alloc, cost]
      CAP-->SVC[service<br/>workflow, audit, ownership]
    end
    subgraph State
      PG[(Postgres<br/>row locks, append-only audit,<br/>resource_owner)]
      RD[(Redis<br/>limiter, lock, fence)]
    end
    subgraph Apply[cmd/infrapilot-reconciler]
      RUN[runner<br/>leader gate] --> REC[reconciler<br/>owner check, drift, repair,<br/>retire, adopt] --> RT[backends router]
    end
    REST --> AUTH
    MCP --> AUTH
    SVC --> PG
    REST -.rate limit.-> RD
    PG --> REC
    RUN -.lock.-> RD
    RT --> KB[kafkastore]
    RT --> EB[esstore]
    RT --> RB[redisstore]
    RT --> K8[k8sstore<br/>server-side apply]
    K8 -.admission policy.-> CL[(Cluster)]
```

The boundary that matters: everything left of the reconciler only decides and records. The reconciler is the single component with credentials to a platform, it holds them
narrowly (the Kubernetes role is limited by an admission policy to namespaces it created), and it acts only on work that people approved.

Supporting packages: `forecast` (Holt-Winters with
prediction intervals), `metrics` (Prometheus text format), `deploycheck` (turns the Kubernetes security posture into
tests).

## Quality and evidence

The test suite is designed to show that the safety properties hold and that the tests can fail.

| Technique | What it covers |
|---|---|
| **Stateful invariant fuzzing** | `rapid` drives random sequences of submits, approvals, clock jumps and reads across 13 actors (including an agent and a service token claiming every approving role), asserting after every step that approval rules, tenant isolation and audit completeness hold. |
| **Mutation checking** | Rules were deliberately broken (self-approval, agent approval, prod quorum, fencing, hard bounds, leader token, cross-replica lock) to confirm a test fails each time. |
| **Concurrency tests on real databases** | 30 concurrent approvers yield exactly one winner on both stores. Two API replicas submitting 20 concurrent requests accept exactly one that fits. 40 concurrent audit writers produce one valid chain. |
| **Tamper tests** | A Postgres superuser disables the append-only trigger and edits history; verification pinpoints the entry. |
| **Property tests** | Fair share, proposals and the reconciler's convergence under failure, crash and stale-instance races. |
| **Manifest posture tests** | Restricted Pod Security, read-only root filesystem, dropped capabilities, no service-account token, default-deny network policy and replica/Redis consistency, with seven weakened variants proven to fail. |

Current counts: 516 unit test results (including subtests) and 47 integration test functions (the ones behind the `integration` build tag) across
Postgres, Redis, Kafka, Elasticsearch, the leader lock and an end-to-end flow.

```bash
go test -race ./...             # unit, property and fuzz tests; no services needed
./scripts/pg-test.sh            # Postgres integration (throwaway container)
./scripts/redis-test.sh         # Redis limiter, lock, fencing, backend
./scripts/e2e-test.sh           # submit -> approve -> leader reconciles (Postgres + Redis)
```

CI runs all of the above, plus Kafka and Elasticsearch integration tests, `govulncheck`,
`gitleaks` and `semgrep`, with third-party actions pinned to commit SHAs. Integration tests
have found real defects that fake-based tests could not, for example Kafka returning "topic
already exists" as an error value rather than a response field.

## Verification status

| Component | State |
|---|---|
| Authentication, RBAC, policy, quota, capacity, approvals, audit chain | Implemented. Unit, property and Postgres tested. |
| Redis rate limiter (clocked by Redis), leader lock, fencing, namespace backend | Tested against real Redis. The namespace backend registers the approved namespace, and when a person asks it creates a real ACL user limited to the prefix. |
| Kafka topic backend (`franz-go`) | Tested against a real broker in CI and in the Compose stack. Drift is detected; repair needs human approval. Single broker; no multi-broker run yet. |
| Elasticsearch index-template backend | Tested against real Elasticsearch in CI and in the Compose stack. Single node. |
| Kubernetes namespace backend | Tested against a real kind cluster (`scripts/k8s-test.sh`), including the admission policy. Not run on a managed or multi-node cluster. |
| Ownership and adoption | Unit, Postgres and live-stack tested: a resource InfraPilot did not create is reported, never changed, and can be adopted by approval. |
| Autoscaling and failure behaviour | Measured on a local cluster: [docs/LOAD.md](docs/LOAD.md) and [docs/CHAOS.md](docs/CHAOS.md). |
| Container images | Built, scanned and signed (keyless cosign) in CI; API and reconciler images (v0.3.45) are on GHCR with an attestation. See [docs/RELEASING.md](docs/RELEASING.md). |
| Language model | Not used for any decision. An opt-in assistant drafts and orders suggestions, and a person always acts. |

Known limits, with their mitigations, are in [SECURITY.md](SECURITY.md) and [docs/ROADMAP.md](docs/ROADMAP.md): fencing is checked just before a write rather than inside it, capacity
comes from a limits file and caller estimates, and all audit writes go through one chain (measured near 1,200 to 1,300 a second). Do not describe InfraPilot as a production provisioner until
the backends have run against real production-like clusters.

## Repository layout

```
cmd/
  infrapilot/              REST API server (+ /metrics on a separate port)
  infrapilot-mcp/          MCP server exposing agent tools for one identity
  infrapilot-reconciler/   leader-elected reconciler for Kafka, Elasticsearch, Redis, Kubernetes
  infrapilot-token/        development-only token issuer
  infrapilot-tenant/       creates a tenant (or changes its tier) in Postgres
internal/
  rbac, auth, policy       identity, permissions, platform rules
  service, httpapi         workflow, audit chain, REST handlers
  alloc, cost, forecast    fair share, showback, forecasting
  reconciler, runner,
  lock, backends           level-triggered applying, leader gating, fencing
  redisstore, kafkastore,
  esstore, k8sstore        real backend adapters (k8sstore talks to the API with net/http only)
  mcpserver, metrics,
  ratelimit, deploycheck   agent tools, Prometheus, limiter, manifest posture tests
deploy/                    hardened Kubernetes manifests, autoscaling, the Kubernetes-backend role and admission policy, Prometheus alerts
scripts/                   integration runners, the walkthrough, failure injection (chaos.sh), the real-cluster test
docs/                      DESIGN.md (decisions), STATUS.md (progress and findings)
```

## Roadmap

The full list, with what is deliberately not planned, is [docs/ROADMAP.md](docs/ROADMAP.md). Next:

1. Run Kafka and Elasticsearch on multi-node clusters, and Kubernetes on a managed cluster.
2. Fence writes inside the backend where it offers a compare-and-set, instead of just before the write.
3. A hosted sandbox anyone can open (the project page is hosted; the app itself is not yet).
4. Ship audit anchors to retention-locked object storage, and push token revocations to replicas.
5. Kafka ACLs and quotas, Elasticsearch roles, and a per-user Redis memory limit.

## Documentation

- [docs/APPLIED.md](docs/APPLIED.md): exactly what each platform gets, what is never touched, and the ownership and adoption rules.
- [docs/CHAOS.md](docs/CHAOS.md): failure-injection results: leader kill, Kafka and Redis down, drift, pods deleted under load.
- [docs/RUNBOOK.md](docs/RUNBOOK.md): what to do for each alert.
- [docs/DESIGN.md](docs/DESIGN.md): prior art, decisions and the alternatives not chosen.
- [docs/SHOWCASE.md](docs/SHOWCASE.md): how to show it to someone with no token: the sandbox, a five-minute script, the design decisions and what is not real yet.
- [docs/LOAD.md](docs/LOAD.md): measured throughput and latency, and how to re-run it.
- [docs/DEPLOY.md](docs/DEPLOY.md): packaging and hosting: Docker Compose now, Kubernetes, then a cloud.
- [docs/AUTH.md](docs/AUTH.md): sign in with your company identity provider (Okta, Entra ID, Keycloak, and similar).
- [docs/OPERATIONS.md](docs/OPERATIONS.md): for platform engineers and SREs: probes, the Operations page, quota alerts, metrics, alerts and a Grafana dashboard.
- [docs/AGENTS.md](docs/AGENTS.md): connecting an AI agent, with real tool output.
- [docs/ROADMAP.md](docs/ROADMAP.md): what is done, what comes next, and what is deliberately not planned.
- [docs/STATUS.md](docs/STATUS.md): progress, review findings and what remains.
- [SECURITY.md](SECURITY.md): threat model and known limits.
- [CONTRIBUTING.md](CONTRIBUTING.md): how to run the checks and what a change must include.

Released under the [MIT License](LICENSE).
