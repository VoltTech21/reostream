package control

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"slices"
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
			body, _ := json.Marshal(e)
			for _, u := range w.urls {
				if err := w.post(ctx, client, u, body); err != nil {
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

func (w *webhookSender) post(ctx context.Context, client *http.Client, url string, body []byte) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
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
