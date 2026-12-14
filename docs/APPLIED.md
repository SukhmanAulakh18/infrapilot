# What "applied" means for each resource

When the reconciler logs "applied", it has done the following, and nothing more. In particular, **InfraPilot
does not create credentials for any resource yet**: giving a team a way in (a Kafka ACL, an Elasticsearch role, a
Redis user) is still done by your platform team, or by whatever you already use for that.

| Request | What the reconciler creates | What it does not do |
|---|---|---|
| Kafka topic | The topic, with the approved partitions, replication factor, `min.insync.replicas`, retention and cleanup policy. Drift in those settings is detected, and repair is approval-gated. | No ACLs or credentials. No quota on produce or consume rate. |
| Elasticsearch index | An index template for the name and for `<name>-*` (rollover and daily indices), with the approved shards, replicas and lifecycle policy. Indices created afterwards inherit it. The longest name wins where two requests overlap (`acme-logs` and `acme-logs-eu`). | No role or API key (`access_roles` in the request is recorded, not created). Existing indices keep their old settings. |
| Redis namespace | A bookkeeping record in the shared Redis (a hash at `ph:ns:<tenant>:<name>` holding the approved limits), with the same fencing as the others. Drift in that record is detected. | **No Redis user, password or key-prefix restriction, and no memory cap or eviction policy on the real data.** The record says what was approved; nothing enforces it. |

So for Redis, "applied" means "registered and audited", not "usable and limited". Until ACL users are created, treat the
namespace as an approved claim that your platform team turns into a real user (`ACL SETUSER <name> on >... ~<prefix>* +...`).

What is enforced today is the request side: who may ask, policy limits, quotas, capacity, approvals and the audit trail.

## Next step (not built)

Create a Redis ACL user limited to the approved prefix and commands, generate its password, and hand it to the team
through a Kubernetes Secret or a secret manager. The open decision is how the password reaches the team; see the
[roadmap](ROADMAP.md).
