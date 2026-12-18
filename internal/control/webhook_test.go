package control

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/VoltTech21/reostream/internal/config"
)

func TestWebhookSendsTheEvent(t *testing.T) {
	var mu sync.Mutex
	var got []relayEvent
	var agent string
	rx := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		var e relayEvent
		json.Unmarshal(b, &e)
		mu.Lock()
		got = append(got, e)
		agent = r.Header.Get("User-Agent")
		mu.Unlock()
	}))
	t.Cleanup(rx.Close)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	w := newWebhookSender(ctx, config.EventsConfig{Webhooks: []string{rx.URL}, WebhookKinds: []string{"person", "visitor"}}, "test")
	now := time.Now()
	w.send(relayEvent{Camera: "pano", Kind: "motion", On: true, Time: now})  // kind not asked for
	w.send(relayEvent{Camera: "pano", Kind: "person", On: false, Time: now}) // an end, not asked for
	w.send(relayEvent{Camera: "pano", Kind: "person", On: true, Time: now, Note: "mqtt: down"})
	waitFor(t, "the person event", func() bool { mu.Lock(); defer mu.Unlock(); return len(got) == 1 })
	time.Sleep(50 * time.Millisecond)
	mu.Lock()
	defer mu.Unlock()
	if len(got) != 1 || got[0].Camera != "pano" || got[0].Kind != "person" || !got[0].On || got[0].Note != "" || agent != "reostream/test" {
		t.Fatalf("got %+v from %q", got, agent)
	}
	var nilSender *webhookSender
	nilSender.send(relayEvent{Kind: "person", On: true}) // no webhooks: nothing, no panic
}

func TestEventsPageKeepsWebhooksAndFrigatePrefix(t *testing.T) {
	path := writeTestConfig(t, "cam1")
	text := strings.Replace(readFile(t, path), "[control]", "[events]\nfrigate_prefix = \"fr\"\n\n[control]", 1)
	writeFile(t, path, text)
	s := newTestServer(t, Options{AllowNoPassword: true, ConfigPath: path})
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(ts.Close)
	postForm(t, flashBrowser(t), ts.URL+"/settings/events", url.Values{
		"webhooks": {"http://192.0.2.9:5678/hook\n\nhttps://example.test/x"}, "webhook_kinds": {"person, visitor"}, "webhook_ends": {"1"}})
	cfg, err := config.LoadRaw(path)
	if err != nil {
		t.Fatal(err)
	}
	ev := cfg.Events
	if ev == nil || len(ev.Webhooks) != 2 || len(ev.WebhookKinds) != 2 || !ev.WebhookEnds || ev.FrigatePrefix != "fr" {
		t.Fatalf("events after save: %+v", ev)
	}
	postForm(t, flashBrowser(t), ts.URL+"/settings/events", url.Values{"webhooks": {"ftp://nope"}})
	if cfg, _ := config.LoadRaw(path); len(cfg.Events.Webhooks) != 2 {
		t.Fatal("a non-http webhook was saved")
	}
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func writeFile(t *testing.T, path, text string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}
