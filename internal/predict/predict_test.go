package predict

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/trick77/toolkit/llmwire/llmwiretest"
)

// service is a Service on a fake model that answers reply, 3 calls a day.
func service(t *testing.T, reply string) (*Service, *llmwiretest.Server) {
	t.Helper()
	srv := llmwiretest.NewServer(t)
	srv.SetReply(reply)
	s, err := New(Options{Client: srv.Client(), Model: llmwiretest.ChatModel, DailyCalls: 3, Loc: zurich})
	if err != nil {
		t.Fatal(err)
	}
	return s, srv
}

func TestCall(t *testing.T) {
	s, srv := service(t, `{"text":"x"}`)
	ask := func() error {
		_, err := s.call(t.Context(), "digest", digestSchema, digestPrompt, Digest{Week: "48"}, 600)
		return err
	}
	if err := ask(); err != nil {
		t.Fatal(err)
	}
	req := srv.Last()
	if rf, _ := req.Body["response_format"].(map[string]any); rf["type"] != "json_schema" {
		t.Errorf("response_format %v", req.Body["response_format"])
	}
	if req.Reasoning() != llmwiretest.BalancedSent {
		t.Errorf("reasoning %q", req.Reasoning())
	}
	if msgs, _ := json.Marshal(req.Body["messages"]); !strings.Contains(string(msgs), `\"week\":\"48\"`) {
		t.Errorf("input lacks the data: %.300s", msgs)
	}
	// Budget: 3 a day, the 4th is refused before it reaches the model.
	for range 2 {
		if err := ask(); err != nil {
			t.Fatal(err)
		}
	}
	if err := ask(); !errors.Is(err, errBudget) || len(srv.Requests()) != 3 {
		t.Errorf("budget not enforced: %v, %d requests", err, len(srv.Requests()))
	}
}
