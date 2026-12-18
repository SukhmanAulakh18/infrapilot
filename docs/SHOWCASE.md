# Showing InfraPilot to someone

For a person with no token, no cluster and about five minutes. It covers how to start the
sandbox, what to click and say, the design decisions behind it, and what is not real yet.

## Nothing to install: the recordings

The [project page](https://sukhmanaulakh18.github.io/infrapilot/#watch) replays two real runs, with a Play button: a request
becoming a real Kafka topic, Elasticsearch index and Redis namespace, and a Redis password that opens one team's keys and nothing
else. They are the output of `scripts/walkthrough.sh` and a Redis access check against the released images, with long lines
shortened and the password never printed. A hosted, clickable sandbox is running at https://infrapilot-sandbox.onrender.com/console/ (sample data; the free tier sleeps when idle, so the first load can take about a minute).

## Host the sandbox on Render (free)

A public copy anyone can click through. Render's pages say a free web service needs no credit card and can run a Docker image; check [their current free-tier terms](https://render.com/docs/free) before relying on it. You make the account; the repository carries the settings (`deploy/render/render.yaml`, which runs the signed API image in demo mode).

1. Sign in at render.com with GitHub and choose **New, Blueprint**.
2. Pick this repository. The root `render.yaml` is a copy of `deploy/render/render.yaml` (a test keeps them identical), so the default path works. Then **Apply**.
3. When it shows **Live**, open the `onrender.com` address. Sign in as one of the made-up people on the welcome page.

4. Optional, to switch on the assistant: in the service's **Environment** page, paste your own model key as `ANTHROPIC_API_KEY`. The blueprint already sets a small model and a cap of 150 model calls a day (`ASSISTANT_DAILY_LIMIT`) on top of the per-person rate limit, so a public visitor cannot run up a bill. Questions and request text go to the Anthropic API when it is on. Remove the key and the Assistant disappears from the console.

What to expect: the data is made up, held in memory and forgotten on every restart (the server also restarts itself every six hours and makes fresh keys). The signed image was checked locally with exactly these settings. A free service sleeps after 15 minutes without a visit, so the first visit afterwards takes about a minute, and Render allows a limited number of free instance hours a month. There is no reconciler, so requests stop at approved.

## Start the sandbox

```bash
scripts/sandbox.sh        # needs Go; open http://127.0.0.1:8080/console/
```

Or with Docker, no Go needed (the image is the signed v0.3.41 release):

```bash
docker run --rm -p 8080:8080 -e DEMO_MODE=1 -e LISTEN_ADDR=0.0.0.0:8080 ghcr.io/sukhmanaulakh18/infrapilot@sha256:124ca9fb62e2abb8d5a963f0e413cde11763e28a7ec243674386eaf3187fc4e0
```

The sandbox (`DEMO_MODE=1`) makes its own throwaway signing key, fills an in-memory store with a
small story, and lets a visitor sign in as one of six made-up people. It will **not** start while
`DATABASE_URL`, `REDIS_ADDR` or any `INFRAPILOT_*` key is set, so it cannot be pointed at real
data by mistake. It never reaches Kafka, Elasticsearch or Redis: an approved request stays
approved. Set `DEMO_MAX_AGE=6h` and give the process a restart policy to hand every visitor a fresh
one. The unit tests for all of this are in `internal/demo`.

## The five-minute walkthrough

The page has a person switcher at the top, and each person has a "Try:" hint.

| Step | Who | Do | Say |
|---|---|---|---|
| 1 | Dana (developer) | **Take the tour**, then **New request**: Redis sample, set env to `prod`, memory 6, **Check plan** | "Nothing is created yet. The plan runs the real rules: naming, size caps for her team's tier, her team's quota, room in the shared cluster, and the cost." |
| 2 | Dana | Submit it | "It now waits. The platform, not the requester, decides who can approve." |
| 3 | Dana | Note there is no Approve button for her | "A developer is not an approver, and nobody approves their own request. Calling the API with her token is refused too (403); this is enforced in the service, not hidden in the page." |
| 4 | Pat (approver) | Open it, expand **Brief for the approver** | "The facts are computed by the platform with no model: size, quota after approval, how full the shared pool becomes, cost, and flags worth a second look." |
| 5 | Pat | **Write a plain-English summary** (only if an assistant is configured) | "A model writes three sentences from those facts alone, labelled as the model's, shown beside the facts and never in place of them. It never recommends a decision." |
| 6 | Pat, then Paul | Approve as Pat, switch to Paul, approve | "Production needs two different people. After the second, it is approved and queued for the reconciler." |
| 7 | Gia (another team) | Open Requests | "She sees none of acme's requests. A request from another team looks the same as one that does not exist." |
| 8 | Ada (auditor) | **Audit**, **Verify chain** | "Every step is in a log where each entry commits to the one before. Editing, deleting or reordering a row is detectable." |
| 9 | Olga (operator) | **Operations** | "Queue health and shared-pool fullness, with alerts defined in `deploy/prometheus/alerts.yml`." |

Retiring is the same story in reverse. As Dana, open an approved request and expand **Retire this resource**: it shows
what would be deleted, what is left behind (Elasticsearch indices are not deleted), what it frees, and wants the exact name
typed. Asking deletes nothing; people approve it like any request. The sandbox has no reconciler, so it stops at approved:
the delete itself is shown in the Compose stack and in `docs/OPERATIONS.md`.

Open **On the platforms** to see approved set against live. The sandbox has no reconciler, so every resource reads *Not checked
yet* with a note that nothing is reporting, which is the true state; against the Compose stack each one reads *Matches*, and a
setting changed by hand on the platform turns it *Drifted*, with what differs, a link to the repair, and the same view for an agent
through `check_backend`.

The seed data also contains a request an **AI agent proposed**. It is waiting for a person:
agents can propose and plan, and only people approve.

## The design in six decisions

Each one is a choice with a cost, and each links to where it is enforced and tested.

1. **Agents propose, people decide.** The MCP surface and the assistant can plan and propose.
   Approval needs a human principal, enforced in the service, not the UI (`internal/service`, `docs/AGENTS.md`).
2. **One writer, fenced.** Many reconciler replicas run, but only the holder of a Redis lock applies
   changes, and every write carries a fencing token so a paused, stale leader cannot overwrite the new one
   (`internal/reconciler`, `internal/lock`, failover result in `docs/DEPLOY.md`).
3. **Tamper-evident audit.** An append-only trigger stops the application role, and a hash chain
   covers the case where a database superuser disables the trigger (`docs/DESIGN.md` decision 6).
4. **Policy as plain Go with property tests**, not a policy language, because there are about 20 rules and
   no non-developers editing them. The cost is that changing a rule is a code change (`docs/DESIGN.md`).
5. **Capacity is a decision, not a hope.** Quota, shared-pool headroom, fair-share between teams and cost are
   checked at submit time, and an approved request is not counted twice (`internal/service/capacity.go`).
6. **A supply chain you can check.** Images are scanned before release, signed with keyless cosign,
   published with provenance and an SBOM, and pinned by digest in the manifests (`docs/RELEASING.md`).

## Measured, and how to repeat it

Throughput, latency and the one bottleneck found are in `docs/LOAD.md`, with the exact commands
(`cmd/infrapilot-load`). Quote numbers from that file only. The Kubernetes run (restricted pod
security, leader failover, network policies) is in `docs/DEPLOY.md`.

## Questions a reviewer is likely to ask

- **Why not Terraform or Crossplane?** They apply desired state well. This adds what sits in front of it:
  who may ask, quota and fair-share across teams, two-person approval, and an audit that proves what was
  approved. `docs/DESIGN.md` lists what was borrowed from each.
- **What happens if the reconciler dies halfway?** Applying is idempotent and level-triggered, so the next
  leader re-applies from the approved record. The fencing token stops the old leader from writing.
- **What is the bottleneck?** Every plan is audited through one serialised append. `docs/LOAD.md` says so
  and gives the retention concern that follows from it.
- **How do you stop an agent from being talked into something?** Text from people is passed to models as
  flagged data, tool results are sanitised, and the model's tools cannot approve (`internal/assistant`).

## What is not real yet

Say these before you are asked.

- A **Redis namespace's real access is a password a person asks for** (shown once, a real ACL user limited to the prefix). Redis cannot give a user a memory cap, so the approved limit is recorded and drift-checked, not enforced. Kafka and Elasticsearch credentials are not issued yet.
  Kafka topics and Elasticsearch index templates are applied for real.
- Nothing has been **deployed to a public cloud**. The Kubernetes run was on a local kind cluster.
- The assistant has been exercised with a **small local model** (Ollama, a 7B model). Answers from a hosted
  model have not been tested, and a small model's written summaries can be muddled, which is why the
  facts are always shown next to them.
- Sign-in against a **real company identity provider** has unit tests but has not been run against one.
