# CLI

```
acron status            デーモンの状態とジョブの一覧（終了コード: 0 正常、1 デーモンにつながらない、2 スケジューラが止まっているなど）
acron ls                ジョブの一覧（-sort state|name|next_run|last_run、-r で逆順、-state failing,done・-tag a,b・-group g で絞り込み、-by group でグループごと）
acron create <name> -schedule "daily 03:00" -command ./backup.sh   ジョブを作る（-prompt、-workdir（既定は今のディレクトリ）、-tag a,b、-group g、-timeout 1h、-description、-allowed-tools、-paused）
acron create -f job.yaml      ジョブファイルと同じ形のファイルからジョブを作る
acron fmt [-w] [-no-workdir] [file|dir ...]   ジョブとグループのファイルを確かめ、形の違うファイルを出す（-w で書き直す、-no-workdir で workdir の有無を見ない）
acron show <name>       ジョブの定義と直近の実行
acron logs <name>       直近の実行の出力（-run <id> で指定）
acron runs <name>       残っている実行を新しい順に（-status failed,timeout で絞り込み、-limit n、-before <id> で続き）
acron groups            グループの一覧（slot、規則、次の起動、ジョブ、待機中）
acron queue             待ち行列（待っている実行の順番と理由、待った時間、期限）と、slot を使っている実行（-tag a,b・-group g で絞り込み）
acron tool-errors       prompt ジョブの実行で失敗したツールの呼び出し。多くの実行で失敗した呼び出しから（-job、-tool、-since 24h で絞り込み、-l で 1 つずつ新しい順、-before <id> で続き）
acron events            直近のお知らせ（失敗、失敗が続いている、回復、起動できない、終わらない、ファイルを使えない）
acron run|pause|resume|cancel|rm <name>
acron stop [-keep]      デーモンと動いている実行を止める（-keep で実行は見張り役の下で続け、次に起動したデーモンが引き取る）。acron restart では実行は続く
acron ui [-logout] [-compact]  ダッシュボードを開く（-logout ですべてのブラウザーのログインを終える、-compact でまとめのページを細い窓に）
acron raycast           Raycast にまとめの拡張を読み込む（macOS、Node.js 22 以上。acron を更新したら読み込み直す。raycast.md）
acron run -dry-run <name>     本処理を動かさずに、待つか、事前チェックが見つけるもの、渡す入力を確かめる
acron items <name>      事前チェックの項目（-status done|failed|dead、-reset で忘れる、-keys a,b）
acron rerun <name> <run-id>   過去の実行を、その入力でもう一度実行（-force で slot を待たない）
acron ack [-m メモ] <name>    失敗を対応済みにする（やり直さずに要対応から外す。次にまた失敗すれば戻る。-undo で取り消す。[対応済み](jobs.md#失敗を対応済みにするacknowledge)）
acron pause|resume -tag a,b | -group g | -state s | -all   絞り込みに合うジョブをまとめて（確認のあと。-y で省く。pause の -stop で実行中のものも止める）
acron daemon            デーモンをフォアグラウンドで実行
acron login [-read] <server URL>   サーバーの acron にブラウザーでログインする（server.oidc のサーバー。以後 ACRON_SERVER=<URL> を付けたジョブのコマンドはサーバーへ）
acron logout [<server URL>]        サーバーへのログインを取り消す
```

ジョブの出力、事前チェックの項目やエラーには、外部の文が入ることがあります。CLI は端末に出すとき、その中の制御文字（エスケープシーケンス、単独の `\r`、文字の向きを変える文字など）を `\x1b` や `\u202e` のように見える形にします。端末の表示を書き換えられたり、端末に操作をさせられたりしないためです。ファイルやパイプには元のまま出します（`acron logs <name> > out.log` は出力そのもの）。
