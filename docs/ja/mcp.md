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

## サーバーの acron の MCP を使う

サーバーで動いている acron（server モード）の MCP を、手元の Claude Code から使うつなぎ方は 3 つあります。どれも acron の MCP を使い、違うのはつなぎ方と、だれとして動くかです。

```sh
# OAuth（server.oidc のサーバー）。初回にブラウザーで IdP にログインして許可し、その人として動く。おすすめ
claude mcp add --transport http acron https://acron.example.internal/mcp

# API キー。キーを作ったときのロール（read か write）で動く
claude mcp add --transport http acron https://acron.example.internal/mcp --header "Authorization: Bearer <キー>"

# SSH 越しの stdio。サーバーの上で中継が動き、ソケットで daemon につなぐ。すべての操作ができる
claude mcp add acron -- ssh acron-server acron mcp serve
```

| つなぎ方 | だれとして動くか | サーバーに要るもの |
|---|---|---|
| OAuth | ブラウザーでログインした人（`server.users`、スコープ、`server.mcp` のいちばん小さいもの） | `server.oidc`。Claude Code は既定で CIMD（`claude.ai` の文書）で来るので、daemon から `claude.ai` に https で出られること |
| API キー | キーのロール | `acron token create` で作ったキー。ALB の後ろなら、キーの要求を ALB の認証を通さずに送るルール |
| SSH 越しの stdio | サーバーに SSH で入れる人（daemon と同じ OS のユーザー）。人ごとの区別も、見るだけの制限もない | SSH で入れること。データディレクトリを変えているなら `ssh acron-server ACRON_HOME=/path acron mcp serve` |

- ALB だけの構成（`server.oidc` なし）では OAuth は使えません。ALB のログインはブラウザーでしか通れないためです
- 構成ごとの表、OAuth の細かな動き、Claude Code 以外のクライアントを OAuth でつなぐ手順は、[サーバーで動かす](server.md) にあります
