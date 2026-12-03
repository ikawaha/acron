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
- `/local/*` (API keys, revoking OAuth, login codes, ending all logins, stopping) is the `local` service (`design/local.go`), which `internal/server` serves on a mux of the socket only, never on TCP. Each method has the interceptor `LocalAccess`, which refuses an identity that is not the socket and names the operations that change something for the record (`TestLocalAccess`, `TestLocalNotOnTCP`). It is neither an MCP tool nor in the OpenAPI description. The CLI calls it with the generated client (`newLocalClient`).
- `/whoami` is the `daemon` service (`design/daemon.go`), which `internal/server` serves: identities belong to the server, so it is apart from the jobs service. It only reads, with `ReadAccess` (`TestDaemonAccess`). `/audit` is `audit` of the jobs service (the MCP tool `list_audit`): the MCP of goa-ai is one per service, so a method that is a tool goes in the jobs service.
- Who sent a request (its identity) is decided by `guard` of `internal/server` (the socket, sessions, the ALB, API keys, OAuth). The interceptors only look at the role of the identity `guard` put in the context.
