package fingerprint

import "testing"

func TestParseStackKeepsLines(t *testing.T) {
	cases := []struct {
		name, stack string
		file        string
		line        int
	}{
		{"v8 call", "Error: x\n    at Svc.run (/app/src/svc.ts:42:7)", "/app/src/svc.ts", 42},
		{"v8 location", "Error: x\n    at /app/src/svc.ts:9:1", "/app/src/svc.ts", 9},
		{"v8 no column", "Error: x\n    at Svc.run (/app/src/svc.ts:42)", "/app/src/svc.ts", 42},
		{"v8 file url", "Error: x\n    at Svc.run (file:///app/src/svc.mjs:5:2)", "/app/src/svc.mjs", 5},
		{"python", "Traceback (most recent call last):\n  File \"/app/shop/views.py\", line 12, in checkout\nKeyError: 'cart'", "/app/shop/views.py", 12},
		{"go", "goroutine 1 [running]:\nmain.run()\n\t/src/cmd/main.go:120 +0x1d\n", "/src/cmd/main.go", 120},
		{".NET", "System.Exception: x\n   at Shop.Orders.Svc.Place(Order o) in /src/Orders/Svc.cs:line 42", "/src/Orders/Svc.cs", 42},
		{"ruby", "/app/models/order.rb:17:in 'place'", "/app/models/order.rb", 17},
		{"no line", "Error: x\n    at native", "native", 0},
	}
	for _, c := range cases {
		frames := ParseStack(c.stack)
		if len(frames) == 0 || frames[0].File != c.file || frames[0].Line != c.line {
			t.Errorf("%s: frames = %+v, want %s line %d", c.name, frames, c.file, c.line)
		}
	}
	// The line never changes a group: the same throw site after an edit is the same group.
	a := ComputeStack("E", "", "E: x\n    at A.b (/app/src/a.ts:10:1)", "")
	b := ComputeStack("E", "", "E: x\n    at A.b (/app/src/a.ts:99:1)", "")
	if a.Value != b.Value {
		t.Error("a moved line must stay in the same group")
	}
}
