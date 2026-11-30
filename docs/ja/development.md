# 開発

設計は `design/`（Goa + Goa-AI）。変更したら生成し直します。`gen/` は手で編集しません。

```sh
go run goa.design/goa/v3/cmd/goa gen github.com/ikawaha/acron/design
go test ./...
```

## In-Process DST（detest）

スケジューラの並行処理は、[detest](https://github.com/k1LoW/detest) で In-Process DST（deterministic simulation testing）を行います。本物のコードを `go test` の中で動かし、スケジューラの mutex をシミュレーションに差し替えて、決めた範囲の中で goroutine の順番を系統的に試し、毎回、不変条件を確かめます。どの実行も正確に再現できます。

- テストは別のモジュール `dst/`（`replace github.com/ikawaha/acron => ../`）にあります。detest に依存するのはこのモジュールだけで、ルートの `go.mod` には入りません。ルートの `go test ./...` も `dst/` には入りません
- テストには build tag の `detest` が付いています

```sh
cd dst && go test -tags detest -p 1 ./...
```

- 探索で順番を入れ替えるのは、スケジューラのロック（`scheduler.WithLocks` で差し替える）を取るところだけです。SQLite は detest が扱えないので、文はそのまま 1 つずつ動きます。SQLite の文と文の間の割り込み、メモリの data race（`go test -race` の担当）は対象外です
- 違反が見つかると、`DETEST_REPLAY=...` で同じ順番を再現できます
- detest のエージェント用スキルは `.claude/skills/detest/` にあります（`gh skill update` で更新）
