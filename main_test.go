package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/trick77/ship/kit/waittest"
	"github.com/trick77/toolkit/llmwire"
	"github.com/trick77/toolkit/llmwire/llmwiretest"
	"github.com/trick77/toolkit/notify"

	"github.com/trick77/ovh-restock/internal/ovh"
	"github.com/trick77/ovh-restock/internal/store"
	"github.com/trick77/ovh-restock/internal/watch"
)

// fakeOVH serves the fixtures, KS-2 32 GB NVMe put in stock in gra.
func fakeOVH(t *testing.T) *httptest.Server {
	t.Helper()
	b, err := os.ReadFile("internal/ovh/testdata/availabilities.json")
	if err != nil {
		t.Fatal(err)
	}
	var av []map[string]any
	if err := json.Unmarshal(b, &av); err != nil {
		t.Fatal(err)
	}
	for _, a := range av {
		if a["fqn"] == "24sk202.ram-32g-ecc-2133.softraid-2x450nvme" {
			for _, d := range a["datacenters"].([]any) {
				if dc := d.(map[string]any); dc["datacenter"] == "gra" {
					dc["availability"] = "1H-low"
				}
			}
		}
	}
	stock, err := json.Marshal(av)
	if err != nil {
		t.Fatal(err)
	}
	catalog, err := os.ReadFile("internal/ovh/testdata/catalog.json")
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /dedicated/server/datacenter/availabilities", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(stock)
	})
	mux.HandleFunc("GET /order/catalog/public/eco", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(catalog) })
	mux.HandleFunc("GET /order/catalog/public/baremetalServers", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"plans":[],"addons":[]}`))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

// hook is a webhook channel that keeps every body it gets.
type hook struct {
	mu     sync.Mutex
	bodies []string
	got    chan struct{}
}

func newHook(t *testing.T) (*hook, string) {
	t.Helper()
	h := &hook{got: make(chan struct{}, 10)}
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		h.mu.Lock()
		h.bodies = append(h.bodies, string(b))
		h.mu.Unlock()
		h.got <- struct{}{}
	}))
	t.Cleanup(srv.Close)
	return h, "generic+" + srv.URL + "/hook"
}

// waitFor waits for a body holding s and returns it; the start's test push and the restock push come in either order.
func (h *hook) waitFor(t *testing.T, s string) string {
	t.Helper()
	ctx := waittest.Context(t)
	for {
		h.mu.Lock()
		for _, b := range h.bodies {
			if strings.Contains(b, s) {
				h.mu.Unlock()
				return b
			}
		}
		h.mu.Unlock()
		select {
		case <-h.got:
		case <-ctx.Done():
			t.Fatalf("no push holding %q", s)
		}
	}
}

func dirs(t *testing.T, config string) (data, conf string) {
	t.Helper()
	data, conf = t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(conf, "config.json"), []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("BACKEND_DATA_DIR", data)
	t.Setenv("BACKEND_LLM_MODEL", "") // no model in these tests, whatever the shell has
	t.Setenv("BACKEND_CONF_DIR", conf)
	return data, conf
}

func TestServePushesOnce(t *testing.T) {
	apiBase = fakeOVH(t).URL
	h, url := newHook(t)
	t.Setenv("BACKEND_NOTIFY_URLS", url)
	data, _ := dirs(t, `{"datacenters":["gra","rbx"],"want":[{"ram_max_gb":32,"disk":"nvme","price_max_eur":20}]}`)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- serve(ctx, "127.0.0.1:0", false, false) }()
	body := h.waitFor(t, "KS-2")
	h.waitFor(t, "Test push, sent at every start")
	// The hook has the body before serve has the answer: a cancel in between counts the test push as not taken, and
	// the restart below would send it again.
	db, err := store.Open(t.Context(), data)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	marked := func(url string) bool {
		took, err := db.Hello(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		return !took[urlKey(url)].IsZero()
	}
	waittest.For(t, "test push marked as taken", func() bool {
		stillServing(t, done)
		return marked(url)
	})
	cancel()
	if err := waittest.Recv(t, "serve's end", done); err != nil {
		t.Fatalf("serve: %v", err)
	}
	if len(h.bodies) != 2 {
		t.Errorf("bodies %q", h.bodies)
	}
	if !strings.Contains(body, "KS-2 · Intel Xeon-D 1540 · 32 GB · 2×450GB NVME · 18.99 €/mo") ||
		!strings.HasSuffix(body, "· gra\nhttps://eco.ovhcloud.com/fr/kimsufi/ks-2/") {
		t.Errorf("body %q", body)
	}
	s := load(t, data)
	const ks2 = "24sk202.ram-32g-ecc-2133.softraid-2x450nvme"
	if len(s.Notified) != 1 || len(s.Events) != 1 || s.Events[0].Delivery != watch.Sent ||
		len(s.Events[0].Items) != 1 || len(s.Spans[ks2]["gra"]) != 1 {
		t.Fatalf("state %+v", s)
	}

	// A restart with the same stock pushes nothing, and minutes after the last test push it sends none either.
	// Its first poll is over once polled_at is written: set back first, the restart may poll within the same second.
	// Its test pushes are over once a channel added at the restart is marked: the marks are saved after every send.
	if _, err := db.DB.ExecContext(t.Context(), `UPDATE meta SET polled_at = polled_at - 1`); err != nil {
		t.Fatal(err)
	}
	before := load(t, data).PolledAt
	added, addedURL := newHook(t)
	t.Setenv("BACKEND_NOTIFY_URLS", url+" "+addedURL)
	ctx2, cancel2 := context.WithCancel(context.Background())
	defer cancel2()
	go func() { done <- serve(ctx2, "127.0.0.1:0", false, false) }()
	waittest.For(t, "restart's first poll and test push", func() bool {
		stillServing(t, done)
		s, err := db.Load(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		return s.PolledAt.After(before) && marked(addedURL)
	})
	cancel2()
	if err := waittest.Recv(t, "restarted serve's end", done); err != nil {
		t.Fatalf("restarted serve: %v", err)
	}
	if len(h.bodies) != 2 {
		t.Errorf("pushed again after a restart: %q", h.bodies[2:])
	}
	if len(added.bodies) != 1 {
		t.Errorf("added channel got %q, want the test push alone", added.bodies)
	}
}

// stillServing fails the test with serve's error when serve ended before it was told to.
func stillServing(t *testing.T, done <-chan error) {
	t.Helper()
	select {
	case err := <-done:
		t.Fatalf("serve ended early: %v", err)
	default:
	}
}

// load reads data's database.
func load(t *testing.T, data string) watch.State {
	t.Helper()
	db, err := store.Open(t.Context(), data)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	s, err := db.Load(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// pollWatcher is a watcher on the fixtures with a 32 GB wish in gra.
func pollWatcher(t *testing.T, channels *notify.Channels) *watcher {
	t.Helper()
	db, err := store.Open(t.Context(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	client := ovh.NewClient()
	client.Base = fakeOVH(t).URL
	return &watcher{cfg: watch.Config{Datacenters: []string{"gra"}, Interval: watch.Duration(time.Minute),
		Want: []watch.Want{{RAMMax: 32}}}, client: client, channels: channels, db: db}
}

func TestPollWithoutChannel(t *testing.T) {
	w := pollWatcher(t, nil)
	w.poll(t.Context())
	// No channel: the restock is an event all the same, and its pairs count as evented (a channel added later
	// doesn't push stock already there).
	if s := w.state; len(s.Events) != 1 || s.Events[0].Delivery != watch.NoChannel || s.Events[0].Retry ||
		len(s.Notified) != 1 {
		t.Errorf("state %+v", s)
	}
}

// The model is asked for the digest alone: stock changes cost no call.
func TestPollAsksModelForDigestOnly(t *testing.T) {
	srv := llmwiretest.NewServer(t)
	srv.SetReply(`{"text":"KS-2 was back in stock."}`)
	before := llmCfg
	llmCfg = llmwire.Config{Registry: llmwiretest.Registry(), Lookup: srv.Lookup}
	t.Cleanup(func() { llmCfg = before })
	t.Setenv("BACKEND_LLM_MODEL", llmwiretest.ChatModel)
	t.Setenv("BACKEND_LLM_DAILY_CALLS", "")

	w := pollWatcher(t, nil)
	var err error
	if w.predict, err = llmFromEnv(); err != nil {
		t.Fatal(err)
	}
	if !w.predict.Configured() {
		t.Fatal("the fake model isn't configured")
	}
	// Last digest in the future: its slot can't come up between two polls, whenever the test runs.
	w.state.DigestAt = time.Now().Add(time.Hour)
	var soldOut atomic.Bool
	up := fakeOVH(t).Config.Handler
	ovhSrv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		if !soldOut.Load() || !strings.HasSuffix(r.URL.Path, "/availabilities") {
			up.ServeHTTP(rw, r)
			return
		}
		rec := httptest.NewRecorder()
		up.ServeHTTP(rec, r)
		_, _ = io.WriteString(rw, strings.ReplaceAll(rec.Body.String(), `"1H-low"`, `"unavailable"`))
	}))
	t.Cleanup(ovhSrv.Close)
	w.client.Base = ovhSrv.URL

	for _, out := range []bool{true, false, true} {
		soldOut.Store(out)
		w.poll(t.Context())
		if w.pollErr != "" {
			t.Fatal(w.pollErr)
		}
	}
	const ks2 = "24sk202.ram-32g-ecc-2133.softraid-2x450nvme"
	if c := w.state.Changes(func(fqn string) bool { return fqn == ks2 }); len(c) != 2 {
		t.Fatalf("changes %+v, want an arrival and a departure", c)
	}
	if n := len(srv.Requests()); n != 0 {
		t.Errorf("%d model requests for stock changes", n)
	}

	w.digestNow = true
	w.poll(t.Context())
	if e := w.state.Events; len(e) != 2 || e[0].Kind != watch.KindDigest || e[0].Body != "KS-2 was back in stock." {
		t.Errorf("events %+v", e)
	}
	w.poll(t.Context())
	if n := len(srv.Requests()); n != 1 {
		t.Errorf("%d model requests, want the digest's alone", n)
	}
}

func TestRetryOnSameEvent(t *testing.T) {
	dead, err := notify.NewChannels([]string{"generic+http://127.0.0.1:1/hook"})
	if err != nil {
		t.Fatal(err)
	}
	w := pollWatcher(t, dead)
	w.poll(t.Context())
	if e := w.state.Events; len(e) != 1 || !e[0].Retry || !strings.HasPrefix(e[0].Delivery, "failed") {
		t.Fatalf("events %+v", e)
	}
	// The channel works again: the same event is delivered, no second one.
	h, url := newHook(t)
	if w.channels, err = notify.NewChannels([]string{url}); err != nil {
		t.Fatal(err)
	}
	w.poll(t.Context())
	h.waitFor(t, "KS-2")
	if e := w.state.Events; len(e) != 1 || e[0].Retry || e[0].Delivery != watch.Sent {
		t.Errorf("events %+v", e)
	}
	w.poll(t.Context())
	if len(h.bodies) != 1 {
		t.Errorf("sent again: %q", h.bodies)
	}
	if s, _ := w.db.Load(t.Context()); len(s.Events) != 1 || s.Events[0].Delivery != watch.Sent {
		t.Errorf("stored %+v", s.Events)
	}
}

func TestServeNotifyTest(t *testing.T) {
	h, url := newHook(t)
	t.Setenv("BACKEND_NOTIFY_URLS", url)
	if err := serve(context.Background(), "127.0.0.1:0", true, false); err != nil {
		t.Fatal(err)
	}
	if len(h.bodies) != 1 || !strings.Contains(h.bodies[0], "Test push") {
		t.Errorf("bodies %q", h.bodies)
	}
}

func TestNotifyURLsOff(t *testing.T) {
	on, off, err := notifyURLs("!SMTP://user:s3cret@mail.example.com:587/?to=a@b.ch  ntfy://ntfy.example.com/topic")
	if err != nil || len(on) != 1 || !strings.HasPrefix(on[0], "ntfy://") || len(off) != 1 || off[0] != "smtp" {
		t.Errorf("on %v off %v %v", on, off, err)
	}
	// A typo without "://" must not show the rest: it may hold the password.
	if _, off, _ := notifyURLs("!smtp:user:s3cret@mail.example.com"); len(off) != 1 || strings.Contains(off[0], "s3cret") {
		t.Errorf("typo leaks: %v", off)
	}
	// A lone "!" would leave the next URL on.
	if _, _, err := notifyURLs("! smtp://u:p@mail.example.com"); err == nil {
		t.Error("lone ! accepted")
	}
}

func TestHello(t *testing.T) {
	h, url := newHook(t)
	off, offURL := newHook(t)
	dead := "generic+http://127.0.0.1:1/hook"
	on, _, err := notifyURLs(url + " " + dead + " !" + offURL)
	if err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(t.Context(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	now := time.Now()
	hello(t.Context(), on, db, now)
	if len(h.bodies) != 1 || !strings.Contains(h.bodies[0], "sent at every start") || len(off.bodies) != 0 {
		t.Fatalf("bodies %q, switched off %q", h.bodies, off.bodies)
	}
	took, err := db.Hello(t.Context())
	if err != nil || len(took) != 1 || took[urlKey(url)].IsZero() {
		t.Errorf("marks %v %v: only the channel that took it", took, err)
	}
	for k := range took {
		if strings.Contains(k, "127.0.0.1") {
			t.Errorf("mark holds the URL: %s", k)
		}
	}

	// Within helloQuiet the working channel is quiet; a channel added since is tested.
	h2, url2 := newHook(t)
	hello(t.Context(), append(on, url2), db, now.Add(helloQuiet-time.Second))
	if len(h.bodies) != 1 || len(h2.bodies) != 1 {
		t.Errorf("within helloQuiet: %d, new channel %d", len(h.bodies), len(h2.bodies))
	}
	hello(t.Context(), on, db, now.Add(helloQuiet))
	if len(h.bodies) != 2 {
		t.Error("no test push after helloQuiet")
	}
}

func TestCatalogRetryWaits(t *testing.T) {
	var tries atomic.Int32
	down := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/order/catalog/public/eco" {
			tries.Add(1)
		}
		http.Error(w, "down", http.StatusBadGateway)
	}))
	defer down.Close()
	client := ovh.NewClient()
	client.Base = down.URL
	// An old catalog is loaded and a refresh just failed: the next poll leaves the catalog endpoint alone.
	w := &watcher{client: client, catalog: &ovh.Catalog{}, catalogAt: time.Now().Add(-2 * catalogAge)}
	w.poll(t.Context())
	w.poll(t.Context())
	if n := tries.Load(); n != 1 {
		t.Errorf("old catalog: %d tries, want 1", n)
	}
	if w.catErr == "" {
		t.Error("failed refresh not shown")
	}
	// No catalog at all: every poll tries again.
	tries.Store(0)
	w = &watcher{client: client}
	w.poll(t.Context())
	w.poll(t.Context())
	if n := tries.Load(); n != 2 {
		t.Errorf("no catalog: %d tries, want 2", n)
	}
}

func TestPollFailureKeepsState(t *testing.T) {
	// The catalog loads: without one a poll decides nothing, whatever the availability call gave.
	up := fakeOVH(t).Config.Handler
	down := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/availabilities") {
			http.Error(w, "down", http.StatusBadGateway)
			return
		}
		up.ServeHTTP(w, r)
	}))
	defer down.Close()
	data := t.TempDir()
	db, err := store.Open(t.Context(), data)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Save(t.Context(), watch.State{}, watch.State{Notified: []string{"x@gra"}}); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	state, err := db.Load(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	client := ovh.NewClient()
	client.Base = down.URL
	w := &watcher{cfg: watch.Config{Datacenters: []string{"gra"}, Interval: watch.Duration(time.Minute),
		Want: []watch.Want{{RAMMax: 64}}}, client: client, db: db, state: state, saved: state}
	w.poll(t.Context())
	if w.catalog == nil || w.pollErr == "" {
		t.Fatalf("catalog loaded %v, poll error %q: want a catalog and a failed poll", w.catalog != nil, w.pollErr)
	}
	if len(w.state.Notified) != 1 {
		t.Errorf("failed poll changed the state in memory: %v", w.state)
	}
	if s := load(t, data); len(s.Notified) != 1 {
		t.Errorf("failed poll changed the state: %v", s)
	}
}
