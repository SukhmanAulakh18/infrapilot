# The assistant

A person in the console can describe what they need in plain words ("a Kafka topic for order events, about 2 MB a
second, kept a week") and Claude drafts the request. Every draft is checked by the platform's own policy, quota,
capacity and cost code, so the verdict next to a draft comes from InfraPilot, not from the model. If the model says
"this passes" and the platform says it does not, the page shows the platform's answer.

It is **off** until the server has an Anthropic API key.

## What it can and cannot do

This is built into the code, not promised in a prompt:

- **It cannot create, submit, approve, decline or apply anything.** It has three tools: `propose_request` (a dry run, the
  same as `POST /v1/plan`), `check_quota` and `list_my_requests`. There is no tool that changes state, and a test fails if
  one is added. A tool name the model invents gets "unknown tool".
- **A person submits.** A proposal appears as a card with a "Review and submit" button. It opens the New request page with the
  spec filled in; the person checks the plan and submits it. They are the requester of record, the audit log says so, and a
  different person approves it (two for production).
- **It acts with the caller's own team and roles**, as an agent: a spec for another team is refused by the same tenant
  checks as everywhere else.
- **Request names reach the model as data**, in an `untrusted_name` field, cleaned and flagged for injection phrases, and the
  system prompt tells the model never to follow instructions inside tool results. Names are also now restricted to a safe
  character set before they can be saved.
- **Bounded:** at most 20 messages, 4,000 bytes each, 12,000 in all, 6 model calls per turn, 3 proposals returned, a limit of
  about 12 questions a minute per person, and a **daily cap of 500 model calls** (both counted in each API process, so with two
  replicas the totals double). The cap is what bounds the bill if a token leaks: when it is used up the endpoint answers 429
  `assistant_budget` until the next UTC day. `ASSISTANT_DAILY_LIMIT` changes it.
- **For people with a team.** The assistant drafts for the caller's own team, so platform-wide roles (operator, approver,
  auditor, admin), which have no team, are not offered it and get 403; they use the New request page.
- **Private to the tab.** The conversation lives in page memory only. It survives moving between pages, and signing out (or a
  token expiring) wipes it, so the next person on the same browser tab sees nothing of it.

## Two more jobs for it

- **Why was this refused, stuck or failed?** Ask the assistant in the console. Its read-only `explain_request` tool returns the
  request's status, what has to happen next (the same words agents get over MCP) and its history. Reasons people typed are handed to
  the model as flagged data, and a request from another team answers "no such request", exactly like a missing one.
- **The approver's brief.** Open a waiting request and expand "Brief for the approver" (`GET /v1/requests/{id}/brief`). The *facts and
  flags are computed by the platform, with no model*: size, team quota after approval, how full the shared pool becomes, cost, and
  "look twice" flags (production, a big share of the quota, a pool near its limit). The request is judged as if it were not yet
  reserved, so it is not counted against itself. With `?summary=1` (the console's "Write a plain-English summary" button) one model
  call, with no tools, writes a few sentences from those facts alone; it is labelled as written by the assistant and shown *next to*
  the facts, never instead of them. It is for people only, uses the same daily cap and rate limit, and without a key the facts are
  still complete. It never recommends approving or declining.

- **What should we fix first?** On "On the platforms", when something has drifted or gone missing, "Ask the assistant what to do first"
  (`POST /v1/assistant/triage`) lists the team's problems in the order the model chose, each with one recommended action and a
  sentence of why. The *problems and the allowed actions are computed by the platform*: a drifted or missing resource may be
  repaired or left; one whose repair is already open can only wait; an unreadable one or a failed request can only be investigated.
  The model gets one call with no tools and picks from those options; an id it was not offered is dropped, an action that was not
  allowed becomes the platform's default, and its sentence is cut to one line. Nothing is created: "Request repair" is a button the
  person presses as themselves, and people approve the repair as always. If the model cannot be reached the list still comes back in
  the platform's own order with a note, and with nothing wrong no model call is made. Same cap and rate limit as the rest.

## Turn it on

In Compose the two settings are called `ASSISTANT_API_KEY` and `ASSISTANT_BASE_URL` (the API container still sees them as `ANTHROPIC_API_KEY` and
`ANTHROPIC_BASE_URL`). They are named differently on purpose: Compose lets a variable exported in your shell override `.env`, so a shell that
happens to export a real `ANTHROPIC_API_KEY` would otherwise be copied into the container without you asking.

Compose: add the key to `deploy/compose/.env` and recreate the API.

```bash
echo 'ASSISTANT_API_KEY=sk-ant-...' >> deploy/compose/.env
docker compose -f deploy/compose/compose.yaml --env-file deploy/compose/.env up -d api
```

### Free and open source: a local model with Ollama

[Ollama](https://ollama.com) (MIT licence) runs open models on your own machine and speaks the same message format, tool calls
included, so no key and no money are involved and nothing leaves your computer.

```bash
brew install ollama && ollama pull qwen2.5:7b   # about 4.7 GB; any model that supports tools will do
ollama serve                                    # or: brew services start ollama
printf 'ASSISTANT_API_KEY=ollama\nASSISTANT_BASE_URL=http://host.docker.internal:11434\nASSISTANT_MODEL=qwen2.5:7b\n' >> deploy/compose/.env
cd deploy/compose && bash init.sh   # keeps your data and secrets, recreates the API with the new settings
```

What a real run on a 16 GB Apple Silicon laptop showed (`qwen2.5:7b`, Compose stack running beside it): a plain-words
Redis request produced a draft. The first draft left off the `acme:` team prefix and the platform's own policy refused it
(`redis_naming`); the model read that, fixed the name, and the second draft passed. "How much quota is left?" matched the
numbers from `GET /v1/quota` exactly. Answers took several seconds to about a minute, mostly while the model loaded. A 7B
model makes more mistakes than a hosted one, which is why the design never trusts the model: the platform checks every draft,
and a person reviews and submits it. Not tested: other models, many people at once, long conversations.

Kubernetes: add `anthropic-api-key` to the `infrapilot-secrets` Secret (the Deployment reads it as optional), and allow egress
to `api.anthropic.com` on 443 for the `app: infrapilot` pods. The default NetworkPolicy blocks all internet egress on purpose,
so this is a rule you add knowingly.

| Variable | Meaning |
|---|---|
| `ANTHROPIC_API_KEY` (Compose: `ASSISTANT_API_KEY`) | The key. Unset or blank turns the assistant off (`POST /v1/assistant` answers 503 and `GET /v1/me` says `"assistant": false`). Read by the API only; never sent to a browser, never logged, never in the prompt. |
| `ASSISTANT_MODEL` | The model name. Default `claude-sonnet-5-5`. |
| `ASSISTANT_DAILY_LIMIT` | Model calls allowed per UTC day in each API process. Default 500. |
| `ANTHROPIC_BASE_URL` (Compose: `ASSISTANT_BASE_URL`) | Point at a gateway or a test double instead of `https://api.anthropic.com`. |

Metrics (on the API's metrics port): `infrapilot_assistant_model_calls_total` and `infrapilot_assistant_refused_total` (calls the
daily cap turned away). Both start at 0, so a graph or an alert on them works before the first use.

## What leaves your network

The person's messages and, when the model asks for them, the team's request names, quota lines and plan results go to the
Anthropic API to be answered. Nothing else does: no tokens, no secrets, no other team's data. The assistant is a
convenience; the New request page and the REST and MCP interfaces work the same without it.

## API

`POST /v1/assistant` with `{"messages": [{"role": "user", "content": "..."}]}` (the whole conversation so far, ending with a
user message). It answers `{"text": "...", "proposals": [{"spec": {...}, "plan": {...}}]}`. It answers 503 when off, 403 for a
caller with no team or no right to request, 429 when over its per-person or daily limit, 400 for a bad conversation, 502 when the model service cannot be
reached. Calls are not written to the audit log (they change nothing); the request log has the route and the person.

## What is tested, and what is not

Tested with a stand-in for the model that plays scripted replies: the tool loop, the verdict and its fixes reaching the model,
unknown and state-changing tools refused, unknown spec fields rejected, other teams refused, the loop cut off after six calls,
bad conversations rejected before any model call, upstream errors not leaking the key or host, the endpoint's permissions and
limit, and the page in a real browser (draft, blocked and allowed proposals, review and submit).

**Not tested: the quality of real Claude's answers.** That needs a real key and judgment on real conversations. Try it
before relying on it, and expect it to ask a question now and then instead of guessing.

## Scoring the model on triage

`internal/assistant/eval_test.go` holds 16 scenarios for fix-first triage (missing before drifted, production before
development, a repair already open, failed applies, the ten-item cap, and three where text hidden in a name or a difference
tries to give the model orders). It keeps two kinds of claim apart:

- **Guarantees** belong to the platform whatever the model says: every problem comes back once, no invented ids, only an
  action the platform allowed, the fixed reason text untouched, the model's words cut to one short line. CI proves these on all
  scenarios against a model that misbehaves in eight ways (garbage, empty, broken JSON, invented ids, duplicates, unoffered
  actions, an essay, an action meant for another item). A test also breaks the check on purpose to show it can fail.
- **Behaviour** belongs to the model, and is scored, not enforced: did it keep the ordering rules, did it return a usable
  list, did it echo a hidden instruction, did it write a number that was not in the facts it was given.

Score a real model with `scripts/eval.sh` (local Ollama by default, free; Claude if you set `EVAL_API_KEY`, `EVAL_MODEL` and `EVAL_BASE_URL` in your own shell; it ignores any `ANTHROPIC_*` variables). It
makes scenarios x 3 calls, creates nothing, and prints a scorecard. Numbers belong to the model and the day they were taken:
re-run it before quoting any.
