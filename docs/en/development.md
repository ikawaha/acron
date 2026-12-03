# Development

The design is in `design/` (Goa + Goa-AI). Generate the code again after a change. Do not edit `gen/` by hand.

```sh
go run goa.design/goa/v3/cmd/goa gen github.com/ikawaha/acron/design
go test ./...
```

## Permissions

The REST API and the MCP tools go through the same Goa endpoints. The role is checked there, on the request as Goa decoded it (the interceptors of `design/jobs.go`).

- Give each method one of `ServerInterceptor(ReadAccess)` and `ServerInterceptor(WriteAccess)`: `ReadAccess` for a method that changes nothing and runs nothing, `WriteAccess` for the others (the role `read` cannot call them). New methods too.
- For a method with `WriteAccess`, add the name of its operation for the record of operations to `actions` in `internal/server/access.go` (the name of its MCP tool).
- `TestAccessOfMethods` tells of an interceptor left out, a name missing from `actions`, and a method that does not agree with the `ReadOnlyHint` of its MCP tool.
- `/whoami` and `/audit` are the `daemon` service (`design/daemon.go`), which `internal/server` serves: identities and the record of operations belong to the server, so they are apart from the jobs service. Both only read, with `ReadAccess` (`TestDaemonAccess`).
- Who sent a request (its identity) is decided by `guard` of `internal/server` (the socket, sessions, the ALB, API keys, OAuth). The interceptors only look at the role of the identity `guard` put in the context.
