package plugin

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// An answer over the cap is an error, returned at once: draining the rest kept the connection
// (and a concurrency slot) busy until the 45-second client timeout.
func TestTempoGetDoesNotDrainAnOversizedAnswer(t *testing.T) {
	stop := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		chunk := []byte(strings.Repeat("x", 1024))
		for {
			if _, err := w.Write(chunk); err != nil {
				return
			}
			w.(http.Flusher).Flush()
			select {
			case <-stop:
				return
			case <-r.Context().Done():
				return
			case <-time.After(time.Millisecond):
			}
		}
	}))
	defer srv.Close()
	defer close(stop)
	api := &tempoAPI{base: srv.URL, client: srv.Client(), maxBody: 4 << 10}
	start := time.Now()
	_, err := api.get(context.Background(), "/api/search", nil)
	if err == nil || !strings.Contains(err.Error(), "more than") {
		t.Fatalf("err = %v, want an oversized-answer error", err)
	}
	if took := time.Since(start); took > 2*time.Second {
		t.Errorf("get took %v: it drained the oversized answer", took)
	}
}
