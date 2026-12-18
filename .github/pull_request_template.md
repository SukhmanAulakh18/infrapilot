## What changed and why

## Safety
- [ ] No rule about who may approve, what is refused, or what the reconciler applies was relaxed, or a test covers the change
- [ ] No secret can reach a log, audit entry or metric

## Checked
- [ ] `go vet ./...` and `go test -race -count=1 ./...`
- [ ] Docs and `docs/STATUS.md` updated where behaviour or test counts changed

## Not tested
