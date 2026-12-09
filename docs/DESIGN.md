# PlatformHub design decisions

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

## Finding from the tests

The first version of the fairness test asserted that max-min always has a higher Jain's index
(over grant/demand) than first-come-first-served. rapid produced a counterexample. Max-min
equalizes absolute grants, not ratios. The property that does hold is that the worst-off tenant
is never worse off than under FCFS, and that is what the test now asserts. The Jain index is
reported as a metric, not a guarantee. Report it that way in the README.
