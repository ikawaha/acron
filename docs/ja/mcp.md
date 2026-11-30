# MCP ツール

`list_jobs` / `get_job` / `create_job` / `update_job` / `delete_job` / `pause_job` / `resume_job` / `pause_jobs` / `resume_jobs` / `run_job` / `rerun_job` / `dry_run_job` / `cancel_job` / `get_log` / `list_runs` / `list_events` / `list_items` / `reset_items` / `list_queue`、グループの `list_groups` / `get_group` / `create_group` / `update_group` / `delete_group`

MCP サーバーの instructions で、定期タスクは `CronCreate` ではなく acron で作るよう Claude に伝えています。確実にするなら、Claude Code の `settings.json` で `CronCreate` を禁止します。

```json
{ "permissions": { "deny": ["CronCreate"] } }
```
