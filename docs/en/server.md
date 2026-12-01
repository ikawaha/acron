# On a server

This is for acron on a server of a team, behind a proxy that ends TLS (such as an ALB), used by several people and clients. Nothing changes when you use it on your own machine.

```yaml
# ~/.acron/config.yaml
server:
  url: https://acron.example.internal   # the URL that people and clients connect to (the URL of the proxy)
```

- Only when you write `server.url`, can you use an address that is not loopback (such as `0.0.0.0:7319`) for `ACRON_ADDR`. acron itself stays HTTP, so end TLS at the proxy, and let only the proxy reach the port of acron (with a security group and the like).
- acron accepts requests to the host of `server.url`, and operations from the dashboard of that origin. With `https`, the cookie of the dashboard is sent only over HTTPS (`Secure`).
- **API keys**: give clients (monitoring agents, CI and the like) a key with a role. You create keys from the socket, on the machine of the daemon.

  ```sh
  acron token create -role read monitor   # view only. The key is shown only this once
  acron token create -role write ci       # can create, change and run too
  acron token ls                          # the name, the role, the time it was made, the time it was last used
  acron token rm monitor                  # revoke it
  ```

  A client calls REST and MCP (`POST /mcp`) with `Authorization: Bearer <key>`. For Claude Code: `claude mcp add --transport http acron https://acron.example.internal/mcp --header "Authorization: Bearer <key>"`. The DB keeps only the hash of the key.
- **Roles**: `read` is view only (lists, details, logs, the history of runs, the queue, the timeline, events, groups, the status and the preview of schedules; the MCP tools are the read-only ones). `write` can also create, change, delete, run, rerun, stop, pause, resume, reset items and dry run (it runs the check). A request that changes something with a `read` key gets 403.
- The `token` in the data directory, the login of `acron ui` and the socket (the CLI on the same machine) can still do everything (`write`).
- **Login of people (AWS ALB)**: acron accepts a person who logged in with the OIDC authentication of the ALB (Google Workspace and the like), by the signed identity that the ALB passes (the JWT in `x-amzn-oidc-data`). acron checks the signature (the public key of the ALB, which it gets by key ID from the URL of the region and remembers), the ALB that signed it (`server.alb.signer`) and the expiry, and takes the e-mail address in the JWT as the identity. A fake header that did not come through the ALB does not get in. Add the `email` scope to the OIDC of the ALB.

  ```yaml
  server:
    url: https://acron.example.internal
    alb:
      region: ap-northeast-1
      signer: arn:aws:elasticloadbalancing:ap-northeast-1:123456789012:loadbalancer/app/acron/abc123
    users:
      write: [alice@example.com, bob@example.com]   # people who can operate too
      read: ["*@example.com"]                        # people who can only view (*@domain is anyone of that domain)
  ```

  - The permission is `write` if the person matches the `write` list, `read` if not but matches the `read` list, and neither means no entry (403). After you change the lists, run `acron restart`.
  - The dashboard of a `read` person has no buttons that operate (Run now, Pause, Edit, Delete, operations on many jobs and the like). The API refuses too. The header shows the person and the permission ("can operate", "read only"). Logging out is done on the ALB side.
  - A request from a browser that changes something needs the header of the dashboard (`X-Acron-Request`) and the origin of `server.url`.
  - Separate the entrance for people (with the OIDC of the ALB) from the entrance for clients with API keys (no authentication on the ALB; acron checks the key) with rules or host names of the ALB. A request with neither an identity nor a key is refused.
- **Record of operations (audit)**: acron records operations that change something and operations that run something: who (the e-mail address of a person from the ALB, the name of an API key, the token, the login of `acron ui`, the CLI on this machine), what (a name such as `run_job`, `pause_job` and `create_key`), on which (`job:<name>`, `group:<name>`, `key:<name>`), when, and how it ended (the HTTP status; a 403 refused for lack of permission too). Operations that only view are not recorded. The latest 10000 are kept, and you can see them with `acron audit [-job name | -group name] [-n 50]`, "Operations" in the detail of a job (the latest 10) and `GET /audit?target=job:<name>&limit=50`. They are also written in the log of the daemon (and the log of OTel) as `audit` lines. They are recorded when it is not in server mode too.

## Health checks

Even when the daemon runs, jobs do not start if the scheduler has stopped. To notice that, acron watches the scheduler.

- Each time the scheduler checks the jobs and the queue (every 30 seconds, and when it is woken up), it remembers that time. If 2 minutes or more have passed since the last check, it counts as stopped. The time the machine slept is not counted (the clock of the scheduler stops while it sleeps too).
- `scheduler_checked_at` in `GET /api/status` is the time of the last check. When it has stopped, `warnings` has `scheduler_stalled`, the dashboard shows a red frame at the top, and `acron status` shows a warning. Restart with `acron restart`.
- `GET /healthz` (TCP and the socket) can be read without the token. When all is well, it returns 200 and `ok`. When not, it returns 503 and only a one-word reason (`scheduler_stalled`, `database_unavailable`). It does not return names of jobs or the like.
- The exit code of `acron status` is 0 when all is well, 1 when it cannot reach the daemon, and 2 when the daemon answers but is not working (the scheduler has stopped, or it cannot tell its status). For example, another cron can watch with `acron status >/dev/null || notify`.
- acron does not restart itself when it stops (no watchdog).
