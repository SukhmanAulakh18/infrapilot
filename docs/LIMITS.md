# Limits: tiers, quotas, capacity and prices

These are the numbers only an operator can know. They used to be hard-coded placeholders, and the
server never set cluster capacity at all, so in production **no capacity check ran**. They now come
from one JSON file, `LIMITS_FILE`, read by both the API and the reconciler.

```bash
LIMITS_FILE=deploy/examples/limits.json ./infrapilot
```

[deploy/examples/limits.json](../deploy/examples/limits.json) is a complete, warning-free example.
**Its numbers are illustrative, not recommendations**: measure your own clusters.

| Section | Meaning |
|---|---|
| `watermark` | Refuse to plan past this utilisation, in (0, 1]. |
| `cluster.<backend>.capacity_gb` / `used_gb` | Pool size and what is already used. `0` capacity means that backend is not capacity-checked. |
| `tiers.<name>.max_*` | Per-resource caps the policy engine enforces (partitions, retention days, Redis memory, and for Kubernetes namespaces `max_k8s_cpu`, `max_k8s_memory_gb`, `max_k8s_pods`; a tier with none is not offered Kubernetes). For Kubernetes the pool and the quota (`k8s_gb`) are memory in GB. |
| `tiers.<name>.weight` | Max-min fair-share weight under contention. Must be positive. |
| `tiers.<name>.quota` | Per-tenant total footprint in GB per backend. `0` means unlimited. |
| `prices` | Unit prices for the cost **showback** (not billing). |

The shipped example files and the Kubernetes ConfigMap carry `"illustrative": true`. While it is there, the API and
the reconciler log a warning at startup and the Operations page shows a notice, so example capacity numbers are not
mistaken for measurements. Delete the line once the numbers are yours.

## What the server does with it
- **Strict parse.** Unknown fields and trailing data are errors, so a typo such as `storage_gb_mnth`
  cannot silently fall back to a default.
- **Validated before serving.** Every problem is reported in one error (watermark out of range,
  zero weight, negative quota or price, `used_gb` above `capacity_gb`, no tiers). On any error the
  process exits. It never falls back to defaults, because a file you meant to apply but didn't is
  worse than a crash.
- **Warnings at startup.** A backend with no capacity (not checked) and a quota larger than the
  whole cluster (it can never bind) are logged, not refused.
- **Same file for the reconciler.** It re-checks policy before applying, so it must judge a request
  by the tiers the API approved it under.
- Without `LIMITS_FILE`, the old illustrative defaults apply and a warning says so.

## Limits of this
- `used_gb` is **static**. It is whatever the file says until someone updates it, so capacity
  checks are only as accurate as that number. Live usage from the clusters is not built.
- Changing the file needs a restart of every replica. A replica running the old file and one running
  the new one will disagree until the roll finishes.
- The manifests mount `deploy/k8s/limits-configmap.yaml` into both Deployments at
  `/etc/infrapilot/limits.json` (a test parses it with the real loader and checks the mounts). Its
  numbers are the illustrative example's: **replace them before relying on capacity checks.**
  Editing the ConfigMap does not restart pods; roll both Deployments.
- A tenant whose tier is not in the file can no longer submit (`unknown_tier`). Check the file covers
  every tier your tenants use before rolling it out.
