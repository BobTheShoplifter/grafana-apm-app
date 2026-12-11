package plugin

import "strconv"

// The protocols a failed request's status code belongs to.
const (
	protocolHTTP = "http"
	protocolGRPC = "grpc"
)

// grpcStatusNames are the gRPC status codes' names, by code (google.rpc.Code).
var grpcStatusNames = []string{
	"OK", "CANCELLED", "UNKNOWN", "INVALID_ARGUMENT", "DEADLINE_EXCEEDED", "NOT_FOUND",
	"ALREADY_EXISTS", "PERMISSION_DENIED", "RESOURCE_EXHAUSTED", "FAILED_PRECONDITION", "ABORTED",
	"OUT_OF_RANGE", "UNIMPLEMENTED", "INTERNAL", "UNAVAILABLE", "DATA_LOSS", "UNAUTHENTICATED",
}

// spanStatus is the status code a span metric series carries and its protocol: the gRPC
// status code, else the HTTP one under either of its names, else none. A gRPC span without a
// code still has protocol "grpc". gRPC's own code goes first: the HTTP status of a gRPC call
// is 200 whatever its outcome.
func (a *App) spanStatus(labels map[string]string) (code, protocol string) {
	l := a.otelCfg.Labels
	if c := labels[l.RPCGRPCStatusCode]; c != "" {
		return c, protocolGRPC
	}
	if c := labels[l.HTTPStatusCode]; c != "" {
		return c, protocolHTTP
	}
	if c := labels[l.HTTPStatusCodeOld]; c != "" {
		return c, protocolHTTP
	}
	if labels[l.RPCSystem] == protocolGRPC {
		return "", protocolGRPC
	}
	return "", ""
}

// hasStatus is whether a series tells its requests' status: it has a code, or is a gRPC span
// (one that failed without a code has none to tell).
func (a *App) hasStatus(s smSeries) bool {
	code, protocol := a.spanStatus(s.labels)
	return code != "" || protocol != ""
}

// grpcCodeName is a gRPC status code with its name ("13 INTERNAL"), the bare code for one gRPC
// does not define.
func grpcCodeName(code string) string {
	if n, err := strconv.Atoi(code); err == nil && n >= 0 && n < len(grpcStatusNames) {
		return code + " " + grpcStatusNames[n]
	}
	return code
}

// statusName names a status in the "Errors by status code" chart: an HTTP code as is ("500"),
// a gRPC one with its name ("13 INTERNAL"), "no status code (gRPC)" for a gRPC request without
// one and "" for a request without any (the chart's "no status code"). The frontend names the
// TraceQL chart's series the same way (statusCodeName in endpointScene.ts).
func statusName(code, protocol string) string {
	switch {
	case protocol != protocolGRPC:
		return code
	case code == "":
		return "no status code (gRPC)"
	default:
		return grpcCodeName(code)
	}
}

// statusText names a status in text: "HTTP 500", "gRPC 13 INTERNAL", "gRPC without a status
// code" or "no status".
func statusText(code, protocol string) string {
	switch {
	case protocol == protocolGRPC && code == "":
		return "gRPC without a status code"
	case protocol == protocolGRPC:
		return "gRPC " + grpcCodeName(code)
	case code != "":
		return "HTTP " + code
	default:
		return "no status"
	}
}
