# テレメトリー

デーモンは、実行の記録とデーモンのログを OpenTelemetry のデータとして OTLP/HTTP で送れます。時間帯ごとの傾向や長い期間の分析は、受け取った先の道具（Grafana など）で行います。送り先を設定しなければ何も送りません。

```yaml
# ~/.acron/config.yaml
telemetry:
  endpoint: http://localhost:4318   # OTLP/HTTP の受け口
```

- 送り先は `config.yaml` の `telemetry.endpoint` か、OpenTelemetry の標準の環境変数（`OTEL_EXPORTER_OTLP_ENDPOINT`、`OTEL_EXPORTER_OTLP_HEADERS` など）で決まります。環境変数があれば、そちらが優先します。`OTEL_SDK_DISABLED=true` で止まります。送るのは OTLP/HTTP（protobuf）だけです
- トレース: 実行ごとに（再試行するジョブでは試すごとに）`acron.job.run` の span（待ち行列に入った時刻、なければ開始から終了まで）。子に、待ち行列で待った `acron.run.wait` と、事前チェックとプロセスの `acron.run.process`。属性は `acron.job.name`、`acron.job.kind`、`acron.job.groups`、`acron.job.tags`、`acron.run.id`、`acron.run.status`、`acron.run.trigger`、`acron.run.attempt`、`process.exit.code`、失敗のとき `error.type`（失敗の種類か状態）。失敗した実行は span の状態がエラーです
- メトリクス（単位は秒など）: `acron.run.duration`（実行時間の分布、ジョブごと）、`acron.run.wait`（待ち行列で待った時間の分布）、`acron.runs`（終わった実行の数、ジョブと状態ごと）、`acron.group.slots.used` と `acron.group.slots.limit`（グループの slot の使用数と数）、`acron.queue.runs`（待っている実行の数）
- ログ: `daemon.log` に書くのと同じ記録（起動と停止、ジョブの開始と終了、スキップ、ファイルの読み込み、エラーなど）を OTel のログとして送ります（`/v1/logs`）。`job`、`run` などの項目は属性になります（Loki では構造化メタデータ）。実行についての記録（開始、終了、再試行など）には、その実行のトレースの `trace_id` と `span_id`（`acron.job.run` の span）が付き、ログとトレースを行き来できます。トレースの ID のもとになる値はデータベースに残すので、デーモンを起動し直して引き取った実行も、同じトレースのままです（[見張り役](jobs.md#見張り役acron-supervise)）。`daemon.log` にも今までどおり書きます。起動の直後、送り先の設定を読む前の記録は `daemon.log` だけに書きます
- 受け口が動いていないときの送信のエラーなど、OpenTelemetry 自身のエラーは `daemon.log` にだけ、警告（`msg=telemetry`）として書きます。同じエラーは 10 分に 1 度だけ書き、その間に書かなかった数を `left_out` に添えます
- プロンプト、コマンド、出力、実行のエラーの文は送りません（秘密や外部の文が入りうるため）
- 試しに見るなら、Grafana の [otel-lgtm](https://github.com/grafana/docker-otel-lgtm) のイメージ 1 つで、受け口と保存と画面がそろいます: `docker run -p 3000:3000 -p 4318:4318 grafana/otel-lgtm` を動かし、`telemetry.endpoint: http://localhost:4318` を書いて `acron restart`。`http://localhost:3000` の Grafana で、トレースは Tempo、メトリクスは Prometheus（`acron_run_duration_seconds` など）、ログは Loki（`{service_name="acron"}`）として見られます
- acron 用のダッシュボード `docs/grafana/acron.json` があります（終わった実行、待っている実行の数、実行時間と待った時間の p90、グループの slot、直近の実行のトレース、デーモンのログ）。Grafana の「Dashboards → New → Import」でファイルを読み込むか、`jq '{dashboard: ., overwrite: true}' docs/grafana/acron.json | curl -u admin:admin -H 'Content-Type: application/json' -X POST http://localhost:3000/api/dashboards/db --data @-` で入れます。データソースは otel-lgtm と同じ ID（`prometheus`、`tempo`、`loki`）を使います。ほかの Grafana では、パネルのデータソースを選び直してください
- デーモンは、データに `service.name=acron` と、インスタンスの ID `service.instance.id`（既定は `config.yaml` の `name`、なければホスト名）を付けます。1 つの受け口に、いくつかのデーモン（同じマシンの試し用のデーモンなど）から送るときは、それぞれに `name` を付けるか、`OTEL_RESOURCE_ATTRIBUTES=service.instance.id=<名前>` を与えて見分けます（環境変数が優先します）。ダッシュボードの上の「インスタンス」で、見るデーモンを選べます（既定は All。Prometheus では `instance`、Loki では `service_instance_id` のラベルです）
