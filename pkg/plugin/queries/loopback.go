package queries

import (
	"crypto/tls"
	"net"
	"net/http"
	"time"
)

// Grafana can serve HTTPS itself (server.protocol https or h2; h2 also lifts its frontend's
// limit of five requests at a time). Its certificate is then issued for its public name, or is
// self-signed, and cannot verify for localhost, where the plugin calls it. So an HTTPS request
// to a loopback address skips certificate verification: the connection never leaves the pod.
// Every other host is verified as usual.

// loopbackTLSTransport carries HTTPS requests to loopback addresses only.
var loopbackTLSTransport = &http.Transport{
	MaxIdleConns:        50,
	MaxIdleConnsPerHost: 10,
	IdleConnTimeout:     90 * time.Second,
	DialContext: (&net.Dialer{
		Timeout:   10 * time.Second,
		KeepAlive: 30 * time.Second,
	}).DialContext,
	ForceAttemptHTTP2: true,
	// Only ever used for loopback hosts (loopbackAware), see above.
	TLSClientConfig: &tls.Config{InsecureSkipVerify: true, MinVersion: tls.VersionTLS12}, //nolint:gosec
}

// IsLoopbackHost says whether host (no port) names this machine: localhost or a loopback IP.
func IsLoopbackHost(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// LoopbackAware sends HTTPS requests for loopback hosts through loopbackTLSTransport and
// everything else through base (http.DefaultTransport when nil).
func LoopbackAware(base http.RoundTripper) http.RoundTripper {
	if base == nil {
		base = http.DefaultTransport
	}
	return loopbackAware{base: base}
}

type loopbackAware struct {
	base http.RoundTripper
}

func (t loopbackAware) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL != nil && req.URL.Scheme == "https" && IsLoopbackHost(req.URL.Hostname()) {
		return loopbackTLSTransport.RoundTrip(req)
	}
	return t.base.RoundTrip(req)
}

// ServesTLS says whether the server at addr (host:port) completes a TLS handshake within
// timeout: whether Grafana on localhost serves HTTPS.
func ServesTLS(addr string, timeout time.Duration) bool {
	d := &net.Dialer{Timeout: timeout}
	// A probe of this pod's own Grafana port; nothing is sent over the connection.
	conn, err := tls.DialWithDialer(d, "tcp", addr, &tls.Config{InsecureSkipVerify: true, MinVersion: tls.VersionTLS12}) //nolint:gosec
	if err != nil {
		return false
	}
	_ = conn.Close()
	return true
}
