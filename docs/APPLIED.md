# What "applied" means for each resource

When the reconciler logs "applied", it has done the following, and nothing more. In particular, **InfraPilot
creates credentials only for Redis, and only when a person on the team asks for one**: a Kafka ACL or an
Elasticsearch role is still done by your platform team, or by whatever you already use for that.

| Request | What the reconciler creates | What it does not do |
|---|---|---|
| Kafka topic | The topic, with the approved partitions, replication factor, `min.insync.replicas`, retention and cleanup policy. Drift in those settings is detected, and repair is approval-gated. | No ACLs or credentials. No quota on produce or consume rate. |
| Elasticsearch index | An index template for the name and for `<name>-*` (rollover and daily indices), with the approved shards, replicas and lifecycle policy. Indices created afterwards inherit it. The longest name wins where two requests overlap (`acme-logs` and `acme-logs-eu`). | No role or API key (`access_roles` in the request is recorded, not created). Existing indices keep their old settings. |
| Redis namespace | A bookkeeping record in the shared Redis (a hash at `ph:ns:<tenant>:<name>` holding the approved limits), with the same fencing as the others. Drift in that record is detected. When a person asks for a password (below), a real Redis ACL user. | **No memory cap or eviction policy on the real data**: Redis cannot give a user either. The record says what was approved and drift is reported; nothing enforces the limit. |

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
