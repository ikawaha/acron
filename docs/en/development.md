# Development

The design is in `design/` (Goa + Goa-AI). Generate the code again after a change. Do not edit `gen/` by hand.

```sh
go run goa.design/goa/v3/cmd/goa gen github.com/ikawaha/acron/design
go test ./...
```
