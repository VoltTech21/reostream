package control

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/VoltTech21/reostream/internal/baichuan"
	"github.com/VoltTech21/reostream/internal/fakecam"
	"github.com/VoltTech21/reostream/internal/mqtt"
)

// allSetConfigs is every two-section message id cam received, decrypted,
// in order.
func allSetConfigs(t *testing.T, cam *fakecam.Camera, id uint32, key []byte, want int) []string {
	t.Helper()
	for end := time.Now().Add(3 * time.Second); ; {
		var out []string
		rec := cam.Received()
		for off := 0; off+20 <= len(rec); {
			h, n, err := baichuan.DecodeHeader(rec[off:])
			if err != nil {
				break
			}
			e := off + n + int(h.MsgLen)
			if e > len(rec) {
				break
			}
			if h.MsgID == id && h.MsgLen > h.PayloadOff {
				if dec, err := baichuan.AESDecrypt(key, rec[off+n+int(h.PayloadOff):e]); err == nil {
					out = append(out, string(dec))
				}
			}
			off = e
		}
		if len(out) >= want || time.Now().After(end) {
			return out
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// #76: a PTZ button moves one step and then stops by itself, on one
// connection, so a press can never leave the camera turning.
func TestHAPtzButtonMovesAStepThenStops(t *testing.T) {
	was := ptzStep
	ptzStep = 50 * time.Millisecond
	t.Cleanup(func() { ptzStep = was })
	key := baichuan.AESKey(testProbeNonce, "")
	f := loginHandshake(testProbeNonce, testProbeDeviceInfo)
	f = append(f, statusReply(t, key, baichuan.MsgIDPtzControl, 200, "")...)
	f = append(f, statusReply(t, key, baichuan.MsgIDPtzControl, 200, "")...)
	cam := fakecam.New(t, f)
	s := newTestServer(t, Options{AllowNoPassword: true, ConfigPath: writeTestConfig(t, "cam1"), Dial: dialTo(cam)})
	mq := mqtt.New("127.0.0.1:1", "t", "", "")
	defer mq.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	start := time.Now()
	s.handleCommand(ctx, mq, "reostream", "cam1", "ptz_left", "PRESS")
	if took := time.Since(start); took < ptzStep {
		t.Fatalf("stopped after %v, before the %v step", took, ptzStep)
	}
	got := allSetConfigs(t, cam, baichuan.MsgIDPtzControl, key, 2)
	if len(got) != 2 || !strings.Contains(got[0], "<command>left</command>") || !strings.Contains(got[1], "<command>stop</command>") {
		t.Fatalf("camera received %d PTZ commands:\n%s", len(got), strings.Join(got, "\n"))
	}
	if cam.Closes() != 0 {
		t.Fatal("the stop went on a new connection")
	}
}

// A preset is chosen by name, whatever its case on the command topic (they
// are read upper-cased), and goes to that preset's id.
func TestHAPtzPresetGoesToThePresetByName(t *testing.T) {
	ptzInfos.mu.Lock()
	ptzInfos.m = map[string]ptzInfo{"cam1": {presets: []baichuan.Preset{{ID: 0, Name: "Drive"}, {ID: 3, Name: "Gate"}}, at: time.Now()}}
	ptzInfos.mu.Unlock()
	t.Cleanup(func() { ptzInfos.mu.Lock(); ptzInfos.m = nil; ptzInfos.mu.Unlock() })
	key := baichuan.AESKey(testProbeNonce, "")
	f := loginHandshake(testProbeNonce, testProbeDeviceInfo)
	f = append(f, statusReply(t, key, baichuan.MsgIDPtzPreset, 200, "")...)
	cam := fakecam.New(t, f)
	s := newTestServer(t, Options{AllowNoPassword: true, ConfigPath: writeTestConfig(t, "cam1"), Dial: dialTo(cam)})
	mq := mqtt.New("127.0.0.1:1", "t", "", "")
	defer mq.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	s.handleCommand(ctx, mq, "reostream", "cam1", "ptz_preset", "GATE")
	sent := sentSetConfigBody(t, cam, baichuan.MsgIDPtzPreset, key)
	if !strings.Contains(sent, "<id>3</id>") || !strings.Contains(sent, "toPos") {
		t.Fatalf("camera received:\n%s", sent)
	}
}

// The entities: buttons that press, and a select listing the presets,
// announced only once the presets are known and again when they change.
func TestHAPtzEntities(t *testing.T) {
	if k := ptzKinds(ptzInfo{}); strings.Join(k, ",") != "ptz_left,ptz_right,ptz_up,ptz_down,ptz_stop" {
		t.Fatalf("no zoom, no presets: %v", k)
	}
	if k := ptzKinds(ptzInfo{zoom: true, presets: []baichuan.Preset{{Name: "a"}}}); len(k) != 8 || k[7] != "ptz_preset" {
		t.Fatalf("zoom and presets: %v", k)
	}
	var b map[string]any
	json.Unmarshal(haEntityMessage("reostream", "v", "cam1", haControls["ptz_left"]).Payload, &b)
	if b["command_topic"] != "reostream/cam1/ptz_left/set" || b["payload_press"] != "PRESS" || b["state_topic"] != nil {
		t.Fatalf("button document: %v", b)
	}

	var r eventRelay
	if _, ok := r.learn("reostream", "v", "cam1", "ptz_preset"); ok {
		t.Fatal("a select with no presets was announced")
	}
	if _, ok := r.learnPresets("reostream", "v", "cam1", []string{"Drive", "Gate"}); ok {
		t.Fatal("presets of a select not yet announced were published")
	}
	m, ok := r.learn("reostream", "v", "cam1", "ptz_preset")
	if !ok {
		t.Fatal("the select was not announced once its presets were known")
	}
	json.Unmarshal(m.Payload, &b)
	if !strings.HasPrefix(m.Topic, "homeassistant/select/") || b["command_topic"] != "reostream/cam1/ptz_preset/set" || len(b["options"].([]any)) != 2 {
		t.Fatalf("select %s: %v", m.Topic, b)
	}
	if _, ok := r.learnPresets("reostream", "v", "cam1", []string{"Drive", "Gate"}); ok {
		t.Fatal("the same presets published the select again")
	}
	m, ok = r.learnPresets("reostream", "v", "cam1", []string{"Drive", "Gate", "Porch"})
	if json.Unmarshal(m.Payload, &b); !ok || len(b["options"].([]any)) != 3 {
		t.Fatalf("a new preset did not update the select: %v", b)
	}
}
