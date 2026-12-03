# 開発

設計は `design/`（Goa + Goa-AI）。変更したら生成し直します。`gen/` は手で編集しません。

```sh
go run goa.design/goa/v3/cmd/goa gen github.com/ikawaha/acron/design
go test ./...
```

## 権限

REST の API と MCP の道具は、同じ Goa のエンドポイントを通ります。権限はそのエンドポイントで、Goa がデコードした要求について確かめます（`design/jobs.go` のインターセプター）。

- 各メソッドに `ServerInterceptor(ReadAccess)` か `ServerInterceptor(WriteAccess)` のどちらか 1 つを付けます。何も変えず何も動かさないメソッドは `ReadAccess`、ほかは `WriteAccess`（`read` のロールは呼べない）。新しいメソッドも同じです
- `WriteAccess` のメソッドは、操作の記録の名前を `internal/server/access.go` の `actions` に足します（MCP の道具の名前）
- 付け忘れ、`actions` の書き忘れ、MCP の道具の `ReadOnlyHint` との食い違いは `TestAccessOfMethods` が知らせます
- `/local/*`（API キー、OAuth の取り消し、ログイン用のコード、全ログインの終了、停止）は、`internal/server` が実装する `local` サービス（`design/local.go`）です。ソケットの側の別の mux にだけ載せ、TCP には出しません。全メソッドにインターセプター `LocalAccess` があり、身元がソケットでなければ断り、書き換えの操作の記録の名前も決めます（`TestLocalAccess`、`TestLocalNotOnTCP`）。MCP の道具にも OpenAPI にもしません。CLI は生成されたクライアント（`newLocalClient`）で呼びます
- `/whoami` は、`internal/server` が実装する `daemon` サービス（`design/daemon.go`）です。身元はサーバーのものなので、jobs サービスとは分けています。読むだけで `ReadAccess` です（`TestDaemonAccess`）。`/audit` は jobs サービスの `audit`（MCP の `list_audit`）です。goa-ai の MCP はサービスごとなので、道具にするメソッドは jobs サービスに置きます
- だれか（身元）を決めるのは `internal/server` の `guard` です（ソケット、セッション、ALB、API キー、OAuth）。インターセプターは、`guard` が context に入れた身元のロールを見るだけです
