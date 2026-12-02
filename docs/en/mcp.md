# MCP tools

`list_jobs` / `get_job` / `create_job` / `update_job` / `delete_job` / `pause_job` / `resume_job` / `pause_jobs` / `resume_jobs` / `run_job` / `rerun_job` / `dry_run_job` / `cancel_job` / `get_log` / `list_runs` / `list_events` / `list_items` / `reset_items` / `list_queue`, and for groups `list_groups` / `get_group` / `create_group` / `update_group` / `delete_group`

The instructions of the MCP server tell Claude to create recurring tasks with acron, not with `CronCreate`. To be sure, deny `CronCreate` in the `settings.json` of Claude Code.

```json
{ "permissions": { "deny": ["CronCreate"] } }
```

## Clients other than Claude Code

`acron mcp -add` is for Claude Code only (it runs `claude mcp add` inside). The MCP server of acron itself (`acron mcp serve`) is an ordinary MCP server that talks over standard input and output, so any client that can register a stdio MCP server can use it. You register these three things:

- Command: the absolute path of `acron` (`command -v acron`. With `go install`, it is `$(go env GOPATH)/bin/acron`)
- Arguments: `mcp serve`
- Environment variables: the values of `ACRON_HOME` or `ACRON_ADDR`, only when you changed them from the defaults

`acron mcp` (without `-add`) prints the command to register it with Claude Code. You can copy the path and the environment variables in it to the settings of other clients.

An example for Codex (`~/.codex/config.toml`):

```toml
[mcp_servers.acron]
command = "/Users/me/go/bin/acron"
args = ["mcp", "serve"]
# env = { ACRON_HOME = "/Users/me/.acron-work" }   # when you changed the data directory
```

An example for JSON settings (Claude Desktop, Cursor and the like):

```json
{
  "mcpServers": {
    "acron": {
      "command": "/Users/me/go/bin/acron",
      "args": ["mcp", "serve"]
    }
  }
}
```

For where the settings file is and how to write it in detail, check the documentation of each client.

- The relay only connects to the socket of the daemon, and does not start the daemon. Run it first with `acron install` and `acron start`
- Only the user of the OS that runs the daemon can connect to the socket. Run the client as the same user
- A prompt job runs with `claude -p`, so to run a prompt as a job, the machine of the daemon needs Claude Code. You can create a prompt job from any client. A command job runs without Claude Code
- The instructions of the MCP server mention `CronCreate` of Claude Code, which is a sentence that does not matter for other clients

## The MCP of acron on a server

There are three ways for Claude Code on your machine to use the MCP of acron that runs on a server (server mode). All of them use the MCP of acron; what differs is how they connect and who they act as.

```sh
# OAuth (a server with server.oidc): at the first use you log in with the provider in a browser and allow it, and it acts as you. Recommended
claude mcp add --transport http acron https://acron.example.internal/mcp

# An API key: it acts with the role the key was made with (read or write)
claude mcp add --transport http acron https://acron.example.internal/mcp --header "Authorization: Bearer <key>"

# stdio over SSH: the relay runs on the server and reaches the daemon over its socket. It can do everything
claude mcp add acron -- ssh acron-server acron mcp serve
```

| Way | Acts as | What the server needs |
|---|---|---|
| OAuth | The person who logged in in the browser (the least of `server.users`, the scope and `server.mcp`) | `server.oidc`. Claude Code comes by CIMD (its document at `claude.ai`) by default, so the daemon must reach `claude.ai` over https |
| API key | The role of the key | A key made with `acron token create`. Behind an ALB, a rule that sends requests with a key to acron without the authentication of the ALB |
| stdio over SSH | One who logs in to the server over SSH (the OS user of the daemon); no person by person, no view-only limit | Logging in over SSH. With another data directory, `ssh acron-server ACRON_HOME=/path acron mcp serve` |

- With the ALB only (no `server.oidc`), OAuth cannot be used: only a browser can go through the login of the ALB.
- The table by configuration, the details of OAuth, and how to log in a client other than Claude Code with OAuth are in [On a server](server.md).
