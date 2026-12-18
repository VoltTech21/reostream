package control

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/VoltTech21/reostream/internal/config"
)

// Each Integrations tab saves only its own fields: a checkbox or box that
// is not on the form must not read as cleared.
func TestIntegrationTabSavesOnlyItsOwnFields(t *testing.T) {
	path := writeTestConfig(t, "cam1")
	text := strings.Replace(readFile(t, path), "[control]", "[events]\nfrigate = \"http://192.0.2.5:5000\"\nfrigate_motion = true\nwebhooks = [\"http://192.0.2.9:5678/hook\"]\nwebhook_ends = true\nha_discovery = true\n\n[control]", 1)
	writeFile(t, path, text)
	s := newTestServer(t, Options{AllowNoPassword: true, ConfigPath: path})
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(ts.Close)

	postForm(t, flashBrowser(t), ts.URL+"/settings/events", url.Values{"tab": {"ha"}, "mqtt": {"192.0.2.7:1883"}, "ha_discovery": {"1"}, "update_check": {"1"}})
	cfg, err := config.LoadRaw(path)
	if err != nil {
		t.Fatal(err)
	}
	ev := cfg.Events
	if ev == nil || ev.MQTT != "192.0.2.7:1883" || !ev.HADiscovery {
		t.Fatalf("ha tab not saved: %+v", ev)
	}
	if ev.Frigate != "http://192.0.2.5:5000" || !ev.FrigateMotion || len(ev.Webhooks) != 1 || !ev.WebhookEnds {
		t.Fatalf("saving the ha tab changed the others: %+v", ev)
	}

	postForm(t, flashBrowser(t), ts.URL+"/settings/events", url.Values{"tab": {"webhooks"}, "webhooks": {"https://discord.com/api/webhooks/1/x"}})
	cfg, _ = config.LoadRaw(path)
	ev = cfg.Events
	if len(ev.Webhooks) != 1 || ev.Webhooks[0] != "https://discord.com/api/webhooks/1/x" || ev.WebhookEnds {
		t.Fatalf("webhooks tab not saved: %+v", ev)
	}
	if ev.MQTT != "192.0.2.7:1883" || !ev.HADiscovery || !ev.FrigateMotion {
		t.Fatalf("saving the webhooks tab changed the others: %+v", ev)
	}
	for _, tab := range []string{"ha", "frigate", "webhooks", "recent"} {
		resp, err := http.Get(ts.URL + "/settings/integrations/" + tab)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK || !strings.Contains(string(b), `class="tabs int-tabs"`) {
			t.Errorf("%s tab: %d, tab bar %v", tab, resp.StatusCode, strings.Contains(string(b), "int-tabs"))
		}
	}
}
