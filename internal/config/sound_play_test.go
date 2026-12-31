package config

import (
	"strings"
	"testing"
)

func TestValidateSoundPlay(t *testing.T) {
	ev := &EventsConfig{MQTT: "broker:1883"}
	ok := []Camera{
		{Name: "a", SoundBy: "camera"},
		{Name: "a", SoundBy: "camera", SoundHours: "dark", SoundClips: []string{SoundClip, "Hello"}, SoundOrder: "random", SoundAfter: 60},
		{Name: "a", SoundFollows: "yard", SoundOrder: "all", SoundAfter: 600},
	}
	for _, c := range ok {
		if err := c.validateSound(ev); err != nil {
			t.Errorf("%+v: %v", c, err)
		}
	}
	if err := (Camera{Name: "a", SoundBy: "camera"}).validateSound(nil); err != nil {
		t.Errorf("sound_by camera needs no broker: %v", err)
	}
	bad := map[string]Camera{
		"sound_order": {Name: "a", SoundFollows: "yard", SoundOrder: "shuffle"},
		"sound_after": {Name: "a", SoundFollows: "yard", SoundAfter: 601},
		"empty name":  {Name: "a", SoundFollows: "yard", SoundClips: []string{" "}},
		"sound_by is": {Name: "a", SoundBy: "frigate"},
	}
	for want, c := range bad {
		if err := c.validateSound(ev); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%+v: got %v, want %q", c, err, want)
		}
	}
}
