# InfraPilot design decisions

What we borrowed from existing open source, what we chose, and why.
Findings come from web searches and READMEs, not from reading source code, so confirm
details before relying on them.

## Prior art and what we take from it

| Project | Idea we take | What we do differently |
|---|---|---|
| [Strimzi Topic Operator](https://docs.redhat.com/en/documentation/red_hat_streams_for_apache_kafka/2.9/html/deploying_and_managing_streams_for_apache_kafka_on_openshift/using-the-topic-operator-str) | Unidirectional, level-triggered reconcile: the declared spec wins and out-of-band changes are reverted | Spec lives in Postgres behind approvals, not in Kubernetes CRDs |
| [JulieOps / kafka-topology-builder](https://github.com/kafka-ops/julie), [kafka-gitops](https://www.github.com/devshawn/kafka-gitops) | Declarative topology, a plan/diff step before apply, ACLs derived from the spec | A `plan_request` API/MCP tool replaces the Git PR flow, with quotas and cost in the plan |
| [Crossplane](https://www.upbound.io/blog/how-a-crossplane-control-plane-works) / [Cluster API](https://cluster-api.sigs.k8s.io/developer/architecture/controllers) | Platform team owns the contract, consumers only declare desired state; controllers converge | No Kubernetes API server dependency; a small Go reconciler |
| [NAIS Kafkarator](https://github.com/nais/kafkarator) | Self-service credentials generated per application | Least-privilege prefix ACLs generated from the approved request |

Not adopted: Kafka Topology Builder (its maintainer says it is mostly hibernating).

## Decisions

1. **Policy as plain Go rule functions, not OPA/Rego or Cedar.**
   OPA suits one engine across many domains and Cedar suits narrow application authorization
   ([comparison](https://goteleport.com/blog/benchmarking-policy-languages/)), but both add a
   runtime and a language for about 20 rules. Table tests on pure functions give us the
   "(request, expected allow/deny, reason)" suite the spec asks for.
   Revisit if rules need to be edited by non-developers.
2. **Property testing with [rapid](https://pkg.go.dev/pgregory.net/rapid)** (MPL-2.0, no
   dependencies outside the standard library). It is the closest Go equivalent to Hypothesis and
   shrinks failures. Maintenance looked quiet in search results, so we pin v1.3.0.
3. **Write Holt-Winters ourselves.** The Go implementations found
   (jthomperoo/holtwinters, last release about 6 years ago; carbonapi's) are old or tied to other
   projects. About 100 lines of additive smoothing with a backtest is easier to verify than
   depending on a stale package.
4. **Standard library JWT in the prototype.** No dependency for about 100 lines, and the test
   suite covers `alg: none`, wrong alg, tampering, expiry, audience, issuer and key.
5. **Dev tooling (ponytail, graphify) stays out of the repo.** They change how agents work, not
   the product. graphify output is git-ignored. Neither is installed.

6. **Hash-chained audit on top of an append-only trigger.** The trigger stops the application
   role; a database superuser can still disable it. Each entry therefore commits to the
   previous entry's SHA-256, so a later edit, deletion or reorder is detectable. Chosen over
   shipping logs to a third system for the first version because it needs no new
   infrastructure. Its limit (silent truncation of the newest entries) is documented.
7. **Leader lock plus fencing tokens, not a lock alone.** A lock cannot stop a paused process
   from writing after its lease expired. A monotonically increasing token that the backend
   checks can. A single-Redis lock was preferred to etcd or ZooKeeper to avoid a new
   dependency; the trade-off is recorded in SECURITY.md.
8. **Postgres advisory lock for cross-replica capacity checks.** Serializing "check then
   reserve" needs mutual exclusion across processes. A session-level advisory lock on a
   dedicated connection releases itself if the process dies, with no new infrastructure.
9. **Existence, not stored state, decides convergence.** Backends answer "does this resource
   exist" by asking the platform, so the reconciler needs no database of what it applied and a
   restart cannot leave it believing something that is not true.
10. **Index templates for Elasticsearch, not pre-created indices.** A template applies the
    approved shard, replica and lifecycle settings to every index later created under the
    tenant's pattern, and `PUT` is idempotent. ILM policies stay platform-owned and are only
    referenced.
11. **`franz-go` for Kafka administration.** Pure Go, no cgo, and a small admin client that fits
    behind a two-method interface, so the backend is unit-tested with a fake and verified
    against a real broker in CI. The real broker found a defect the fake could not (see below).

12. **Repair is a request, not a reflex.** Drift is common and sometimes deliberate (an on-call
    raising retention during an incident), so auto-repair would undo human decisions silently.
    Instead a repair is an ordinary request: it needs the original's approvals, its spec is
    copied from the approved original so a client cannot change what was approved, and it is
    one-shot (Approved, then Repaired or RepairFailed). It is kept out of desired state and
    capacity accounting because it describes an action, not a second resource. Kafka repair is
    all-or-nothing and refuses what it cannot do safely: partitions cannot shrink and a
    replication change needs a reassignment, so those need a human with a runbook.

13. **Revocation is a list checked on every request, not shorter tokens.** Tokens already last at
    most 24 hours, but a leaked admin token for a day is too long. Each token has a unique id, and
    a revocation names either that id or a subject plus a cutoff time (tokens issued up to then
    are dead, later ones are fine). Entries are kept only as long as a covered token could live,
    so the list stays tiny. The list lives in Postgres so replicas agree, and each replica keeps
    an in-memory copy refreshed every few seconds, so authentication never waits on the database.
    The cost is a lag of at most one refresh on other replicas; the alternative, a database read
    per request, was rejected. If the list cannot be loaded at startup the server refuses to
    start rather than assume nothing is revoked, and a failed refresh keeps the last list.

## Findings from the tests

**Fairness.** The first version of the fairness test asserted that max-min always has a higher Jain's index
(over grant/demand) than first-come-first-served. rapid produced a counterexample. Max-min
equalizes absolute grants, not ratios. The property that does hold is that the worst-off tenant
is never worse off than under FCFS, and that is what the test now asserts. The Jain index is
reported as a metric, not a guarantee.

14. **The console stays plain HTML, CSS and JavaScript, with no build step.** A framework (React,
    Svelte, Next.js) would bring a Node toolchain and hundreds of npm packages into a project
    whose release is one static Go binary, and the console's strict policy (no inline script, no
    third-party origin, one same-origin script) is easy to keep only because there is nothing to
    bundle. The console is a small operator tool of three views, not a product surface. Quality
    comes from tests instead: the contrast test, the "no innerHTML" test, and a syntax check of the
    script. Revisit if the console grows past what one script file can hold, or needs a
    component library for a second audience.
15. **The AI sits at the edge and never decides.** Agents get typed tools (`mcpserver`) that can
    read, plan and propose. Approval, policy, quota, capacity and apply stay deterministic code
    and humans, so a hijacked or mistaken agent can do no more than its role allows and can never
    finish a change alone. Every agent-facing string that came from a user is returned in an
    `untrusted_` field. The MCP server checks its token again before every call. An opt-in
    language-model assistant in the console is suggest-only: it drafts and checks, a person submits (see `ASSISTANT.md`).

**Kafka idempotence.** The unit tests used a fake admin that treated "topic already exists" as
success. The real client returns that condition as the error value rather than inside the
response, so a second apply failed against a real broker. Only the CI integration job could
show this, which is the reason the adapter keeps a real-service test beside its fake-based ones.
