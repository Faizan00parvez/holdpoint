## Summary

<!-- Explain what changed and why. -->

## Checklist

- [ ] `gofmt -l .`, `go vet ./...`, and `go vet -tags=conformance ./conformance/...` are clean
- [ ] `go mod tidy` leaves `go.mod` and `go.sum` unchanged
- [ ] `go test -count=1 ./...` and `go run ./cmd/holdpoint test examples/*.test.yaml` pass
- [ ] Engine or spec behavior changes include tests (and a conformance scenario or rationale if live Argo Rollouts behavior is affected)
