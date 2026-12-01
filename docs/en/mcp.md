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
