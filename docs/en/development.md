# Development

The design is in `design/` (Goa + Goa-AI). Generate the code again after a change. Do not edit `gen/` by hand.

```sh
go run goa.design/goa/v3/cmd/goa gen github.com/ikawaha/acron/design
go test ./...
```

## In-Process DST (detest)

The concurrency of the scheduler is tested with In-Process DST (deterministic simulation testing) by [detest](https://github.com/k1LoW/detest). It runs the real code inside `go test`, replaces the mutex of the scheduler with a simulated one, tries the orders of goroutines systematically within bounds, and checks the invariants each time. Every run can be reproduced exactly.

- The tests are in a separate module, `dst/` (`replace github.com/ikawaha/acron => ../`). Only this module depends on detest, and it is not in the `go.mod` of the root. `go test ./...` in the root does not enter `dst/` either
- The tests have the build tag `detest`

```sh
cd dst && go test -tags detest -p 1 ./...
```

- The search changes the order only where the lock of the scheduler is taken (replaced with `scheduler.WithLocks`). detest cannot handle SQLite, so its statements run as they are, one at a time. Interruptions between SQLite statements and data races in memory (the job of `go test -race`) are not covered
- When a violation is found, `DETEST_REPLAY=...` reproduces the same order
- The skill of detest for agents is in `.claude/skills/detest/` (update it with `gh skill update`)
