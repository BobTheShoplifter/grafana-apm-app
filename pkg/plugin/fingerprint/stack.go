package fingerprint

import (
	"regexp"
	"strconv"
	"strings"
)

// Stack-trace grouping for backend errors recorded on spans (exception.stacktrace on an
// "exception" span event). An error group is the exception type plus the top in-app frames
// of its stack, so the same error thrown from the same code is one group whatever its message
// says. Line and column numbers are left out: they move with every edit, and a group has to
// keep its identity across deploys for "new since this version" to mean anything.

// TierStackFrames groups by exception type plus the top in-app stack frames.
const TierStackFrames Tier = 1

// stackGroupFrames is how many frames, innermost first, make a group's identity: where the
// error was thrown and the two callers above it.
const stackGroupFrames = 3

// maxStackInput bounds the text parsed per stack trace.
const maxStackInput = 32 << 10

// StackFrame is one frame of a parsed stack trace. Line is the line in File (0 when the trace
// does not say); it never takes part in a group's identity, which has to survive edits.
type StackFrame struct {
	Function string `json:"function,omitempty"`
	File     string `json:"file,omitempty"`
	Line     int    `json:"line,omitempty"`
	InApp    bool   `json:"inApp"`
}

// String renders the frame as "function (file)", or whichever half is known.
func (f StackFrame) String() string {
	switch {
	case f.Function != "" && f.File != "":
		return f.Function + " (" + f.File + ")"
	case f.Function != "":
		return f.Function
	default:
		return f.File
	}
}

var (
	// V8 (Node.js): "    at fn (file:line:col)" or "    at file:line:col".
	reV8Call     = regexp.MustCompile(`^at (?:async )?(?:new )?(.+?) \((.*)\)$`)
	reV8Location = regexp.MustCompile(`^at (?:async )?(\S+)$`)
	// V8's frame for a Promise combinator, at the element that failed: "at async Promise.all (index 3)".
	reV8PromiseIndex = regexp.MustCompile(`^index \d+$`)
	// JVM: "\tat com.example.Foo.bar(Foo.java:42)"; no space before the parenthesis.
	reJVM = regexp.MustCompile(`^at ([^\s()]+)\(([^)]*)\)$`)
	// .NET: "   at Ns.Type.Method(Args) in /src/File.cs:line 42".
	reDotNet = regexp.MustCompile(`^at ([^\s(]+)\([^)]*\)(?: in (.+?):line (\d+))?$`)
	// Python: '  File "/app/x.py", line 12, in handler'.
	rePython = regexp.MustCompile(`^File "(.+?)", line (\d+), in (.+)$`)
	// Ruby: "/app/x.rb:12:in 'method'" (or a backtick before the method).
	reRuby = regexp.MustCompile("^(.+?):(\\d+):in [`'](.+)'$")
	// Go (runtime.Stack): a function line, then "\t/path/file.go:12 +0x1d".
	reGoFunc = regexp.MustCompile(`^(\S+)\([^()]*\)$`)
	reGoFile = regexp.MustCompile(`^\t(\S+?):(\d+)(?: \+0x[0-9a-f]+)?$`)
	// A trailing ":line" or ":line:col"; the group is the line.
	reLineCol = regexp.MustCompile(`:(\d+)(?::\d+)?$`)
)

// ParseStack reads the frames of a stack trace as OpenTelemetry SDKs record it, innermost
// first: V8 (Node.js), the JVM, .NET, Python, Ruby and Go. Lines that are not frames (the
// message, "Caused by:", "... 5 more") are skipped.
func ParseStack(stack string) []StackFrame {
	if len(stack) > maxStackInput {
		stack = stack[:maxStackInput]
	}
	lines := strings.Split(strings.ReplaceAll(stack, "\r\n", "\n"), "\n")
	var frames []StackFrame
	python := false
	for i := 0; i < len(lines); i++ {
		raw := lines[i]
		line := strings.TrimSpace(raw)
		if line == "" {
			continue
		}
		if m := rePython.FindStringSubmatch(line); m != nil {
			python = true
			frames = append(frames, withLine(pathFrame(m[3], m[1]), m[2]))
			continue
		}
		if f, ok := parseAtFrame(line); ok {
			frames = append(frames, f)
			continue
		}
		if m := reRuby.FindStringSubmatch(line); m != nil {
			frames = append(frames, withLine(pathFrame(m[3], m[1]), m[2]))
			continue
		}
		if i+1 < len(lines) && !strings.HasPrefix(raw, "\t") {
			if fm := reGoFunc.FindStringSubmatch(line); fm != nil {
				if pm := reGoFile.FindStringSubmatch(lines[i+1]); pm != nil {
					frames = append(frames, withLine(goFrame(fm[1], pm[1]), pm[2]))
					i++
				}
			}
		}
	}
	if python {
		// Python prints the outermost call first.
		for l, r := 0, len(frames)-1; l < r; l, r = l+1, r-1 {
			frames[l], frames[r] = frames[r], frames[l]
		}
	}
	return frames
}

// parseAtFrame reads the "at ..." frame formats of V8, the JVM and .NET.
func parseAtFrame(line string) (StackFrame, bool) {
	if !strings.HasPrefix(line, "at ") {
		return StackFrame{}, false
	}
	if m := reJVM.FindStringSubmatch(line); m != nil && !strings.Contains(m[2], "/") {
		return jvmFrame(m[1]), true
	}
	if m := reDotNet.FindStringSubmatch(line); m != nil && (m[2] != "" || strings.Contains(m[1], ".")) && !strings.Contains(line, " (") {
		f := withLine(StackFrame{Function: m[1], File: m[2]}, m[3])
		f.InApp = !hasAnyPrefix(m[1], dotNetLibraryPrefixes) && (m[2] == "" || isInAppPath(m[2]))
		return f, true
	}
	if m := reV8Call.FindStringSubmatch(line); m != nil {
		if reV8PromiseIndex.MatchString(m[2]) {
			// Not app code, and the index must not split one throw site into a group per element.
			return StackFrame{Function: strings.TrimSpace(m[1])}, true
		}
		file, ln := splitLocation(m[2])
		return withLine(pathFrame(m[1], file), ln), true
	}
	if m := reV8Location.FindStringSubmatch(line); m != nil {
		file, ln := splitLocation(m[1])
		return withLine(pathFrame("", file), ln), true
	}
	return StackFrame{}, false
}

// splitLocation separates "file:line:col" into the file and the line ("" when it has none).
func splitLocation(loc string) (file, line string) {
	loc = strings.TrimSpace(loc)
	// "eval at fn (file:1:2), <anonymous>:3:4" — keep the outer location.
	if i := strings.LastIndex(loc, "("); i >= 0 && strings.HasSuffix(loc, ")") {
		loc = loc[i+1 : len(loc)-1]
	}
	loc = strings.TrimPrefix(loc, "file://")
	if m := reLineCol.FindStringSubmatchIndex(loc); m != nil {
		return loc[:m[0]], loc[m[2]:m[3]]
	}
	return loc, ""
}

// withLine sets the frame's line from its decimal text; anything else leaves it 0.
func withLine(f StackFrame, line string) StackFrame {
	if n, err := strconv.Atoi(line); err == nil && n > 0 {
		f.Line = n
	}
	return f
}

func pathFrame(function, file string) StackFrame {
	return StackFrame{Function: strings.TrimSpace(function), File: file, InApp: isInAppPath(file)}
}

func jvmFrame(function string) StackFrame {
	// Java 9+ prefixes platform frames with their module: "java.base/java.lang.Thread.run".
	name := function
	if i := strings.LastIndex(name, "/"); i >= 0 {
		name = name[i+1:]
	}
	return StackFrame{Function: function, InApp: !hasAnyPrefix(name, jvmLibraryPrefixes) && !hasAnyPrefix(name, dotNetLibraryPrefixes)}
}

func goFrame(function, file string) StackFrame {
	return StackFrame{Function: function, File: file, InApp: isInAppPath(file) && !goLibraryFrame(function, file)}
}

var jvmLibraryPrefixes = []string{
	"java.", "javax.", "jakarta.", "jdk.", "sun.", "com.sun.", "kotlin.", "kotlinx.", "scala.",
	"org.springframework.", "org.apache.", "io.netty.", "reactor.", "io.reactivex.", "org.hibernate.",
	"com.zaxxer.", "com.fasterxml.", "io.opentelemetry.", "io.grpc.", "okhttp3.", "okio.", "org.eclipse.",
	"org.glassfish.", "io.ktor.", "io.micrometer.", "ch.qos.", "org.slf4j.", "com.google.", "io.undertow.",
	"org.jboss.", "net.bytebuddy.", "feign.", "retrofit2.", "io.vertx.", "akka.", "org.postgresql.",
	"com.mysql.", "oracle.", "org.mariadb.", "org.flywaydb.", "org.junit.", "graphql.", "com.netflix.",
}

var dotNetLibraryPrefixes = []string{"System.", "Microsoft.", "Npgsql.", "Grpc.", "Polly.", "Newtonsoft."}

// libraryPathMarkers mark a frame's file as a dependency, the runtime or generated code.
var libraryPathMarkers = []string{
	"node:", "/site-packages/", "/dist-packages/", "/lib/python", "<frozen ", "/usr/local/go/src/",
	"/go/pkg/mod/", "/vendor/", "/gems/", "/rubygems/", "<internal:",
}

// isInAppPath extends the browser-frame rules (IsInAppFrame) with server runtimes'
// dependency and standard-library locations.
func isInAppPath(file string) bool {
	if !IsInAppFrame(file) {
		return false
	}
	p := strings.ToLower(file)
	if p == "native" || strings.HasPrefix(p, "native ") {
		return false
	}
	// Node's own modules: "node:internal/..." (a marker), or a bare "internal/..." before Node
	// 16, as is a -trimpath Go standard-library file. Further in, internal/ is an app directory
	// (Go's /app/internal/ layout, a Node app's dist/internal/).
	if strings.HasPrefix(p, "internal/") {
		return false
	}
	for _, m := range libraryPathMarkers {
		if strings.Contains(p, m) {
			return false
		}
	}
	return true
}

// goStdRoots are the first path elements of Go's standard-library packages.
var goStdRoots = map[string]bool{
	"archive": true, "bufio": true, "builtin": true, "bytes": true, "cmp": true, "compress": true,
	"container": true, "context": true, "crypto": true, "database": true, "debug": true, "embed": true,
	"encoding": true, "errors": true, "expvar": true, "flag": true, "fmt": true, "go": true, "hash": true,
	"html": true, "image": true, "index": true, "internal": true, "io": true, "iter": true, "log": true,
	"maps": true, "math": true, "mime": true, "net": true, "os": true, "path": true, "plugin": true,
	"reflect": true, "regexp": true, "runtime": true, "slices": true, "sort": true, "strconv": true,
	"strings": true, "structs": true, "sync": true, "syscall": true, "testing": true, "text": true,
	"time": true, "unicode": true, "unique": true, "unsafe": true, "vendor": true, "weak": true,
}

// reGoModuleVersion is the version in a module's directory ("github.com/x/y@v1.2.3/z.go").
var reGoModuleVersion = regexp.MustCompile(`@v\d+\.\d+\.\d+`)

// goLibraryFrame is a Go standard-library or module frame the path markers miss: a function in
// a standard-library package (wherever GOROOT is), a -trimpath standard-library file
// ("runtime/proc.go", "net/http/server.go"), a module file outside /go/pkg/mod/ (with
// -trimpath, "github.com/x/y@v1.2.3/z.go"), or a file in a GOROOT's runtime or net/http.
// The app's own files carry no version, and its functions its module path, so an app laid
// out as /src/internal/... stays in-app.
func goLibraryFrame(function, file string) bool {
	return goStdRoots[firstPathElement(goPackage(function))] || goStdRoots[firstPathElement(file)] ||
		reGoModuleVersion.MatchString(file) ||
		strings.Contains(file, "/src/runtime/") || strings.Contains(file, "/src/net/http/")
}

// goPackage is the import path of a function as Go prints it in a stack:
// "net/http.(*conn).serve" is in "net/http", "main.run" in "main".
func goPackage(function string) string {
	slash := strings.LastIndex(function, "/") + 1
	if dot := strings.Index(function[slash:], "."); dot >= 0 {
		return function[:slash+dot]
	}
	return function
}

// firstPathElement is p up to its first slash ("" for an absolute path).
func firstPathElement(p string) string {
	first, _, _ := strings.Cut(p, "/")
	return first
}

func hasAnyPrefix(s string, prefixes []string) bool {
	for _, p := range prefixes {
		if strings.HasPrefix(s, p) {
			return true
		}
	}
	return false
}

// GroupFrames are the frames that identify a stack: the top in-app frames, or the top frames
// when none is in-app (an error raised and caught inside a library).
func GroupFrames(frames []StackFrame) []StackFrame {
	var out []StackFrame
	for _, f := range frames {
		if f.InApp {
			out = append(out, f)
			if len(out) == stackGroupFrames {
				return out
			}
		}
	}
	if len(out) > 0 {
		return out
	}
	if len(frames) > stackGroupFrames {
		return frames[:stackGroupFrames]
	}
	return frames
}

// ComputeStack is the identity of an error recorded with a stack trace: its type and the top
// in-app frames (function and file). Errors without a usable stack fall back to Compute (type
// and normalized message). where names the span the error was recorded on and only counts when
// neither a stack nor a message is known.
func ComputeStack(exType, message, stack, where string) Result {
	frames := GroupFrames(ParseStack(stack))
	exType = strings.TrimSpace(exType)
	if len(frames) == 0 {
		if strings.TrimSpace(message) == "" && strings.TrimSpace(where) != "" {
			r := Compute(Event{Type: exType})
			r.Value = hashFingerprint(TierTypeMessage, exType, "\x00where", strings.TrimSpace(where))
			return r
		}
		return Compute(Event{Type: exType, Value: message})
	}
	inputs := make([]string, 0, len(frames)+1)
	inputs = append(inputs, exType)
	for _, f := range frames {
		inputs = append(inputs, f.Function+"\x00"+f.File)
	}
	return Result{
		Value: hashFingerprint(TierStackFrames, inputs...),
		Tier:  TierStackFrames,
		Title: buildTitle(Event{Type: exType, Value: message}),
	}
}

// StackMessage is the message an exception's stack trace starts with ("Type: message" on the
// first line for V8 and the JVM, the last line for Python), for errors recorded without
// exception.message. Empty when the stack does not carry one.
func StackMessage(stack string) string {
	lines := strings.Split(strings.ReplaceAll(stack, "\r\n", "\n"), "\n")
	pick := ""
	for _, l := range lines {
		if strings.TrimSpace(l) != "" {
			pick = strings.TrimSpace(l)
			break
		}
	}
	if strings.HasPrefix(pick, "Traceback ") {
		pick = ""
		for i := len(lines) - 1; i >= 0; i-- {
			if l := strings.TrimSpace(lines[i]); l != "" {
				pick = l
				break
			}
		}
	}
	if _, ok := parseAtFrame(pick); ok || rePython.MatchString(pick) {
		return ""
	}
	if _, msg, found := strings.Cut(pick, ": "); found {
		return strings.TrimSpace(msg)
	}
	return ""
}
