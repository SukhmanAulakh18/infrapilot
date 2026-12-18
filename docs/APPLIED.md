# What "applied" means for each resource

When the reconciler logs "applied", it has done the following, and nothing more. In particular, **InfraPilot
creates credentials only for Redis, and only when a person on the team asks for one**: a Kafka ACL or an
Elasticsearch role is still done by your platform team, or by whatever you already use for that.

| Request | What the reconciler creates | What it does not do |
|---|---|---|
| Kafka topic | The topic, with the approved partitions, replication factor, `min.insync.replicas`, retention and cleanup policy. Drift in those settings is detected, and repair is approval-gated. | No ACLs or credentials. No quota on produce or consume rate. |
| Elasticsearch index | An index template for the name and for `<name>-*` (rollover and daily indices), with the approved shards, replicas and lifecycle policy. Indices created afterwards inherit it. The longest name wins where two requests overlap (`acme-logs` and `acme-logs-eu`). | No role or API key (`access_roles` in the request is recorded, not created). Existing indices keep their old settings. |
| Kubernetes namespace | A real namespace on the cluster, labelled as InfraPilot's, with a ResourceQuota (CPU, memory and pod count, requests and limits), a LimitRange (so a pod that names no size still starts and cannot exceed the quota), two NetworkPolicies (deny ingress, allow the namespace itself), the pod security level (baseline in dev, restricted in prod) and a RoleBinding that gives the team's group the built-in `edit` role in that namespace only. Applied with server-side apply, so a repeat changes nothing. Drift in all of those is detected, and repair is approval-gated. Retiring deletes the namespace, and **refuses while it holds PersistentVolumeClaims**. | Create workloads, Secrets or nodes. Touch a namespace it did not create: it refuses unless the namespace carries its label and the approved request's id. Replace your cluster's own network or admission policy. |
| Redis namespace | A bookkeeping record in the shared Redis (a hash at `ph:ns:<tenant>:<name>` holding the approved limits), with the same fencing as the others. Drift in that record is detected. When a person asks for a password (below), a real Redis ACL user. | **No memory cap or eviction policy on the real data**: Redis cannot give a user either. The record says what was approved and drift is reported; nothing enforces the limit. |

## A resource that was already there

InfraPilot only repairs and deletes what it created. Just before the reconciler first creates a resource it records that in Postgres (`resource_owner`).
If a request is approved for a name that already exists on the platform and has no such record (a topic someone made by hand, say), the reconciler
does **not** adopt it: the live view shows it as **unmanaged**, the reconciler logs a warning, and an approved repair for it is closed as refused, and an approved retirement closes the request (so its quota is freed) without deleting anything. The
resource is left exactly as it was. To bring it under InfraPilot on purpose, `POST /v1/requests/{id}/adopt`: it needs the same approvals as the original (two humans in prod), and approving it **writes nothing to the platform**, it only records that InfraPilot now manages the resource. Drift is then reported, and a repair (which would change it to the approved settings) is a separate request. Or remove it, or request a different name. The record is written before the create, so a crash between the two
leaves a record for something that does not exist yet, which the next pass simply creates. When this was added, every request already approved was marked as owned
(the migration cannot tell them apart), so only requests approved after the upgrade get the check. One narrow gap remains: a resource created by someone else in the instant between
the existence check and the create is still treated as created.

## Kubernetes namespaces: turning it on

A team asks for `k8s_namespace` with `cpu_cores`, `memory_gb` and `max_pods`. The name must be `<tenant>-<something>` (so one team cannot
take another's), a valid DNS label, never in `kube-*`. The tier caps (`max_k8s_cpu`, `max_k8s_memory_gb`, `max_k8s_pods` in the limits file)
say how much a team may ask for; a tier with no caps is simply not offered Kubernetes. The namespace's memory counts against the team's `k8s_gb`
quota and the cluster's `kubernetes` pool, and is priced as memory.

The backend is **off unless you ask for it**. Outside a cluster set `K8S_API_URL`, `K8S_TOKEN_FILE` and `K8S_CA_FILE` (and `K8S_TLS_SERVER_NAME` if you
reach the API by another name). Inside one, `kubectl apply -k deploy/kubernetes-backend` adds the role, mounts the service account's token for the
reconciler only, sets `K8S_BACKEND=1` and lets the reconciler reach the API server. The token is re-read from its file on every call, so rotation needs no restart. The backend refuses to start with an `http://` API address unless it points at this machine (a local `kubectl proxy`): the token is a cluster credential and is never sent across a network in the clear.

**The blast radius.** RBAC cannot grant "delete namespaces, but only ones InfraPilot made", so the role alone can delete any namespace. The role has no
wildcards, no Secrets, no pods, no nodes, and `bind` only on the built-in `edit` role (a test pins all of that). Two guards stand between it and your other
namespaces. The backend refuses to change or delete a namespace without InfraPilot's label and the approved request's id, deletes only the exact namespace
(by UID) it inspected, and refuses to retire one that holds PersistentVolumeClaims. And `deploy/kubernetes-backend/admission-policy.yaml` is a
ValidatingAdmissionPolicy (Kubernetes 1.30 or newer) that makes the API server refuse the reconciler's service account any change to a namespace, or to the quota,
limits, network policies or role bindings inside one, unless the namespace carries InfraPilot's label. The second guard holds even if the first has a bug:
the integration test sends the reconciler's own credential straight at the API to delete an unmanaged namespace and is refused. Without that policy (an older cluster)
you are back to the first guard only.

How it was checked: unit tests against a fake API (including that unmanaged namespaces get no write calls at all), and
`scripts/k8s-test.sh`, which runs the same backend against a real kind cluster: a pod that names no size starts under the defaults, the pod quota
refuses the next one, production refuses an unhardened pod, each hand-made change shows up as drift and one repair clears it all, and retirement waits
for stored data. That test needs a cluster, so it runs in its own `kubernetes` workflow on a kind cluster (single node, so it does not exercise multi-node scheduling).

## Redis access: a password shown once

On an approved Redis namespace's request page, a person on the owning team can press **Get a password** (`POST /v1/requests/{id}/access`).
Agents cannot: an agent may propose a request but never receives a credential.

- The server makes the password (32 random bytes), returns it in that one reply, and keeps only its SHA-256 hash in the
  `request_access` table. The hash is safe to store and to put on Redis because the password is long and random. The audit log records
  who asked and for which user, never the password.
- The reconciler then runs `ACL SETUSER ph-<request id> reset on #<hash> ~<prefix>* <commands> -@dangerous`: the user can touch only keys that start with the
  approved prefix (always the team's own, `acme:`), only the approved commands (read, write and PING when none were named), nothing in `@dangerous`
  (`FLUSHALL`, `KEYS`, `CONFIG`, `DEBUG`, `SHUTDOWN`, `ACL`...), and no pub/sub channels. The change and the fencing check are one transaction, so a superseded reconciler cannot change it.
- The request page says "pending" until the reconciler has done it (a pass or two), then "ready". Asking again replaces the
  password; the old one stops working once the new one is applied.
- Drift: if the user is changed by hand (keys widened, disabled, a different password) the live view reports it, and an approved repair puts it back.
  Retiring the namespace deletes the user. It does not delete keys the team stored.
- **If the password is lost it cannot be shown again**: replace it.
- **Your Redis must not leave the `default` user open.** Redis's built-in `default` user has all access and, unless you set a password for it,
  no password. The team's user only limits what that user can do; it does not close the other doors. Give `default` a password and set the same `REDIS_PASSWORD` on the API and the reconciler (they connect as `default`) before putting real data on a shared Redis. The local Compose stack leaves it open for convenience.

What is enforced today is the request side: who may ask, policy limits, quotas, capacity, approvals and the audit trail.
