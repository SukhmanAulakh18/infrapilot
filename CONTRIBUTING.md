# Contributing

InfraPilot is a control plane, so a change is judged first on whether it can let something through that should have been refused. Read [docs/DESIGN.md](docs/DESIGN.md) and [SECURITY.md](SECURITY.md) before touching authentication, policy, approvals, the reconciler or the audit chain.

## Run the checks

```bash
go vet ./...
go test -race -count=1 ./...                 # unit tests, no services needed
go test -p 1 -race -count=1 -tags integration ./internal/e2e/...   # needs Postgres, Redis, Kafka, Elasticsearch (deploy/compose)
scripts/walkthrough.sh                        # the whole story against a running stack
```

CI runs the same, plus `govulncheck`, Semgrep, a Trivy gate on the images and a deploy-manifest check. A pull request needs all of them green.

## Ground rules

- **A safety rule needs a test that fails without it.** If a change adds or relaxes a rule (who may approve, what is refused, what the reconciler may apply), the test comes in the same commit. [docs/STATUS.md](docs/STATUS.md) lists what each guarantee is checked by.
- **No colours or fonts outside `internal/console/web/tokens.css`.** A test rejects literal colours, and another checks contrast in both themes.
- **Say what was not tested.** Update [docs/STATUS.md](docs/STATUS.md) and the README counts when tests are added or removed.
- **Secrets never reach logs, audit entries or metrics.** Redis passwords are shown once and stored only as a hash.
- **Pinned supply chain.** Base images and actions are digest-pinned; Dependabot proposes bumps and CI gates them. Releases follow [docs/RELEASING.md](docs/RELEASING.md).

## Commits and pull requests

Use `type(scope): imperative summary` (`feat`, `fix`, `docs`, `test`, `chore`, `refactor`) with a short body that says why. Keep each commit to one change that builds and passes on its own. Describe in the pull request what you ran and what you could not.

## Reporting a vulnerability

Do not open a public issue. Follow [SECURITY.md](SECURITY.md).
