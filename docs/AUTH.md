# Signing in with your company login (OIDC)

InfraPilot accepts RS256 tokens from an identity provider such as Okta, Entra ID, Keycloak, Auth0 or
Google Workspace. It reads the provider's public keys from its JWKS address and turns the groups in the
token into InfraPilot roles. People keep the login they already have, and offboarding in the provider
takes effect when their token expires (24 hours at most; most providers use about an hour).

What this does **not** do: the console still asks you to paste a token. There is no browser redirect
login yet. People get a token from the provider (its CLI, or a device-code or service flow) and paste it,
and agents and scripts send it as a bearer token. The redirect flow is on the roadmap.

## Turn it on

Set these on the API (and on `infrapilot-mcp` if agents use the same provider). Use **exactly one** of
`INFRAPILOT_OIDC_JWKS`, `INFRAPILOT_JWKS`, `INFRAPILOT_PUBLIC_KEY` or `INFRAPILOT_SECRET`; the server
refuses to start with more than one.

| Variable | Required | Meaning |
|---|---|---|
| `INFRAPILOT_OIDC_JWKS` | yes | The provider's JWKS URL, which must be `https://` (plain http is refused except to this machine, and a redirect to http is refused), or a file path. Re-read every minute (`INFRAPILOT_JWKS_REFRESH`) so key rotation needs no restart. |
| `INFRAPILOT_OIDC_ISSUER` | yes | The exact `iss` value in its tokens, including any trailing slash. |
| `INFRAPILOT_OIDC_AUDIENCE` | yes | The value `aud` must contain (a string or a list). Create an application in the provider for InfraPilot and use its client id or API identifier. |
| `INFRAPILOT_OIDC_ROLE_MAP` | yes | `group=role,group2=role2`. A group that is not listed grants nothing. Roles: `tenant-viewer`, `tenant-developer`, `tenant-admin`, `platform-operator`, `platform-approver`, `auditor`, `admin`. |
| `INFRAPILOT_OIDC_ROLES_CLAIM` | no | Claim holding group names (a string or a list). Default `groups`. |
| `INFRAPILOT_OIDC_TENANT_CLAIM` | no | Claim holding the person's team id: 1 to 32 lowercase letters or digits, the same rule as tenant ids. A token whose team does not match is refused (an empty console would hide the problem). No claim means no team, which suits platform roles. |
| `INFRAPILOT_OIDC_SUBJECT_CLAIM` | no | Claim used as the name in the audit log. Default `sub`; `email` reads better. |
| `INFRAPILOT_OIDC_KIND_CLAIM` | no | Claim saying `human`, `agent` or `service`. Default everyone is `human`. An `agent` can never approve whatever its groups say. |
| `INFRAPILOT_OIDC_AGENT_GROUPS` | no | Comma-separated groups whose members are agents, whatever the kind claim says. **Set this if bots or service accounts sign in through the same provider**: without it they count as humans, and the only thing stopping them from approving is that you never mapped an approver group to them. |
| `INFRAPILOT_OIDC_ENVS_CLAIM` | no | Claim listing `dev` and/or `prod`. Default both: roles decide what a person may do, this only narrows where. |

Example, for a provider that puts group names in `groups`:

```bash
INFRAPILOT_OIDC_JWKS=https://login.example.com/oauth2/v1/keys
INFRAPILOT_OIDC_ISSUER=https://login.example.com/
INFRAPILOT_OIDC_AUDIENCE=infrapilot
INFRAPILOT_OIDC_ROLE_MAP='platform-approvers=platform-approver,platform-team=platform-operator,acme-devs=tenant-developer,sec-audit=auditor'
INFRAPILOT_OIDC_TENANT_CLAIM=team
INFRAPILOT_OIDC_SUBJECT_CLAIM=email
```

Group names or ids must be what appears in the token. Entra ID, for example, puts group object ids
(GUIDs) in `groups`, so the map uses those, or use app roles with `INFRAPILOT_OIDC_ROLES_CLAIM=roles`.
Claims are read at the top level of the token only. If your provider nests them (Keycloak's
`realm_access.roles`), add a mapper in the provider that puts them at the top level.

`infrapilot-mcp` is always treated as an agent, whatever kind its token claims: it only offers read, propose and
capacity tools, so it never needs more.

## What is checked

- The signature (RS256, keys of 2048 bits or more, exponent 65537 or larger) against a key whose `kid`
  is in the provider's key set. Any other algorithm, including `none` and HS256, is refused. A key set
  that is empty or fails to load never replaces the last good one.
- `iss` equals the configured issuer, and `aud` contains the configured audience.
- `exp` is in the future, `iat` is present and not in the future, and the lifetime is at most 24 hours.
- A token with no usable subject is refused. If the provider sends no `jti`, a stable id is derived from
  the token, so revocation (`POST /v1/tokens/revoke`) still works, by id or by person.

A person who signs in but belongs to no mapped group is accepted and can see almost nothing: the console
says so on the Requests page.

## Limits

- Group membership is as of when the token was issued. Removing someone from a group stops working at
  their next token, or at once if an admin revokes them in InfraPilot.
- Tokens from the provider's own UI, ID tokens and access tokens differ by provider. Use the one whose
  `aud` is your InfraPilot application.
