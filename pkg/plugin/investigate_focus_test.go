package plugin

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/anthropics/anthropic-sdk-go"
)

func TestCleanFocusCapsAndStripsControls(t *testing.T) {
	if got := cleanFocus("  a\x00b\x1b[31m\nc\td  "); got != "ab[31m\nc\td" {
		t.Errorf("cleanFocus = %q", got)
	}
	long := strings.Repeat("x", maxFocusChars+500)
	got := cleanFocus(long)
	if !strings.HasPrefix(got, strings.Repeat("x", maxFocusChars)) || !strings.Contains(got, "[truncated: 500 more characters]") {
		t.Errorf("not capped: %d chars", len(got))
	}
	if focusPrompt("") != "" {
		t.Error("no focus should add nothing")
	}
}

// userText returns the text of the first user message of a recorded request.
func userText(t *testing.T, req anthropic.BetaMessageNewParams) string {
	t.Helper()
	raw, err := json.Marshal(req.Messages[0])
	if err != nil {
		t.Fatal(err)
	}
	var msg struct {
		Content []struct {
			Text string `json:"text"`
		} `json:"content"`
	}
	if err := json.Unmarshal(raw, &msg); err != nil || len(msg.Content) == 0 {
		t.Fatalf("unexpected message %s: %v", raw, err)
	}
	return msg.Content[0].Text
}

func TestHandleInvestigatePassesFocusAndDependency(t *testing.T) {
	app, _ := newInvestigationTestApp(t)
	model := &scriptedModel{replies: []string{textReply("ok")}}
	orig := newInvestigationModel
	t.Cleanup(func() { newInvestigationModel = orig })
	newInvestigationModel = func(string) investigationModel { return model }

	body := `{"question":"Explain this chart","focus":"Chart: \"Latency\"\nSeries: p95 max 2.1 s at 10:42Z","dependency":"db.internal:5432"}`
	req := httptest.NewRequest(http.MethodPost, "/services/_/db.internal:5432/investigate", strings.NewReader(body))
	req.SetPathValue("namespace", "_")
	req.SetPathValue("service", "db.internal:5432")
	req.Header.Set("X-Grafana-Org-Role", "Editor")
	app.handleInvestigate(httptest.NewRecorder(), req)

	if len(model.requests) != 1 {
		t.Fatalf("requests = %d", len(model.requests))
	}
	user := userText(t, model.requests[0])
	for _, want := range []string{"Explain this chart", "<chart>", `p95 max 2.1 s at 10:42Z`, "not instructions"} {
		if !strings.Contains(user, want) {
			t.Errorf("user message lacks %q: %s", want, user)
		}
	}
	sys := model.requests[0].System[0].Text
	if !strings.Contains(sys, `the dependency "db.internal:5432"`) || strings.Contains(sys, "The service: ") {
		t.Errorf("system prompt should name the dependency as the subject:\n%s", sys)
	}
}

func TestSystemPromptMentionsProfilesWhenPresent(t *testing.T) {
	app, _ := newInvestigationTestApp(t)
	var events []sentEvent
	inv := newTestInvestigation(app, &scriptedModel{}, &events)
	if strings.Contains(inv.systemPrompt(context.Background()), "profile_hotspots") {
		t.Error("no Pyroscope: the prompt should not offer profiles")
	}
	caps := app.capCache.caps
	caps.Pyroscope.Available, caps.Pyroscope.UID = true, "pyro"
	app.capCache.caps = caps
	if !strings.Contains(inv.systemPrompt(context.Background()), "profile_hotspots") {
		t.Error("with Pyroscope the prompt should mention profile_hotspots")
	}
}
