# 開発

設計は `design/`（Goa + Goa-AI）。変更したら生成し直します。`gen/` は手で編集しません。

```sh
go run goa.design/goa/v3/cmd/goa gen github.com/ikawaha/acron/design
go test ./...
```
