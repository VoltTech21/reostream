package control

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestHookBodyShapesForReceiver(t *testing.T) {
	e := relayEvent{Camera: "door", Kind: "visitor", On: true, Time: time.Date(2026, 12, 8, 15, 4, 5, 0, time.Local)}

	target, ctype, body := hookBody("https://discord.com/api/webhooks/1/abc", e)
	var d map[string]string
	if err := json.Unmarshal(body, &d); err != nil || ctype != "application/json" || target != "https://discord.com/api/webhooks/1/abc" {
		t.Fatalf("discord: %q %q %v", ctype, body, err)
	}
	if d["content"] != "door: doorbell pressed at 15:04:05" {
		t.Errorf("discord content = %q", d["content"])
	}

	target, ctype, body = hookBody("ntfy+http://192.0.2.5/cams", e)
	if target != "http://192.0.2.5/cams" || !strings.HasPrefix(ctype, "text/plain") || string(body) != "door: doorbell pressed at 15:04:05" {
		t.Errorf("ntfy: %q %q %q", target, ctype, body)
	}
	if _, ctype, _ = hookBody("https://ntfy.sh/mycams", e); !strings.HasPrefix(ctype, "text/plain") {
		t.Errorf("ntfy.sh: %q", ctype)
	}

	e.On = false
	_, ctype, body = hookBody("http://192.0.2.9:5678/webhook/cameras", e)
	var back relayEvent
	if err := json.Unmarshal(body, &back); err != nil || ctype != "application/json" || back.Camera != "door" || back.On {
		t.Errorf("plain: %q %q %v", ctype, body, err)
	}
	if got := hookLine(e); got != "door: doorbell pressed ended at 15:04:05" {
		t.Errorf("hookLine = %q", got)
	}
}
