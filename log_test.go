package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/trick77/ovh-restock/internal/watch"
)

// captureLog sends the service's log to a buffer for the rest of the test.
func captureLog(t *testing.T, person bool) *bytes.Buffer {
	t.Helper()
	before := slog.Default()
	t.Cleanup(func() { slog.SetDefault(before) })
	var b bytes.Buffer
	if err := setupLog(&b, person); err != nil {
		t.Fatal(err)
	}
	return &b
}

// logLines are the ECS lines in b by message; one that is no JSON object or names no service fails the test.
func logLines(t *testing.T, b *bytes.Buffer) map[string]map[string]any {
	t.Helper()
	lines := map[string]map[string]any{}
	for l := range strings.Lines(b.String()) {
		var m map[string]any
		if err := json.Unmarshal([]byte(l), &m); err != nil {
			t.Fatalf("%v: %s", err, l)
		}
		if m["service.name"] != "ovh-restock" {
			t.Errorf("no service: %s", l)
		}
		msg, _ := m["message"].(string)
		lines[msg] = m
	}
	return lines
}

func TestLogForPerson(t *testing.T) {
	b := captureLog(t, true)
	slog.Info("hi")
	if !strings.Contains(b.String(), "msg=hi") {
		t.Errorf("no text line: %s", b)
	}
}

func TestLogServe(t *testing.T) {
	t.Setenv("BACKEND_NOTIFY_URLS", "")
	dirs(t, `{"datacenters":["gra"],"interval":"2m","want":[{"ram_max_gb":32}]}`)
	b := captureLog(t, false)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	// The first poll's first request ends the service.
	ovh := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { cancel() }))
	defer ovh.Close()
	before := apiBase
	apiBase = ovh.URL
	t.Cleanup(func() { apiBase = before })
	if err := serve(ctx, "127.0.0.1:0", false, false); err != nil {
		t.Fatal(err)
	}
	lines := logLines(t, b)
	if l, _ := lines["config"]["labels"].(map[string]any); l["interval_ms"] != float64(120000) {
		t.Errorf("config line %v", lines["config"])
	}
	l, _ := lines["nothing is pushed, restocks are kept as events on the page"]["labels"].(map[string]any)
	if l["reason"] != "BACKEND_NOTIFY_URLS is empty" {
		t.Errorf("no line on the missing channel: %s", b)
	}
	all := strings.Split(strings.TrimSpace(b.String()), "\n")
	if lines["started"] == nil || !strings.Contains(all[len(all)-1], `"stopped"`) {
		t.Errorf("want started, and stopped last: %s", b)
	}
}

func TestLogServePortTaken(t *testing.T) {
	t.Setenv("BACKEND_NOTIFY_URLS", "")
	dirs(t, `{"datacenters":["gra"],"interval":"2m","want":[{"ram_max_gb":32}]}`)
	b := captureLog(t, false)
	// It holds the port and stands in for the OVH API of the first poll.
	taken := httptest.NewServer(http.NotFoundHandler())
	defer taken.Close()
	before := apiBase
	apiBase = taken.URL
	t.Cleanup(func() { apiBase = before })
	if err := serve(t.Context(), taken.Listener.Addr().String(), false, false); !errors.Is(err, syscall.EADDRINUSE) {
		t.Fatalf("err %v, want address in use", err)
	}
	lines := logLines(t, b)
	if lines["config"] == nil || lines["started"] != nil || lines["stopped"] != nil {
		t.Errorf("want config, neither started nor stopped: %s", b)
	}
}

func TestLogFailures(t *testing.T) {
	down := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "down", http.StatusBadGateway)
	}))
	defer down.Close()
	w := pollWatcher(t, nil)
	w.client.Base = down.URL
	_, url := newHook(t)
	if err := w.db.Close(); err != nil {
		t.Fatal(err)
	}

	b := captureLog(t, false)
	w.poll(t.Context())
	if w.save(t.Context(), watch.State{Notified: []string{"x@gra"}}) {
		t.Error("saved to a closed database")
	}
	hello(t.Context(), []string{url}, w.db, time.Now())

	lines := logLines(t, b)
	for msg, area := range map[string]any{
		"catalog not fetched": nil, "availability not fetched": nil, "state not saved": nil,
		"marks unreadable, every channel is tested": "start_test_push", "marks not written": "start_test_push",
	} {
		if l := lines[msg]; l["error.message"] == nil || l["log.logger"] != area {
			t.Errorf("%s: %v", msg, l)
		}
	}
}
