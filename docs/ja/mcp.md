# MCP ツール

`list_jobs` / `get_job` / `create_job` / `update_job` / `delete_job` / `pause_job` / `resume_job` / `pause_jobs` / `resume_jobs` / `run_job` / `rerun_job` / `dry_run_job` / `cancel_job` / `get_log` / `list_runs` / `list_events` / `list_items` / `reset_items` / `list_queue`、グループの `list_groups` / `get_group` / `create_group` / `update_group` / `delete_group`

MCP サーバーの instructions で、定期タスクは `CronCreate` ではなく acron で作るよう Claude に伝えています。確実にするなら、Claude Code の `settings.json` で `CronCreate` を禁止します。

```json
{ "permissions": { "deny": ["CronCreate"] } }
```

## Claude Code 以外のクライアント

`acron mcp -add` は Claude Code 専用です（中で `claude mcp add` を実行します）。acron の MCP サーバーそのもの（`acron mcp serve`）は、標準入出力でやりとりするふつうの MCP サーバーなので、stdio の MCP サーバーを登録できるクライアントなら使えます。登録するのは次の 3 つです。

- コマンド: `acron` の絶対パス（`command -v acron`。`go install` なら `$(go env GOPATH)/bin/acron`）
- 引数: `mcp serve`
- 環境変数: `ACRON_HOME` か `ACRON_ADDR` を既定から変えているときだけ、その値

`acron mcp`（`-add` なし）は、Claude Code に登録する命令を表示します。その中のパスと環境変数を、ほかのクライアントの設定に写せます。

Codex（`~/.codex/config.toml`）の例:

```toml
[mcp_servers.acron]
command = "/Users/me/go/bin/acron"
args = ["mcp", "serve"]
# env = { ACRON_HOME = "/Users/me/.acron-work" }   # データディレクトリを変えているとき
```

JSON の設定（Claude Desktop、Cursor など）の例:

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

設定ファイルの場所と細かな書き方は、それぞれのクライアントの文書を確かめてください。

- 中継はデーモンのソケットにつなぐだけで、デーモンは起動しません。先に `acron install` と `acron start` で動かしておきます
- ソケットにつなげるのは、デーモンと同じ OS のユーザーだけです。クライアントも同じユーザーで動かします
- prompt ジョブは `claude -p` で動くので、ジョブとしてプロンプトを動かすには、デーモンのマシンに Claude Code が要ります。どのクライアントからでも、prompt ジョブを作ることはできます。command ジョブは Claude Code がなくても動きます
- MCP サーバーの instructions は Claude Code の `CronCreate` に触れていますが、ほかのクライアントでは関係のない一文です
