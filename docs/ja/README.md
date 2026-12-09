# acron のドキュメント

acron の機能の細かな説明です。概要は [README](../../README.ja.md) を見てください。

## はじめる

- [インストールと設定](install.md): インストール、OS のサービスとしての登録、設定ファイル（`~/.acron/config.yaml`）とタイムゾーン、環境変数

## ジョブ

- [ジョブ](jobs.md): command ジョブと prompt ジョブ、ジョブファイル（`~/.acron/jobs/<name>.yaml`）、タグ、試しに実行（dry run）、一時停止と実行中のものの停止、再試行とやり直し、デーモンが止まっていたときの実行（`catch_up`）、ジョブに渡す環境変数、実行履歴と実行時間の推定
- [スケジュール](schedules.md): 間隔・毎日・平日・毎週・毎月・一度だけ・cron、期限内に実行する（`within`）、ずらし（`spread`）、起動しない時間帯（`blackout`）
- [事前チェック](check.md): 新しい項目があるときだけ実行する（`check`）
- [グループと待ち行列](groups.md): 同時に動く数の制限、待ち行列、追い越し（`backfill`）と先読み、起動不可

## 見る・知る

- [ダッシュボード](dashboard.md): 概要、待ち行列、タイムライン、まとめのページ
- [アプリ（macOS）](app.md): メニューバーに常駐し、まとめのページを細い窓で出すアプリ
- [Raycast（macOS）](raycast.md): まとめのページと同じものを Raycast で見る拡張
- [失敗のお知らせ](notify.md): OS の通知、通知のコマンド（Slack など）、出来事
- [テレメトリー](telemetry.md): OpenTelemetry のトレース・メトリクス・ログ

## つなぐ

- [MCP ツール](mcp.md): Claude Code などから使うツール
- [CLI](cli.md): `acron` コマンド
- [ECS の定期タスクを acron から起動する](ecs.md): `contrib/ecs`
- [サーバーで動かす](server.md): server モード（ALB の OIDC のログイン、API キー、権限、操作の記録）とヘルスチェック

## そのほか

- [セキュリティ](security.md)
- [開発](development.md): コードの生成とテスト
