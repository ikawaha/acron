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
- The socket (the CLI and the MCP relay on the same machine) and the login of `acron ui` can do everything (`write`). The `token` in the data directory is for this machine only; TCP does not take it.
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
  - A person whose e-mail address the provider did not verify (`email_verified` false in the JWT) is refused (401), as the permissions go by the address (and `*@domain`). For the same reason, an address with characters not ASCII is refused, and cannot be written in `server.users`: upper and lower case are the same in ASCII only, or the sign of Kelvin (U+212A) would be `k`, and the address of another person would match the lists.
  - The dashboard of a `read` person has no buttons that operate (Run now, Pause, Edit, Delete, operations on many jobs and the like). The API refuses too. The header shows the person and the permission ("can operate", "read only"). Logging out is done on the ALB side.
  - A request from a browser that changes something needs the header of the dashboard (`X-Acron-Request`) and the origin of `server.url`.
  - Separate the entrance for people (with the OIDC of the ALB) from the entrance for clients with API keys (no authentication on the ALB; acron checks the key) with rules or host names of the ALB. A request with neither an identity nor a key is refused.
  - `*@domain` means anyone who can log in with an address of the domain. The JWT of the ALB has no `hd` of Google Workspace, so acron cannot tell which organization an account is of: who can log in is decided by the IdP of the ALB (a Google OAuth client made "Internal", a Cognito user pool kept small, and so on). With an IdP where anyone may sign up with an address of the domain (a Cognito pool open to sign-up, say), write each person instead of `*@domain`.
- **People's login (Google or another OIDC provider, without an ALB)**: acron itself is a client of an OpenID Connect provider (Google, say) and logs the people in. The ALB, if any, only has to end TLS.

  ```yaml
  server:
    url: https://acron.example.internal
    oidc:
      issuer: https://accounts.google.com
      client_id: 1234-abc.apps.googleusercontent.com
      client_secret_file: google-secret   # relative to the data directory, or absolute; the user's only (chmod 600: on macOS and Linux, a file others may read is refused at start); or ACRON_OIDC_CLIENT_SECRET
      hosted_domain: example.com          # only the people of this Google Workspace domain (this or any_account is required)
    users:
      write: [alice@example.com]
      read: ["*@example.com"]
  ```

  - Say who may log in with one of these (the daemon does not start with neither or both):
    - `hosted_domain: example.com`: only the people of that Google Workspace domain (the `hd` of the ID token is checked). `server.users` may have `*@example.com`.
    - `any_account: true`: any account of the provider, not only of Workspace (a personal Gmail, a provider other than Google). Only the people written one by one in `server.users` get in; `*@domain` is refused there (anyone may make a Google account with an address of the domain, and one who left keeps theirs).
  - In Google Cloud Console, make an OAuth client (web application) and give `https://<host of server.url>/login/oidc/callback` as an authorized redirect URI. With the user type of the consent screen set to "Internal", only the people of the domain can log in.
  - The dashboard shows "Log in with Google" before the login. acron sends the browser to the provider with a state (bound to the browser by a cookie), a nonce and PKCE (S256), exchanges the code that comes back for an ID token, and checks its signature, issuer, audience, expiry and nonce, that `email_verified` is true, and with `hosted_domain` that `hd` is that domain.
  - The role comes from `server.users`, as for the people of the ALB, looked up at each request (a person taken out of the list is refused at the next request, even while logged in). A session lasts 30 days, moved on at each use, as a login of `acron ui`. "Log out" in the header ends the session of that browser (not the login at the provider).
  - acron reads what the provider tells of itself at the first login. If it cannot, that login fails with 502, and the daemon goes on.
  - It may be set with `server.alb`. An identity of the ALB (`x-amzn-oidc-data`) is used when there is one, and else the session of acron.
- **The MCP of the server from Claude Code on your machine (OAuth)**: with `server.oidc`, acron is the authorization server of its own MCP (OAuth 2.1, as the MCP specification asks). Register it with Claude Code on your machine as below: at the first use a browser opens, you log in with the provider (Google, say) and consent, and you use the MCP as yourself. No API key is needed.

  ```sh
  claude mcp add --transport http acron https://acron.example.internal/mcp
  ```

  ```yaml
  server:
    mcp:
      write: [alice@example.com]   # who may change over MCP too (the others only read over MCP)
      clients:                     # the clients taken by their document (CIMD); Claude Code only when not given; [] for none
        - https://claude.ai/oauth/claude-code-client-metadata
      registration: false          # registration of clients by anyone (dynamic); false when not given
  ```

  - Clients are taken in two ways:
    - **By their document (CIMD, Client ID Metadata Document)**: the client comes with an https URL as its `client_id`, where a document tells about it (its name and redirects). acron fetches the document, checks it and keeps it (as its `Cache-Control` says, from 5 minutes to 24 hours); nothing is registered or kept in the store. Claude Code comes this way when acron tells it can (`client_id_metadata_document_supported` in the metadata). Only the URLs in `server.mcp.clients` are taken; acron fetches no other URL.
      - **The daemon must reach the URL of the document over https** (`claude.ai` for Claude Code); else the login stops with 503. At its start, the daemon fetches the documents and logs the ones it cannot.
      - A fetch follows no redirect, reads 5 KB and waits 5 seconds at most, and never connects to an address of special use (private networks, the loopback and the like). No HTTP proxy is used.
      - The `client_id` of the document must be its URL, it must name the client and its redirects, and it must hold no secret. Only the redirects on the loopback are used.
      - The `client_id` of a client by its document is the same for every copy of the program, and other programs of the machine may give it too, so the page of consent is shown each time, with the name and the host of the document (`claude.ai`, say).
    - **Dynamic registration (RFC 7591)**: only with `server.mcp.registration: true`, for clients without a document (deprecated by the MCP specification).
  - **Clients other than Claude Code**: a client that runs on the machine of the person can log in as follows.
    1. Find whether the client supports CIMD, and its `client_id` (the URL of its document), in the documentation of the client or the like.
    2. Look at the document, and check that acron takes it (`curl -s <URL>`):

       | Condition | Why |
       |---|---|
       | The URL is https, with a path other than `/`, and no query or fragment | The rules of CIMD |
       | The `client_id` of the document is its URL; it has `client_name` and `redirect_uris` | Required by CIMD and the MCP |
       | No `client_secret`, and the method of authentication is `none` (or not given) | acron takes public clients only, which hold no secret |
       | `redirect_uris` has one on the loopback over http (`http://localhost/...`, `http://127.0.0.1/...`, `http://[::1]/...`); any port | Codes reach only a program on the machine of the person |
       | 5 KB at most, answered with 200 and no redirect | The bounds of the fetch |
       | The daemon can reach the URL over https | To fetch the document |

    3. Add it to `server.mcp.clients`. Given, the list replaces the default (Claude Code): keep Claude Code in it if you use it too.

       ```yaml
       server:
         mcp:
           clients:
             - https://claude.ai/oauth/claude-code-client-metadata
             - https://example.com/oauth/client.json
       ```

    4. After `acron restart`, check that the log of the daemon has no warning "cannot take the MCP client by its document"; one tells why (the network, the document and so on).
    5. Connect from the client. The page of consent shows "Program (the name by the document at <host of the document>)": check that the host is the client's before you allow it.
    6. Once connected, it is listed by `acron oauth ls` with its `client_id` URL.
  - A client without CIMD logs in by dynamic registration, with `server.mcp.registration: true`. It opens an entrance where anyone may register (20 a minute, 5 from one source; a registration no one consents to goes in 30 minutes), so turn it on only when needed.
  - A client that runs on the web, with an https redirect (a service in the browser, say), cannot log in, by CIMD or by registration: acron gives codes only to the loopback of the machine of the person.

  - The role over MCP is the least of the role of the person (`server.users`), the scope of the token (`acron:read`, `acron:write`) and `server.mcp`. Without `server.mcp`, everyone only reads over MCP (so that an instruction hidden in a text from outside that Claude read cannot make it call a tool that changes).
  - `server.mcp` holds only when `/mcp` is used with an OAuth token of acron. Called with an API key, the identity of the ALB or a session of the dashboard, `/mcp` gives the role of that identity (the `-role` of the key, `server.users`): the same person can do the same with the REST API, so no one gets more than their role. To keep an MCP client from changing things, give it a `read` API key, or use it with OAuth.
  - Claude Code asks at first for all the scopes the metadata tells of. acron tells of `acron:read` only, so the first token only reads (`acron:write` is given when asked for). When a person who may change calls a tool that changes, acron answers 403 `insufficient_scope`, and Claude Code tells to log in again with `/mcp`; then the page of consent asks whether to let it change.
  - Consent is kept per person and client, and not asked again, except for changes: the first time a client may change, and again 7 days after the person last allowed it (so that another program of the machine opening the browser cannot quietly get a token that changes things). The page of consent can be sent only from the login of the browser it was shown in. A consent is in the record of operations by the person who gave it (`grant_mcp_read` / `grant_mcp_write`, `client:<client ID>`); the endpoints of OAuth themselves (registration, tokens and the like) are not recorded. A code given with no page for a remembered consent is recorded too, as `grant_mcp_reuse` (so that another program of the machine opening the browser to take a code is seen). A revocation with `acron oauth rm` is recorded as `revoke_mcp`.
  - Client registration (dynamic, with `registration: true`) takes only clients whose redirect is http on the loopback (`localhost`, `127.0.0.1`, `[::1]`): codes reach only a program on the machine of the person. At most 20 registrations a minute, and 5 of them from one source (requests refused do not count). The source is the address the proxy in front adds at the end of `X-Forwarded-For` (as the ALB, nginx and Caddy do; without the header, the address of the peer; a port is left out, IPv6 counts by its /64, and values that are not addresses are one source together); where the proxy adds none, a sender may name any source, and only the bound of 20 a minute holds. A client that no person consented to is dropped after 30 minutes, and other clients after 30 days unused, so that registrations, which anyone may send, cannot fill the room of the clients in use.
  - Tokens: an authorization code is good once for 60 seconds (PKCE with S256 is required), and a person holds 10 codes not exchanged at most (so that taking them again and again with a remembered consent cannot stop the logins of the others); an access token for an hour, on `/mcp` only. A refresh token lasts 30 days and is turned at each use (one used again takes back all the tokens of its line, including those of a refresh under way at that moment). A line (the tokens refreshed one after another from one authorization) holds only its latest access token and refresh token: a refresh also ends the access token before it, and a used refresh token is told by the ID of its line, in its value. A person holds 20 lines at most; past that, the line refreshed the longest ago is taken back. `claude mcp logout` revokes (RFC 7009; a request with `client_id` takes back only the tokens of that client). The tokens of a client dropped go with it. acron keeps only the hashes of tokens.
  - A person taken out of `server.users` gets 403 at the next request, and no new tokens. A line of tokens they try to use is taken back then. The daemon also takes back, at its start, the tokens and consents of the people not in `server.users`, so that a person put back later does not get their old tokens back. Logging out of the dashboard ends the session of that browser only, not the tokens of MCP.
  - The authorizations (lines) by person and client are listed and taken back on the machine of the daemon:

    ```sh
    acron oauth ls                                  # person, client, scope, last refresh, expiry, ID of the line
    acron oauth rm -email alice@example.com         # all of the person's, with the consents: the client asks again
    acron oauth rm -client acron_client_...         # all of the client's (with the consents)
    acron oauth rm <ID of the line>                 # one only (the consent stays)
    ```

    Taking back by person or client also drops the codes given and not exchanged yet.
  - Endpoints: `/.well-known/oauth-protected-resource/mcp` (RFC 9728), `/.well-known/oauth-authorization-server` (RFC 8414), `/oauth/register`, `/oauth/authorize`, `/oauth/consent`, `/oauth/token`, `/oauth/revoke`. A 401 on `/mcp` tells where the authorization server is in `WWW-Authenticate`.
- **The acron of a server from the CLI on your machine (OAuth, `acron login`)**: with a server that has `server.oidc`, the `acron` on your machine uses its REST API as the person who logged in in a browser. No API key needs to be handed out.

  ```sh
  acron login https://acron.example.internal          # a browser opens: log in with the provider and allow it (-read to view only)
  ACRON_SERVER=https://acron.example.internal acron ls   # from then on, commands with ACRON_SERVER go to the server
  acron logout https://acron.example.internal         # take the tokens back and forget them
  ```

  - The client is `acron_cli`, which acron knows (no registration). The redirect is to the loopback of your machine only, with PKCE. Every acron gives the same ID, so the page of consent is shown each time.
  - The tokens are for the REST API (`<server.url>/api`): taken on the REST API only (`/api/...`, `/audit`, `/whoami`), not on `/mcp`; the tokens of the MCP are not taken on the REST API either.
  - The role is the lesser of `server.users` and the scope (`acron:write` by default, `acron:read` with `-read`). `server.mcp` does not hold (it is the cap of the MCP, which Claude uses on its own judgment).
  - The tokens are kept in the configuration directory of the user (`~/Library/Application Support/acron/servers/` on macOS, `~/.config/acron/servers/` on Linux), in a file only you read (0600). Its directory is made 0700 again at each save, and the file is not read if an endpoint written in it is not under the server. A command refreshes an expired access token before it sends; commands at once refresh one at a time (a refresh token used twice is taken for a theft and taken back).
  - `ACRON_SERVER` holds for the commands of jobs only (`ls`, `show`, `run`, `pause`, `logs`, `audit` and so on). The commands of the socket only (`token`, `oauth`, `ui`, `stop`, `mcp serve` and so on) go to the daemon of this machine as before.
  - On the server, `acron oauth ls` / `acron oauth rm` (`FOR` is `api`) take them back too, including the tokens on other people's machines.
  - **By configuration**: OAuth (for the MCP and the REST API) is on only with `server.oidc`. The ALB has nothing to do with it.

    | Configuration | Settings | Dashboard | Claude Code on your machine (how it reaches the MCP) | CLI on your machine (how it reaches acron) |
    |---|---|---|---|---|
    | ALB only | `server.alb` | The login of the ALB | stdio over SSH (register `ssh <server> acron mcp serve`), or HTTP (`/mcp`) with an API key | On the server, over SSH |
    | No ALB (nginx or the like ends TLS) | `server.oidc` | The OIDC of acron | HTTP (`/mcp`) with OAuth | HTTP with OAuth (`acron login`) |
    | Both | `server.alb` and `server.oidc` | The login of the ALB | HTTP (`/mcp`) with OAuth | HTTP with OAuth (`acron login`) |

    - In every configuration Claude Code uses the MCP of acron; what differs is how it connects and who it is. stdio over SSH can do everything, as one who logs in to the server (the OS user of the daemon). HTTP with an API key works with the role of the key. HTTP with OAuth works as the person who logged in in the browser.
    - The login of the ALB sends a browser to the provider and makes a cookie: Claude Code and the CLI cannot go through it. To use acron as a person with OAuth, `server.oidc` is needed.
    - An API key can call the REST API directly (with curl, say), but `ACRON_SERVER` of the CLI uses only the tokens of `acron login`.

    - With the ALB only, nothing of OAuth is to be set (its endpoints are 404).
    - With both, let the rules of the ALB send `/oauth/*`, `/.well-known/*`, and `/mcp`, `/api/*`, `/audit` and `/whoami` with `Authorization: Bearer` to acron without the authentication of the ALB: only a browser can go through the login of the ALB.
    - Without an ALB (nginx, say): acron does not speak TLS, so a proxy that ends TLS is needed. Pass the `Host` as it is (by default nginx sends the host of `proxy_pass`), and add the peer at the end of `X-Forwarded-For` with `$proxy_add_x_forwarded_for`: acron checks requests by the host of `server.url`, and counts registrations by the last value of `X-Forwarded-For`.

      ```nginx
      server {
        listen 443 ssl;
        server_name acron.example.internal;
        ssl_certificate     /etc/ssl/acron.example.internal.crt;
        ssl_certificate_key /etc/ssl/acron.example.internal.key;

        location / {
          proxy_pass http://127.0.0.1:7319;
          proxy_set_header Host $host;
          proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
        }
      }
      ```
- **Record of operations (audit)**: acron records operations that change something and operations that run something: who (the e-mail address of a person from the ALB, the name of an API key, the token, the login of `acron ui`, the CLI on this machine), what (a name such as `run_job`, `pause_job` and `create_key`), on which (`job:<name>`, `group:<name>`, `key:<name>`), when, and how it ended (the HTTP status; a 403 refused for lack of permission too; for the MCP tools, the status the REST API would answer). Operations that only view, and requests that did not reach an operation because they are not well formed (a 400 of the check of the input, say), are not recorded (a request that may change something refused so, by the check of the input say, or sent to a path that no operation serves, is written in the log of the daemon as a warning "a request refused before an operation", with who sent it, the path and the status). The latest 10000 are kept, and you can see them with `acron audit [-job name | -group name] [-n 50]`, "Operations" in the detail of a job (the latest 10), `GET /audit?target=job:<name>&limit=50` and the MCP tool `list_audit`. They are also written in the log of the daemon (and the log of OTel) as `audit` lines. They are recorded when it is not in server mode too.

## Roles and what they can do

### Who has which role

| Who | How it connects | Role |
|---|---|---|
| The CLI on this machine, `acron mcp serve` (the MCP relay of Claude Code and other clients) | The socket (`acron.sock` in the data directory; only the OS user of the daemon) | Everything (`write`, and the "socket only" operations below) |
| A browser logged in with `acron ui` | TCP, a cookie session | `write` |
| A person logged in through the ALB | TCP, the OIDC of the ALB (`x-amzn-oidc-data`) | `write` or `read` from `server.users`; 403 if in neither |
| A person logged in with Google or another provider (`server.oidc`) | TCP, the cookie of a session of acron | `write` or `read` from `server.users`, looked up at each request; 403 if in neither |
| An API key | TCP, `Authorization: Bearer` | The `-role` it was made with (`read` or `write`) |
| A person through the CLI on their machine (`acron login`) | The REST API on TCP, an OAuth access token of acron (for the REST API) | The lesser of `server.users` and the scope of the token |
| A person through an MCP client (Claude Code, say) | `/mcp` on TCP, an OAuth access token of acron | The least of `server.users`, the scope of the token and `server.mcp` (`server.mcp` holds for this identity only) |
| A request with no identity | TCP | Only "anyone" below |

### What they can do

○ can, — refused (403).

| Operation | REST | MCP tool | CLI | `read` | `write` |
|---|---|---|---|---|---|
| List jobs, counts of states | `GET /api/jobs`, `GET /api/status` | `list_jobs` | `ls`, `status` | ○ | ○ |
| A job in detail | `GET /api/jobs/{name}` | `get_job` | `show` | ○ | ○ |
| The output of a run | `GET /api/jobs/{name}/log` | `get_log` | `logs` | ○ | ○ |
| The history of runs | `GET /api/jobs/{name}/runs` | `list_runs` | `runs` | ○ | ○ |
| The items of a check | `GET /api/jobs/{name}/items` | `list_items` | `items` | ○ | ○ |
| Failed calls of tools | `GET /api/tool-errors` | `list_tool_errors` | `tool-errors` | ○ | ○ |
| Events | `GET /api/events` | `list_events` | `events` | ○ | ○ |
| The queue | `GET /api/queue` | `list_queue` | `queue` | ○ | ○ |
| Groups, a group | `GET /api/groups`, `GET /api/groups/{name}` | `list_groups`, `get_group` | `groups` | ○ | ○ |
| The timeline | `GET /api/timeline` | — | — | ○ | ○ |
| Preview a schedule | `POST /api/schedule/preview` | — | — | ○ | ○ |
| The record of operations | `GET /audit` | `list_audit` | `audit` | ○ | ○ |
| Create, change, delete a job | `POST /api/jobs`, `PATCH`/`DELETE /api/jobs/{name}` | `create_job`, `update_job`, `delete_job` | `create`, `rm` | — | ○ |
| Mark a failure as handled, undo | `POST`/`DELETE /api/jobs/{name}/acknowledge` | — (not a tool) | `ack`, `ack -undo` | — | ○ |
| Pause, resume (one, many) | `POST /api/jobs/{name}/pause`/`resume`, `POST /api/jobs/pause`/`resume` | `pause_job`, `resume_job`, `pause_jobs`, `resume_jobs` | `pause`, `resume` | — | ○ |
| Run now, rerun, cancel | `POST /api/jobs/{name}/run`, `…/runs/{run}/rerun`, `…/cancel` | `run_job`, `rerun_job`, `cancel_job` | `run`, `rerun`, `cancel` | — | ○ |
| Dry run (runs the command of the check) | `POST /api/jobs/{name}/dry-run` | `dry_run_job` | `run -dry-run` | — | ○ |
| Reset items | `POST /api/jobs/{name}/items/reset` | `reset_items` | `items -reset` | — | ○ |
| Create, change, delete a group | `POST /api/groups`, `PATCH`/`DELETE /api/groups/{name}` | `create_group`, `update_group`, `delete_group` | — | — | ○ |

- Over MCP, `read` may call the eleven tools that only read (`list_jobs`, `get_job`, `get_log`, `list_runs`, `list_tool_errors`, `list_events`, `list_audit`, `list_items`, `list_queue`, `list_groups`, `get_group`) and send requests that call no tool, such as `tools/list`. `dry_run_job` runs the command of the check, so it needs `write`.
- An MCP request is taken only as one JSON-RPC message with each key once, in lower case. A batch, or a request with a key twice such as `method` and `Method`, is refused with 400 whatever the role.
- `read` can still read the definitions of jobs (commands, prompts) and the output of runs. If a job writes secrets to its output, take care whom you give `read`.
- Refused changes (403) are in the record of operations too.

### Socket only (the CLI on this machine)

| Operation | API on the socket | CLI |
|---|---|---|
| Create, list, revoke API keys | `POST`/`GET /local/keys`, `DELETE /local/keys/{name}` | `token create`, `token ls`, `token rm` |
| List and take back the authorizations of MCP clients (OAuth) | `GET /local/oauth`, `DELETE /local/oauth?email=&client=&family=` | `oauth ls`, `oauth rm` |
| End all sessions of the dashboard | `DELETE /local/sessions` | `ui -logout` |
| A login code for the dashboard | `POST /local/login-code` | `ui` |
| Stop the daemon (Windows) | `POST /local/shutdown` | `stop` |

### Anyone (no identity)

The page and the script of the dashboard (`/`, `/app.js`, `/icon.svg`, `/logo.svg`), the login (`/login`, which needs a login code; `/login/oidc` and `/login/oidc/callback` for the login at a provider), the health check (`/healthz`, only `ok` or one word for why it is not), and the name of the daemon (`/instance`, only `name` of `config.yaml`). The logout (`POST /logout`) only ends the session of that browser.

## Health checks

Even when the daemon runs, jobs do not start if the scheduler has stopped. To notice that, acron watches the scheduler.

- Each time the scheduler checks the jobs and the queue (every 30 seconds, and when it is woken up), it remembers that time. If 2 minutes or more have passed since the last check, it counts as stopped. The time the machine slept is not counted (the clock of the scheduler stops while it sleeps too).
- `scheduler_checked_at` in `GET /api/status` is the time of the last check. When it has stopped, `warnings` has `scheduler_stalled`, the dashboard shows a red frame at the top, and `acron status` shows a warning. Restart with `acron restart`.
- `GET /healthz` (TCP and the socket) can be read without the token. When all is well, it returns 200 and `ok`. When not, it returns 503 and only a one-word reason (`scheduler_stalled`, `database_unavailable`). It does not return names of jobs or the like.
- In server mode (`server.url`), `GET /healthz`, and only it, can be read with any `Host`: the health check of a load balancer such as the ALB names the target by its address (such as `10.0.1.23:7319`), not by the host of `server.url`. Make the health check of the target group `GET /healthz`, with 200 as the success code. Other paths still get 403 for another `Host`.
- The exit code of `acron status` is 0 when all is well, 1 when it cannot reach the daemon, and 2 when the daemon answers but is not working (the scheduler has stopped, or it cannot tell its status). For example, another cron can watch with `acron status >/dev/null || notify`.
- acron does not restart itself when it stops (no watchdog).
