module github.com/a1exv1/go-platform-httpserver/examples

go 1.26.0

replace github.com/a1exv1/go-platform-httpserver => ../

require (
	connectrpc.com/connect/v2 v2.2.0
	connectrpc.com/vanguard v0.6.0
	github.com/a1exv1/go-platform-core v0.4.0
	github.com/a1exv1/go-platform-httpserver v0.0.0-00010101000000-000000000000
	go.opentelemetry.io/otel v1.48.0
	google.golang.org/genproto/googleapis/api v0.0.0-20260526163538-3dc84a4a5aaa
	google.golang.org/protobuf v1.36.12
)

require (
	github.com/cespare/xxhash/v2 v2.3.0 // indirect
	github.com/coder/websocket v1.8.15 // indirect
	github.com/go-logr/logr v1.4.4 // indirect
	github.com/go-logr/stdr v1.2.2 // indirect
	go.opentelemetry.io/auto/sdk v1.2.2 // indirect
	go.opentelemetry.io/otel/log v1.48.0 // indirect
	go.opentelemetry.io/otel/metric v1.48.0 // indirect
	go.opentelemetry.io/otel/trace v1.48.0 // indirect
	google.golang.org/genproto/googleapis/rpc v0.0.0-20260526163538-3dc84a4a5aaa // indirect
)

tool (
	connectrpc.com/connect/v2/cmd/protoc-gen-connect-go
	google.golang.org/protobuf/cmd/protoc-gen-go
)
