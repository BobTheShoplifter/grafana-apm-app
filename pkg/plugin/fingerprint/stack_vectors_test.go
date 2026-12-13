package fingerprint

import (
	"strings"
	"testing"
)

// stackVectors pin ComputeStack, with the message taken from the stack as the error tracking
// does, to exact values. The Node SDK's port (observe, test/fingerprint.test.ts) holds the same
// table, so an exception counted there lands in the group this app shows: change both together.
var stackVectors = []struct {
	name, typ, stack, want string
}{
	{
		name:  "Nest service error, source-mapped frames",
		typ:   "PaymentDeclinedError",
		stack: "PaymentDeclinedError: Card 4111111111111111 declined for order 8f3c2a91-1b2c-4d5e-8f90-123456789abc\n    at PaymentService.charge (/app/src/payment/payment.service.ts:88:13)\n    at async RefundConsumer.handle (/app/src/refund/refund.consumer.ts:41:7)\n    at async /app/node_modules/@nestjs/microservices/context/rpc-proxy.js:11:32\n    at async OrderService.place (/app/src/order/order.service.ts:120:5)\n    at async OrderController.create (/app/src/order/order.controller.ts:30:12)",
		want:  "v1:76712ffbb7946532",
	},
	{
		name:  "compiled frames",
		typ:   "Error",
		stack: "Error: Unauthorized\n    at FedcmAuthGuard.canActivate (/app/dist/src/auth/fedcm-auth.guard.js:39:19)\n    at GuardsConsumer.tryActivate (/app/node_modules/@nestjs/core/guards/guards-consumer.js:15:34)\n    at canActivateFn (/app/node_modules/@nestjs/core/router/router-execution-context.js:134:59)",
		want:  "v1:cce4178efad687fb",
	},
	{
		name:  "only library frames",
		typ:   "ECONNRESET",
		stack: "Error: read ECONNRESET\n    at TCP.onStreamRead (node:internal/stream_base_commons:216:20)\n    at Socket.emit (node:events:518:28)\n    at /app/node_modules/mysql2/lib/connection.js:121:13\n    at Connection._handleFatalError (/app/node_modules/mysql2/lib/connection.js:182:5)",
		want:  "v1:369b9b89a6f0415e",
	},
	{
		name:  "constructor and anonymous frames",
		typ:   "TypeError",
		stack: "TypeError: Cannot read properties of undefined (reading 'id')\n    at new WalletView (/app/src/wallet/wallet.view.ts:12:22)\n    at Array.map (<anonymous>)\n    at /app/src/wallet/wallet.mapper.ts:7:18\n    at WalletService.list (/app/src/wallet/wallet.service.ts:55:20)",
		want:  "v1:25e6d25991948d7e",
	},
	{
		name:  "ESM file URLs",
		typ:   "Error",
		stack: "Error: boom\n    at Module.render (file:///app/dist/render.js:10:5)\n    at async file:///app/dist/main.js:3:1",
		want:  "v1:8cac4408400c5afe",
	},
	{
		name:  "no frames, message with numbers and status",
		typ:   "AxiosError",
		stack: "AxiosError: Request failed with status code 503 after 3000 ms at 2026-12-11T03:00:00Z from 10.0.0.12",
		want:  "v1:267568a75c96afec",
	},
	{name: "no frames, no message", typ: "AbortError", stack: "", want: "v1:9b8e057e888f3599"},
	{
		name:  "message-only stack line",
		typ:   "",
		stack: "Something odd happened 42 times",
		want:  "v1:c0ba8a33ac67f44a",
	},
	{
		name:  "unicode message",
		typ:   "ValidationError",
		stack: "ValidationError: Ugyldig beløp: 1500 kr på konto e5f6a7b8c9d0\n    at validate (/app/src/val.ts:3:9)",
		want:  "v1:a3113016198162bc",
	},
	{
		name:  "Node app under internal/, Node's own internal/ frames",
		typ:   "TypeError",
		stack: "TypeError: x is undefined\n    at PriceService.quote (/app/dist/internal/pricing/price.service.js:10:11)\n    at processTicksAndRejections (internal/process/task_queues.js:95:5)\n    at async QuoteController.get (/app/dist/internal/pricing/quote.controller.js:20:5)\n    at process.processTicksAndRejections (node:internal/process/task_queues:104:5)",
		want:  "v1:291ba247b8353e42",
	},
	{
		name:  "Go app with the internal/ layout",
		typ:   "*errors.errorString",
		stack: "goroutine 42 [running]:\ngo.opentelemetry.io/otel/sdk/trace.recordStackTrace()\n\t/go/pkg/mod/go.opentelemetry.io/otel/sdk@v1.28.0/trace/span.go:516 +0x5d\ngithub.com/acme/shop/internal/tracing.Fail({0x1, 0x2}, {0x3, 0x4})\n\t/src/internal/tracing/errors.go:20 +0x51\ngithub.com/acme/shop/internal/orders.Checkout(0xc0002, {0x5, 0x6})\n\t/src/internal/orders/handlers.go:88 +0x1d\nnet/http.HandlerFunc.ServeHTTP(0x0, {0x1, 0x2}, 0x3)\n\t/usr/local/go/src/net/http/server.go:2136 +0x29\n",
		want:  "v1:d56189c61a019751",
	},
	{
		name:  "Go built with -trimpath",
		typ:   "*errors.errorString",
		stack: "goroutine 7 [running]:\ngo.opentelemetry.io/otel/sdk/trace.recordStackTrace()\n\tgo.opentelemetry.io/otel/sdk@v1.28.0/trace/span.go:516 +0x5d\npanic({0x6b5e40?, 0x8e4f10?})\n\truntime/panic.go:770 +0x132\ngithub.com/acme/shop/internal/orders.Checkout(0xc0002)\n\tgithub.com/acme/shop/internal/orders/handlers.go:88 +0x1d\nnet/http.HandlerFunc.ServeHTTP(0x0, {0x1, 0x2}, 0x3)\n\tnet/http/server.go:2136 +0x29\ninternal/poll.(*FD).Read(0xc000)\n\tinternal/poll/fd_unix.go:165 +0x27a\n",
		want:  "v1:f2d47faccef99664",
	},
	{
		name:  "Go standard library outside /usr/local/go",
		typ:   "*net.OpError",
		stack: "goroutine 9 [running]:\ndatabase/sql.(*DB).QueryContext(0xc0001, {0x1, 0x2})\n\t/usr/lib/go-1.22/src/database/sql/sql.go:1749 +0x1f\ninternal/poll.(*FD).Read(0xc000)\n\t/usr/lib/go-1.22/src/internal/poll/fd_unix.go:165 +0x27a\nmain.(*server).checkout(0xc000010000, {0x1, 0x2})\n\t/app/cmd/server/main.go:120 +0x1d\n",
		want:  "v1:6243f03c384b722f",
	},
	{
		name:  "Promise.all frame between app frames",
		typ:   "Error",
		stack: "Error: upstream 503\n    at fetchItem (/app/dist/items.js:10:11)\n    at async Promise.all (index 3)\n    at async handler (/app/dist/routes.js:20:5)",
		want:  "v1:b54d4701500efdc7",
	},
	{
		name:  "Promise.allSettled frame, library frames only",
		typ:   "Error",
		stack: "Error: x\n    at async Promise.allSettled (index 5)\n    at /app/node_modules/pool/index.js:4:2",
		want:  "v1:e2466942666719f1",
	},
	{
		name:  "no frames, email in the message",
		typ:   "UserNotFoundError",
		stack: "UserNotFoundError: no user jane.doe+test@mail.example.com (id 4821)",
		want:  "v1:cc5358b087e7e8b6",
	},
	{
		name:  "no frames, 100 KB message",
		typ:   "QueryFailedError",
		stack: `QueryFailedError: invalid input syntax for type uuid: "` + strings.Repeat("a.", 50_000) + `"`,
		want:  "v1:e8595d3ebc33e830",
	},
	{
		name:  "no frames, message cut at 4096 code points",
		typ:   "LimitError",
		stack: "LimitError: 😀" + strings.Repeat(" ", 4094) + "tail",
		want:  "v1:e00ce25d1ad074dd",
	},
}

func TestComputeStackVectors(t *testing.T) {
	for _, v := range stackVectors {
		if got := ComputeStack(v.typ, StackMessage(v.stack), v.stack, "").Value; got != v.want {
			t.Errorf("%s: got %s, want %s", v.name, got, v.want)
		}
	}
}
