package fingerprint

import (
	"strings"
	"testing"
)

const nodeStack = `OrderNotFoundError: No order 4711 for customer "c-19"
    at OrderService.get (/app/dist/src/orders/order.service.js:38:19)
    at process.processTicksAndRejections (node:internal/process/task_queues:104:5)
    at async OrderController.get (/app/dist/src/orders/order.controller.js:30:47)
    at async /app/node_modules/.pnpm/@nestjs+core@11.2.10/node_modules/@nestjs/core/router/router-execution-context.js:63:48`

func TestParseStackNode(t *testing.T) {
	frames := ParseStack(nodeStack)
	if len(frames) != 4 {
		t.Fatalf("got %d frames: %+v", len(frames), frames)
	}
	want := []StackFrame{
		{Function: "OrderService.get", File: "/app/dist/src/orders/order.service.js", Line: 38, InApp: true},
		{Function: "process.processTicksAndRejections", File: "node:internal/process/task_queues", Line: 104, InApp: false},
		{Function: "OrderController.get", File: "/app/dist/src/orders/order.controller.js", Line: 30, InApp: true},
		{File: "/app/node_modules/.pnpm/@nestjs+core@11.2.10/node_modules/@nestjs/core/router/router-execution-context.js", Line: 63, InApp: false},
	}
	for i, w := range want {
		if frames[i] != w {
			t.Errorf("frame %d = %+v, want %+v", i, frames[i], w)
		}
	}
	g := GroupFrames(frames)
	if len(g) != 2 || g[0].Function != "OrderService.get" || g[1].Function != "OrderController.get" {
		t.Errorf("group frames = %+v", g)
	}
}

func TestParseStackJVM(t *testing.T) {
	stack := "java.lang.IllegalStateException: boom\n" +
		"\tat com.example.orders.OrderService.place(OrderService.kt:42)\n" +
		"\tat java.base/java.lang.Thread.run(Thread.java:833)\n" +
		"\tat org.springframework.web.servlet.FrameworkServlet.service(FrameworkServlet.java:1)\n" +
		"Caused by: java.io.IOException: closed\n" +
		"\t... 3 more"
	frames := ParseStack(stack)
	if len(frames) != 3 {
		t.Fatalf("got %d frames: %+v", len(frames), frames)
	}
	if !frames[0].InApp || frames[0].Function != "com.example.orders.OrderService.place" || frames[0].File != "" {
		t.Errorf("app frame = %+v", frames[0])
	}
	if frames[1].InApp || frames[2].InApp {
		t.Errorf("library frames marked in-app: %+v", frames[1:])
	}
}

func TestParseStackPythonGoDotNetRuby(t *testing.T) {
	py := "Traceback (most recent call last):\n" +
		"  File \"/usr/lib/python3.12/site-packages/flask/app.py\", line 10, in dispatch\n" +
		"  File \"/app/handlers.py\", line 12, in checkout\n" +
		"KeyError: 'cart'"
	frames := ParseStack(py)
	if len(frames) != 2 || frames[0].Function != "checkout" || !frames[0].InApp || frames[1].InApp {
		t.Errorf("python frames (innermost first) = %+v", frames)
	}
	if got := StackMessage(py); got != "'cart'" {
		t.Errorf("python message = %q", got)
	}

	goStack := "goroutine 1 [running]:\n" +
		"main.(*server).checkout(0xc000010000, {0x1, 0x2})\n" +
		"\t/src/app/server.go:120 +0x1d\n" +
		"net/http.HandlerFunc.ServeHTTP(0x0)\n" +
		"\t/usr/local/go/src/net/http/server.go:2136 +0x29\n"
	frames = ParseStack(goStack)
	if len(frames) != 2 || frames[0].Function != "main.(*server).checkout" || frames[0].File != "/src/app/server.go" || !frames[0].InApp || frames[1].InApp {
		t.Errorf("go frames = %+v", frames)
	}

	dotnet := "System.InvalidOperationException: nope\n" +
		"   at Shop.Orders.OrderService.Place(Order order) in /src/Orders/OrderService.cs:line 42\n" +
		"   at System.Threading.Tasks.Task.Run()"
	frames = ParseStack(dotnet)
	if len(frames) != 2 || frames[0].Function != "Shop.Orders.OrderService.Place" || frames[0].File != "/src/Orders/OrderService.cs" || !frames[0].InApp || frames[1].InApp {
		t.Errorf(".NET frames = %+v", frames)
	}

	ruby := "/app/models/order.rb:12:in 'place'\n/usr/lib/ruby/gems/3.3.0/gems/rack/lib/rack.rb:4:in 'call'"
	frames = ParseStack(ruby)
	if len(frames) != 2 || frames[0].Function != "place" || !frames[0].InApp || frames[1].InApp {
		t.Errorf("ruby frames = %+v", frames)
	}
}

// goInternalStack is a Go service with the usual internal/ layout, built in /src, recording
// an error with the OpenTelemetry SDK's stack trace.
func goInternalStack(handler string) string {
	return "goroutine 42 [running]:\n" +
		"go.opentelemetry.io/otel/sdk/trace.recordStackTrace()\n" +
		"\t/go/pkg/mod/go.opentelemetry.io/otel/sdk@v1.28.0/trace/span.go:516 +0x5d\n" +
		"go.opentelemetry.io/otel/sdk/trace.(*recordingSpan).RecordError(0xc0001, {0x1, 0x2}, {0x0, 0x0, 0x0})\n" +
		"\t/go/pkg/mod/go.opentelemetry.io/otel/sdk@v1.28.0/trace/span.go:487 +0x2aa\n" +
		"github.com/acme/shop/internal/tracing.Fail({0x1, 0x2}, {0x3, 0x4})\n" +
		"\t/src/internal/tracing/errors.go:20 +0x51\n" +
		"github.com/acme/shop/internal/orders." + handler + "(0xc0002, {0x5, 0x6})\n" +
		"\t/src/internal/orders/handlers.go:88 +0x1d\n" +
		"net/http.HandlerFunc.ServeHTTP(0x0, {0x1, 0x2}, 0x3)\n" +
		"\t/usr/local/go/src/net/http/server.go:2136 +0x29\n"
}

const goTrimpathStack = "goroutine 7 [running]:\n" +
	"go.opentelemetry.io/otel/sdk/trace.recordStackTrace()\n" +
	"\tgo.opentelemetry.io/otel/sdk@v1.28.0/trace/span.go:516 +0x5d\n" +
	"panic({0x6b5e40?, 0x8e4f10?})\n" +
	"\truntime/panic.go:770 +0x132\n" +
	"github.com/acme/shop/internal/orders.Checkout(0xc0002)\n" +
	"\tgithub.com/acme/shop/internal/orders/handlers.go:88 +0x1d\n" +
	"shop/internal/billing.Charge(0xc0003)\n" +
	"\tshop/internal/billing/charge.go:12 +0x2c\n" +
	"net/http.HandlerFunc.ServeHTTP(0x0, {0x1, 0x2}, 0x3)\n" +
	"\tnet/http/server.go:2136 +0x29\n" +
	"internal/poll.(*FD).Read(0xc000)\n" +
	"\tinternal/poll/fd_unix.go:165 +0x27a\n" +
	"runtime.goexit({})\n" +
	"\truntime/asm_amd64.s:1700 +0x1\n"

const goOtherGorootStack = "goroutine 9 [running]:\n" +
	"database/sql.(*DB).QueryContext(0xc0001, {0x1, 0x2})\n" +
	"\t/usr/lib/go-1.22/src/database/sql/sql.go:1749 +0x1f\n" +
	"internal/poll.(*FD).Read(0xc000)\n" +
	"\t/usr/lib/go-1.22/src/internal/poll/fd_unix.go:165 +0x27a\n" +
	"main.(*server).checkout(0xc000010000, {0x1, 0x2})\n" +
	"\t/app/cmd/server/main.go:120 +0x1d\n"

const nodeInternalDirStack = "TypeError: x is undefined\n" +
	"    at PriceService.quote (/app/dist/internal/pricing/price.service.js:10:11)\n" +
	"    at processTicksAndRejections (internal/process/task_queues.js:95:5)\n" +
	"    at async QuoteController.get (/app/dist/internal/pricing/quote.controller.js:20:5)\n" +
	"    at process.processTicksAndRejections (node:internal/process/task_queues:104:5)"

// An internal/ directory is the app's own code; Node's and Go's own internal/ packages, and
// Go modules under -trimpath, are not.
func TestParseStackInternalAndTrimpathFrames(t *testing.T) {
	cases := []struct {
		name, stack string
		inApp       []bool
	}{
		{"go internal/ layout", goInternalStack("Checkout"), []bool{false, false, true, true, false}},
		{"go -trimpath", goTrimpathStack, []bool{false, false, true, true, false, false, false}},
		{"go standard library outside /usr/local/go", goOtherGorootStack, []bool{false, false, true}},
		{"node app under internal/", nodeInternalDirStack, []bool{true, false, true, false}},
	}
	for _, c := range cases {
		frames := ParseStack(c.stack)
		if len(frames) != len(c.inApp) {
			t.Errorf("%s: got %d frames, want %d: %+v", c.name, len(frames), len(c.inApp), frames)
			continue
		}
		for i, want := range c.inApp {
			if frames[i].InApp != want {
				t.Errorf("%s: frame %d %s in-app = %v, want %v", c.name, i, frames[i], frames[i].InApp, want)
			}
		}
	}
	checkout := ComputeStack("*errors.errorString", "", goInternalStack("Checkout"), "POST /checkout")
	refund := ComputeStack("*errors.errorString", "", goInternalStack("Refund"), "POST /refund")
	if checkout.Value == refund.Value {
		t.Error("errors from two handlers under internal/ must not merge")
	}
}

// V8 numbers a Promise combinator's frame by the element that failed; that is not app code
// and must not split a throw site.
func TestParseStackPromiseCombinator(t *testing.T) {
	stack := func(frame string) string {
		return "Error: upstream 503\n" +
			"    at fetchItem (/app/dist/items.js:10:11)\n" +
			"    at " + frame + "\n" +
			"    at async handler (/app/dist/routes.js:20:5)"
	}
	frames := ParseStack(stack("async Promise.all (index 3)"))
	if len(frames) != 3 || frames[1] != (StackFrame{Function: "Promise.all"}) || !frames[0].InApp || !frames[2].InApp {
		t.Errorf("frames = %+v", frames)
	}
	a := ComputeStack("Error", "", stack("async Promise.all (index 3)"), "")
	b := ComputeStack("Error", "", stack("async Promise.all (index 7)"), "")
	c := ComputeStack("Error", "", stack("async Promise.allSettled (index 0)"), "")
	if a.Value != b.Value || a.Value != c.Value {
		t.Errorf("one throw site split by the combinator: %s %s %s", a.Value, b.Value, c.Value)
	}
	// With no app frame the top frames are the identity; the index still must not count.
	lib := func(i string) string {
		return "Error: x\n    at async Promise.any (index " + i + ")\n    at /app/node_modules/pool/index.js:4:2"
	}
	if x, y := ComputeStack("Error", "", lib("0"), ""), ComputeStack("Error", "", lib("5"), ""); x.Value != y.Value {
		t.Errorf("library-only stack split by the index: %s %s", x.Value, y.Value)
	}
}

func TestComputeStackGroupsByFramesNotMessage(t *testing.T) {
	other := strings.Replace(nodeStack, `No order 4711 for customer "c-19"`, `No order 99 for customer "c-7"`, 1)
	moved := strings.Replace(nodeStack, "order.service.js:38:19", "order.service.js:52:7", 1)
	a := ComputeStack("OrderNotFoundError", "No order 4711", nodeStack, "OrderService.get")
	b := ComputeStack("OrderNotFoundError", "No order 99", other, "OrderService.get")
	c := ComputeStack("OrderNotFoundError", "No order 4711", moved, "OrderService.get")
	if a.Tier != TierStackFrames || a.Value != b.Value || a.Value != c.Value {
		t.Errorf("same throw site should be one group across messages and line moves: %v %v %v", a, b, c)
	}
	if d := ComputeStack("TimeoutError", "x", nodeStack, ""); d.Value == a.Value {
		t.Error("another type from the same place must be another group")
	}
	elsewhere := strings.Replace(nodeStack, "OrderController.get", "AdminController.get", 1)
	if e := ComputeStack("OrderNotFoundError", "x", elsewhere, ""); e.Value == a.Value {
		t.Error("another call path must be another group")
	}
	if a.Title != "OrderNotFoundError: No order <num>" {
		t.Errorf("title = %q", a.Title)
	}
}

func TestComputeStackFallsBack(t *testing.T) {
	msg := ComputeStack("TypeError", "x is undefined", "", "")
	if msg.Value != Compute(Event{Type: "TypeError", Value: "x is undefined"}).Value {
		t.Errorf("no stack should group like Compute: %+v", msg)
	}
	a := ComputeStack("AuthError", "", "", "AuthService.verify")
	b := ComputeStack("AuthError", "", "", "TokenGuard.check")
	if a.Value == b.Value {
		t.Error("type-only errors recorded on different spans must not merge")
	}
}

func TestStackMessage(t *testing.T) {
	if got := StackMessage(nodeStack); got != `No order 4711 for customer "c-19"` {
		t.Errorf("node message = %q", got)
	}
	if got := StackMessage("    at foo (/app/x.js:1:1)"); got != "" {
		t.Errorf("a frame is not a message: %q", got)
	}
	if got := StackMessage(""); got != "" {
		t.Errorf("empty = %q", got)
	}
}
