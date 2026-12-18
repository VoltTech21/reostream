package control

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/VoltTech21/reostream/internal/config"
)

// Webhooks: every camera event POSTed as JSON to the URLs in [events]
// webhooks, for anything that takes an HTTP call and not MQTT (n8n, Node-RED
// without a broker, a phone automation app). Reolink has one per camera, in
// beta, and not on a camera behind an NVR; this one is every camera's.

// webhookTimeout bounds one POST: a slow receiver must not hold the queue.
const webhookTimeout = 5 * time.Second

// webhookQueue is how many events wait for a slow receiver before the
// oldest are dropped, logged.
const webhookQueue = 64

type webhookSender struct {
	urls  []string
	kinds []string
	ends  bool
	agent string
	q     chan relayEvent
	// lastErr is each URL's last failure logged, so a receiver that is
	// down is said once a minute rather than for every event.
	mu      sync.Mutex
	lastErr map[string]time.Time
}

// newWebhookSender is nil when ev names no webhook.
func newWebhookSender(ctx context.Context, ev config.EventsConfig, version string) *webhookSender {
	if len(ev.Webhooks) == 0 {
		return nil
	}
	w := &webhookSender{urls: ev.Webhooks, kinds: ev.WebhookKinds, ends: ev.WebhookEnds,
		agent: "reostream/" + version, q: make(chan relayEvent, webhookQueue), lastErr: map[string]time.Time{}}
	go w.run(ctx)
	log.Printf("control: sending events to %d webhook(s)", len(w.urls))
	return w
}

func (w *webhookSender) wants(e relayEvent) bool {
	if !e.On && !w.ends {
		return false
	}
	return len(w.kinds) == 0 || slices.Contains(w.kinds, e.Kind)
}

// send queues e without waiting.
func (w *webhookSender) send(e relayEvent) {
	if w == nil || !w.wants(e) {
		return
	}
	e.Note = ""
	select {
	case w.q <- e:
	default:
		log.Printf("control: webhook: %d events waiting; dropped %s %s", webhookQueue, e.Camera, e.Kind)
	}
}

func (w *webhookSender) run(ctx context.Context) {
	client := &http.Client{Timeout: webhookTimeout}
	for {
		select {
		case <-ctx.Done():
			return
		case e := <-w.q:
			for _, u := range w.urls {
				target, ctype, body := hookBody(u, e)
				if err := w.post(ctx, client, target, ctype, body); err != nil {
					w.mu.Lock()
					if time.Since(w.lastErr[u]) > time.Minute {
						log.Printf("control: webhook %s: %v", u, err)
						w.lastErr[u] = time.Now()
					}
					w.mu.Unlock()
				}
			}
		}
	}
}

// hookBody shapes an event for the receiver a URL names. Discord's
// webhooks refuse reostream's own JSON (they want "content"), so a
// discord.com webhook gets a line of text in Discord's shape. ntfy takes
// the body as the notification's text: ntfy.sh, or any ntfy server
// written as "ntfy+http://host/topic", gets that line as plain text.
// Everything else gets the event as JSON, as before.
func hookBody(rawURL string, e relayEvent) (target, ctype string, body []byte) {
	target = rawURL
	ntfy := false
	if rest, ok := strings.CutPrefix(rawURL, "ntfy+"); ok {
		target, ntfy = rest, true
	}
	u, err := url.Parse(target)
	host := ""
	if err == nil {
		host = strings.ToLower(u.Hostname())
	}
	switch {
	case (host == "discord.com" || host == "discordapp.com" || strings.HasSuffix(host, ".discord.com")) && strings.Contains(u.Path, "/api/webhooks/"):
		b, _ := json.Marshal(map[string]string{"content": hookLine(e)})
		return target, "application/json", b
	case ntfy || host == "ntfy.sh":
		return target, "text/plain; charset=utf-8", []byte(hookLine(e))
	}
	b, _ := json.Marshal(e)
	return target, "application/json", b
}

// hookLine is an event as one line for a person to read.
func hookLine(e relayEvent) string {
	what := e.Kind
	switch e.Kind {
	case "visitor":
		what = "doorbell pressed"
	case "md", "motion":
		what = "motion"
	case "marked":
		what = "marked by " + e.From
	}
	line := e.Camera + ": " + what
	if !e.On {
		line += " ended"
	}
	if !e.Time.IsZero() {
		line += " at " + e.Time.Local().Format("15:04:05")
	}
	return line
}

func (w *webhookSender) post(ctx context.Context, client *http.Client, url, ctype string, body []byte) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", ctype)
	req.Header.Set("User-Agent", w.agent)
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	resp.Body.Close()
	if resp.StatusCode >= 300 {
		return fmt.Errorf("answered %s", resp.Status)
	}
	return nil
}
