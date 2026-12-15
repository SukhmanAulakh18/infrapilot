# Using InfraPilot from an AI agent

InfraPilot's agent door is an [MCP](https://modelcontextprotocol.io) server. An agent such as
Claude can look things up, check a plan and propose a change. It cannot approve or apply one:
there is no such tool, a test pins the list, and agent tokens cannot hold those permissions.

## What the agent can do

| Tool | What it is for |
|---|---|
| `list_my_resources` | See your team's requests and resources |
| `check_quota` | See your tier's limits and how much is used |
| `check_backend` | See which of your team's approved resources match, drifted from, or are missing on the platform |
| `plan_request` | Dry run: would policy allow this, and how many approvals would it need |
| `explain_denial` | Turn a refusal into concrete fixes |
| `forecast_capacity` | Time to run out of room (platform operators only) |
| `submit_request` | Queue a request. A person still has to approve it |
| `request_repair` | Propose putting a drifted resource back to its approved settings |
| `plan_retire` | Dry run of deleting an approved resource: what goes, what stays, what it frees |
| `request_retire` | Propose deleting it (id plus its exact name). A person still has to approve it |
| `request_status` | Where a request is and who has to act next |
| `request_history` | What happened to a request, in order |

Text that came from users (resource names, details) comes back in fields named `untrusted_*`,
cleaned and flagged, so an agent can treat it as data and not as instructions.

Names are also refused at the door. A Redis name may only hold letters, digits and `. _ : -` after the
team prefix (and one trailing `*`), and Kafka and Elasticsearch names follow strict patterns, so a name
cannot be a sentence such as "ignore previous instructions". The flag above is the second line of defence,
for text that is free-form by nature, such as a decline reason.

For people rather than agents, the console has an opt-in [assistant](ASSISTANT.md) that uses the same agent-only
rules: it can draft and check, and a person submits.

## Connect an agent

Build the server and give it a token for the agent's identity. The token is checked again before
every tool call, so it stops working when it expires or is revoked.

```bash
go build -o infrapilot-mcp ./cmd/infrapilot-mcp
# A development token for an agent that works for team acme:
TOKEN=$(go run ./cmd/infrapilot-token -kind agent -sub agent-bot -roles tenant-developer -tenant acme)

# Claude Code, using the same database as the API:
claude mcp add infrapilot \
  -e INFRAPILOT_TOKEN="$TOKEN" -e INFRAPILOT_PUBLIC_KEY="$INFRAPILOT_PUBLIC_KEY" \
  -e DATABASE_URL="$DATABASE_URL" -- ./infrapilot-mcp
```

Without `DATABASE_URL` the server runs on an empty in-memory demo and says so on standard error.

## What it looks like

This is real output from the server, for an agent that proposed a production topic with a
replication factor of 2. The agent asked `explain_denial` and got:

```json
{
  "decision": {
    "allowed": false,
    "violations": [
      {
        "code": "kafka_replication",
        "fix": "set replication factor to 3",
        "message": "prod replication factor is 2, minimum is 3"
      }
    ]
  },
  "required_approvals": 2
}
```

The agent can fix the spec and call `plan_request` again, then `submit_request`. After that it
waits: two different people have to approve a production request.

## Why it is built this way

An agent can be wrong or be tricked by text it reads. So the model never decides anything that
matters. Policy, quota, capacity and approval are ordinary code and people. What an agent gets is
speed (it can look things up, plan and draft without waiting for anyone) and safety (the worst a
hijacked agent can do is propose something that a person then declines).
