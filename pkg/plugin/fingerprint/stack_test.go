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
