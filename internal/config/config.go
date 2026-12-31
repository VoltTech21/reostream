// Package config loads the TOML file that lists the cameras reostream
// serves. Unknown keys are a boot-time error rather than a warning: a typo
// in a camera's fields should fail loudly at startup, not silently drop the
// field and serve 404s at three in the morning.
package config

import (
	"fmt"
	"net"
	"os"
	"slices"
	"strings"

	"github.com/BurntSushi/toml"
)

// Camera names one Reolink camera and the streams to pull from it.
type Camera struct {
	Name     string
	Address  string
	Username string
	Password string
	Streams  []string

	// Channel picks one camera behind a device that serves several, a
	// Reolink Home Hub or NVR, where Address is the hub's and each paired
	// camera is a numbered channel from 0. A camera on its own is always
	// channel 0, which is also what leaving it out means.
	Channel int

	// UID marks a battery camera, reached over UDP by this id instead of
	// TCP port 9000.
	UID string

	// Battery marks a battery camera reached without a UID: one paired to
	// a Home Hub or NVR, reached as a channel of it (#43). It sleeps
	// between viewers and motion like a camera with a UID; without it the
	// hub would be asked for its streams around the clock and keep it
	// awake, draining it in days. See Sleeps.
	Battery bool `toml:"battery"`

	// WakeOnRTSP lets a reader of a battery camera's RTSP presence stream
	// wake it, as a viewer on reostream's page does: a dashboard opening
	// it through go2rtc then shows it live. Off by default, and not for a
	// recorder that reads the stream around the clock, which would keep
	// the camera awake.
	WakeOnRTSP bool `toml:"wake_on_rtsp"`

	// RTSP names which of this camera's streams to serve over RTSP. Absent
	// means none, and every stream still reaches the HTTP output either way.
	RTSP []string

	// HoldPicture keeps this camera's RTSP streams showing the last picture
	// while the camera sends no video (privacy mode, a dropout), instead of
	// going silent, so a recorder's ffmpeg is not restarted over and over
	// (#13). Off by default: a frozen picture also hides a real outage.
	HoldPicture bool `toml:"hold_picture"`

	// MotionTopic is an MQTT topic, on the [events] broker, where another
	// tool reports this camera's motion as ON / OFF: reoevent, which hears
	// a battery camera's own motion reports on the router. reostream
	// relays it like the camera's own alerts and, for a battery camera,
	// wakes it for the motion so its presence stream carries it live.
	MotionTopic string `toml:"motion_topic"`

	// LightFollows names a Frigate camera whose detections, heard on the
	// [events] broker, light this camera's floodlight: on while a matching
	// object is in view and LightHold seconds after the last one leaves.
	// It lets Frigate decide what is worth lighting instead of the
	// camera's own detection, which on a parking lot lights for every car
	// on the road. Set the camera's own light to off so the two do not
	// both drive it. reostream only puts out a light it lit, so a light
	// someone switched on by hand stays on.
	LightFollows string `toml:"light_follows"`
	// LightLabels are the Frigate labels that light it; person when empty.
	LightLabels []string `toml:"light_labels"`
	// LightZones, when set, light it only for an object in one of these
	// Frigate zones; empty is anywhere in the picture.
	LightZones []string `toml:"light_zones"`
	// LightHold is how long the light stays on after the last matching
	// object leaves, in seconds; 60 when 0.
	LightHold int `toml:"light_hold"`
	// LightHours limits it to a time of day, "HH:MM-HH:MM" on this
	// machine's clock (set TZ in a container), and may wrap midnight:
	// "17:00-07:00". "dark" is while the camera's own light sensor has
	// it at night, as the camera's own trigger works. Empty is any time.
	LightHours string `toml:"light_hours"`
	// LightControl is who drives the light: "frigate" (the default when
	// light_follows is set) or "camera", which hands it back to the
	// camera's own trigger and keeps the light_* lines for switching back.
	LightControl string `toml:"light_control"`

	// SoundFollows names a Frigate camera whose detections play this
	// camera's saved clip through its speaker, over talk, rather than the
	// camera's own siren on its own detection. The clip is uploaded on the
	// camera's Audio page. One play per object, then SoundCooldown.
	SoundFollows string   `toml:"sound_follows"`
	SoundLabels  []string `toml:"sound_labels"`
	SoundZones   []string `toml:"sound_zones"`
	// SoundHours is as LightHours, "dark" included.
	SoundHours string `toml:"sound_hours"`
	// SoundCooldown is the least time between two plays, in seconds; 60
	// when 0.
	SoundCooldown int `toml:"sound_cooldown"`
	// SoundControl is as LightControl: "camera" pauses the rule.
	SoundControl string `toml:"sound_control"`
	// SoundBy "camera" plays on the camera's own detections instead of
	// the recorder's: no NVR or broker needed. sound_follows and
	// sound_zones are kept for switching back, and unused.
	SoundBy string `toml:"sound_by"`
	// SoundClips are the clips played, by quick reply name, SoundClip
	// for the clip uploaded under Sound on detection. Empty is that
	// clip alone.
	SoundClips []string `toml:"sound_clips"`
	// SoundOrder picks among several: "rotate" (the default) plays the
	// next each time, "random" any one, "all" every one in turn.
	SoundOrder string `toml:"sound_order"`
	// SoundAfter keeps playing, clip after clip, while what was seen is
	// still there and for this many seconds after it goes. 0 plays once.
	SoundAfter int `toml:"sound_after"`

	// AlsoMark names other cameras marked whenever this one detects
	// something: each gets prefix/<camera>/marked ON with the webhooks
	// told, and a Frigate event when [events] frigate is set, for as long
	// as the detection lasts. A camera that is being marked does not pass
	// it on, so two cameras that mark each other do not loop.
	AlsoMark []string `toml:"also_mark"`
	// MarkBy is whose detections mark them: "nvr" (the [events] nvr's,
	// the default when it is heard over MQTT) or "camera" (its own).
	MarkBy string `toml:"mark_by"`

	// ReplyOnPress names a quick reply (uploaded on the Audio page) that a
	// doorbell plays when its button is pressed and nobody answers within
	// ReplyWait seconds; 0 plays it at once. Empty is off.
	ReplyOnPress string `toml:"reply_on_press"`
	ReplyWait    int    `toml:"reply_wait"`

	// AlwaysOn keeps a battery camera (see Sleeps) streaming around the
	// clock, like a wired camera, instead of sleeping between viewers and
	// motion. Only for a battery camera on constant power: on its battery
	// it drains in days. Off by default.
	AlwaysOn bool `toml:"always_on"`

	// MotionWake set to false stops reostream watching a battery camera
	// for its sensor's wakes: no searches, no live motion, and its main
	// stream is never woken for motion. For a camera whose sensor wakes
	// it far more often than anything happens (#48: every 1 to 3 minutes
	// on an Argus PT Ultra in a field, with nothing recorded), where even
	// the paused waking costs too much battery. On when left out.
	MotionWake *bool `toml:"motion_wake"`

	// Rotate turns this camera's picture: 90, 180 or 270 degrees
	// anticlockwise, in reostream's own player and written into the H.265
	// stream as a display orientation note rather than re-encoded, which
	// ffmpeg (and so Frigate's detect) honors. Unset, the camera's own word
	// turns it in reostream's player only: the 16 MP dual-lens boards
	// encode their full resolution sideways and say so at login
	// (needRotate). Set it to 0 to leave a camera's picture alone whatever
	// it says.
	Rotate *int `toml:"rotate"`

	// TalkGainDB turns talk (the page's hold-to-talk and the RTSP back
	// channel) up or down before it reaches the camera's speaker: -12 to
	// +12 dB in steps of 3, 0 by default. A limiter holds peaks at -1 dBFS
	// whatever it is set to. A tester found full scale overdrove an E1
	// Zoom's speaker and -12 dB was clear and plenty loud.
	TalkGainDB int `toml:"talk_gain_db"`

	// RecordTalk saves the camera's sub stream, picture and sound, while
	// someone talks through it from the page and for a few seconds after,
	// to its Recordings (#55). The camera's own microphone hears its
	// speaker, so the clip has both sides. Off unless set: it records a
	// conversation.
	RecordTalk bool `toml:"record_talk"`

	// HomeKitMain sends the main stream to the Home app's live view
	// before the sub stream: sharper, at several times the bitrate, which
	// a phone watching from away through a home hub may not keep up with.
	// HomeKit plays only H.264, so an H.265 main stream still falls back
	// to the sub stream.
	HomeKitMain bool `toml:"homekit_main"`

	// HomeKitOff leaves the camera out of the Home app while the others
	// stay (D#75). Off unless set, so every wired camera is in by default.
	HomeKitOff bool `toml:"homekit_off"`

	// OneConnection runs all of the camera's streams over a single
	// connection to it, the way an NVR's are, for a camera whose firmware
	// allows only one at a time (#44: a D800 V2 on 3.1 reset every second
	// login). Adding such a camera from the page sets it. Two cameras
	// tested on 11-30 served main and sub at full rate on one connection.
	OneConnection bool `toml:"one_connection"`
}

// Sleeps reports whether c is a battery camera, one that sleeps between
// viewers and so is only ever woken on demand: it has a UID, or it is
// marked battery (one behind a Home Hub or NVR).
func (c Camera) Sleeps() bool { return c.UID != "" || c.Battery }

// WakesForMotion says whether a battery camera's sensor wakes are watched
// and wake its stream: motion_wake, on when left out.
func (c Camera) WakesForMotion() bool { return c.MotionWake == nil || *c.MotionWake }

// RTSPConfig configures the RTSP listener. Its absence turns RTSP off
// entirely, which is the default: HTTP MPEG-TS is what this daemon has
// always served, and RTSP is opt-in for consumers that cannot take it.
type RTSPConfig struct {
	Listen string

	// Username and Password, when set, are required of every reader of
	// the video outputs: RTSP (Basic or Digest) and the HTTP streaming
	// port (Basic). Unset is open, which is what every setup before them
	// was, so an upgrade does not lock a recorder out. They live here
	// rather than in a section of their own because a recorder holds one
	// login for reostream, whichever output it reads. Either may be
	// "$NAME", read from the environment like a camera's password.
	Username string
	Password string
}

// Credentials reports whether the video outputs require a login, and which.
func (r *RTSPConfig) Credentials() (user, pass string, ok bool) {
	if r == nil || r.Username == "" {
		return "", "", false
	}
	return r.Username, r.Password, true
}

// ControlConfig configures the operator page's listener. Its absence turns
// the page off entirely, which is the default: a daemon that serves video
// should not start serving a credential store because it was upgraded.
type ControlConfig struct {
	Listen   string
	Password string

	// AllowNoPassword runs the page with no authentication at all. It is a
	// separate opt-in rather than the meaning of an empty password because
	// an empty password is much more often a mistake, and this page can
	// read and write camera credentials.
	AllowNoPassword bool `toml:"allow_no_password"`

	// BasePath serves the page under a path prefix, such as "/reostream",
	// for a reverse proxy that puts it there. Empty is the root.
	BasePath string `toml:"base_path"`
}

// Config is the top level shape of the TOML file.
type Config struct {
	Listen  string
	RTSP    *RTSPConfig    `toml:"rtsp"`
	Control *ControlConfig `toml:"control"`
	FTP     *FTPConfig     `toml:"ftp"`
	Events  *EventsConfig  `toml:"events"`
	Clock   *ClockConfig   `toml:"clock"`
	HomeKit *HomeKitConfig `toml:"homekit"`
	ONVIF   *ONVIFConfig   `toml:"onvif"`
	Cameras []Camera       `toml:"camera"`
}

// ONVIFConfig serves ONVIF device, media and PTZ, so Frigate can steer the
// PTZ cameras (docs/design/onvif-ptz.md). The section being there turns it
// on; it is off otherwise. The login is the [rtsp] one.
type ONVIFConfig struct {
	// Listen is where it serves; 0.0.0.0:8563 when empty.
	Listen string
	// AllowNoPassword serves it with no [rtsp] login. Anyone who can reach
	// the port can then move the cameras and change their presets.
	AllowNoPassword bool `toml:"allow_no_password"`
}

// ONVIFOpen is ONVIF letting any request in: allow_no_password with no
// [rtsp] login to check. With a login set, it is always checked.
func (c *Config) ONVIFOpen() bool {
	if c.ONVIF == nil || !c.ONVIF.AllowNoPassword {
		return false
	}
	_, _, ok := c.RTSP.Credentials()
	return !ok
}

// ListenAddr is Listen, or the default.
func (o *ONVIFConfig) ListenAddr() string {
	if o.Listen != "" {
		return o.Listen
	}
	return "0.0.0.0:8563"
}

// HomeKitConfig puts the cameras in Apple's Home app (#32). The section
// being there turns it on.
type HomeKitConfig struct {
	// Name is the bridge's name in the Home app; "reostream" when empty.
	Name string
	// Port is the HomeKit server's TCP port; 51827 when 0.
	Port int
	// Pin is the 8 digit setup code. Empty has reostream make one and
	// keep it with the pairing keys.
	Pin string
}

// homeKitWeakPins are the setup codes the HomeKit spec forbids.
var homeKitWeakPins = map[string]bool{
	"00000000": true, "11111111": true, "22222222": true, "33333333": true,
	"44444444": true, "55555555": true, "66666666": true, "77777777": true,
	"88888888": true, "99999999": true, "12345678": true, "87654321": true,
}

// ValidHomeKitPin reports whether pin is a setup code HomeKit accepts.
func ValidHomeKitPin(pin string) bool {
	if len(pin) != 8 || homeKitWeakPins[pin] {
		return false
	}
	for _, r := range pin {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// ClockConfig keeps the cameras' clocks right.
type ClockConfig struct {
	// DailySync is the time of day, "HH:MM" on this machine's clock, at
	// which every wired camera's clock is set from this machine's. Empty
	// is off.
	DailySync string `toml:"daily_sync"`
}

// EventsConfig relays each camera's own detections (motion, person,
// vehicle, animal) as they happen. Either destination may be left empty.
type EventsConfig struct {
	// MQTT is the broker, host:port; MQTTUser and MQTTPassword its login.
	MQTT         string `toml:"mqtt"`
	MQTTUser     string `toml:"mqtt_user"`
	MQTTPassword string `toml:"mqtt_password"`
	// Prefix starts every topic; "reostream" when empty.
	Prefix string
	// Frigate is Frigate's API, e.g. "http://192.0.2.5:5000": an object the
	// camera sees becomes a Frigate event on the camera of the same name.
	Frigate string
	// FrigatePrefix is Frigate's MQTT topic_prefix, which light_follows
	// listens under; "frigate" when empty.
	FrigatePrefix string `toml:"frigate_prefix"`
	// FrigateMotion also sends plain motion to Frigate, which finds motion
	// itself, so it is off unless asked for.
	FrigateMotion bool `toml:"frigate_motion"`
	// NVR is the recorder whose detections light_follows, sound_follows
	// and also_mark listen to: "frigate" (the default), "blueiris",
	// "homeassistant" or "other". Frigate is heard on its own topics;
	// the others on NVRTopic.
	NVR string `toml:"nvr"`
	// NVRTopic is where a recorder other than Frigate reports each
	// camera's alerts, with {camera} standing for its name for the camera.
	// The payload is ON or OFF, the label alone ("person"), labels with
	// scores as Blue Iris's &MEMO gives them ("person:87%,car:61%"), or
	// JSON with "on" and "label". Empty takes the recorder's default.
	NVRTopic string `toml:"nvr_topic"`
	// HADiscovery announces each camera to Home Assistant over MQTT
	// discovery, so it appears there as a device with its sensors. It
	// needs MQTT set.
	HADiscovery bool `toml:"ha_discovery"`
	// UpdateCheck, on when left out, has discovery also announce reostream
	// itself with an update entity fed from GitHub's latest release (#39).
	// The release read is the only call reostream makes to the internet;
	// false keeps it from making it.
	UpdateCheck *bool `toml:"update_check"`
	// Webhooks are URLs each camera event is POSTed to as JSON, the same
	// body as prefix/camera/event: {"camera", "kind", "on", "time"}.
	Webhooks []string `toml:"webhooks"`
	// WebhookKinds limits the webhooks to these kinds (motion, person,
	// vehicle, animal, visitor, ...); empty is every kind. WebhookEnds also
	// sends each kind ending, not only starting.
	WebhookKinds []string `toml:"webhook_kinds"`
	WebhookEnds  bool     `toml:"webhook_ends"`
}

// NVRKinds are the recorders [events] nvr names.
var NVRKinds = []string{"frigate", "blueiris", "homeassistant", "other"}

// NVRKind is nvr with its default.
func (e EventsConfig) NVRKind() string {
	if e.NVR == "" {
		return "frigate"
	}
	return e.NVR
}

// NVRTopicFor is the topic pattern a recorder other than Frigate is heard
// on: nvr_topic, or the recorder's default. Blue Iris's is what its alert
// action is told to publish; Home Assistant's is for an automation to.
func (e EventsConfig) NVRTopicFor() string {
	if e.NVRTopic != "" {
		return e.NVRTopic
	}
	switch e.NVRKind() {
	case "blueiris":
		return "BlueIris/{camera}/alert"
	case "homeassistant", "other":
		return "nvr/{camera}/alert"
	}
	return ""
}

// ChecksForUpdates reports update_check: on unless set false.
func (e EventsConfig) ChecksForUpdates() bool { return e.UpdateCheck == nil || *e.UpdateCheck }

// FTPConfig is the clip receiver: cameras upload each recording here over
// FTP, logging in with their own camera name and this password. Absent, no
// receiver runs.
type FTPConfig struct {
	// Listen is the control port, ":2121" when empty.
	Listen string
	// Passive is the data port range, "2122-2131" when empty.
	Passive string
	// Host is the address cameras are told to send data to; set it when
	// reostream runs behind NAT (Docker's bridge network).
	Host string
	// Dir holds the clips, one folder per camera; "clips" next to the
	// config file when empty.
	Dir string
	// Password is what every camera logs in with.
	Password string
	// KeepDays deletes clips older than this; 0 keeps them forever.
	KeepDays int `toml:"keep_days"`
}

// NormalizeAddr applies the same default-port rule baichuan.Dial does, so
// "192.0.2.50" and "192.0.2.50:9000" compare equal as the same camera.
//
// Exported so a caller outside this package that also needs to recognize
// "is this the same camera as one already configured" -- the setup page's
// probe guard is the current one -- compares addresses the same way
// Validate does below, rather than keeping a second implementation that can
// quietly drift from this one.
func NormalizeAddr(addr string) string {
	if _, _, err := net.SplitHostPort(addr); err != nil {
		return net.JoinHostPort(addr, "9000")
	}
	return addr
}

// validStreamNames mirrors the three independent connections a Reolink
// camera exposes; internal/stream.streamKind maps these same three strings
// to Baichuan's wire values.
var validStreamNames = map[string]bool{
	"main":   true,
	"sub":    true,
	"extern": true,
	// The TrackMix's zoom lens, read from the camera's own RTSP server:
	// it is not available over Baichuan. See internal/stream/native.go.
	"zoom": true,
	// The zoom lens's sub stream (896x512 on a TrackMix).
	"zoom_sub": true,
}

// Load reads and validates the config file at path. A camera address,
// username or password, the control password, or the [rtsp] username or
// password, that starts with "$" is resolved from the named environment
// variable rather than stored in the file; an unset variable is an error
// rather than an empty password, because a camera that silently never
// authenticates is much harder to notice than a process that refuses to
// start.
//
// This resolves [control]'s password too, which is right for the one
// process that both dials cameras and listens on the control port.
// EnvRef reports whether a config value names an environment variable: "$NAME"
// does, and "$$..." is the escape for a value that really starts with "$"
// (#80), so it does not.
func EnvRef(v string) (name string, isRef bool) {
	if strings.HasPrefix(v, "$$") {
		return "", false
	}
	if name, ok := strings.CutPrefix(v, "$"); ok {
		return name, true
	}
	return "", false
}

// Literal is a value that is not an EnvRef, as meant: "$$x" is "$x".
func Literal(v string) string {
	if strings.HasPrefix(v, "$$") {
		return v[1:]
	}
	return v
}

func Load(path string) (*Config, error) {
	var cfg Config
	meta, err := toml.DecodeFile(path, &cfg)
	if err != nil {
		return nil, fmt.Errorf("config: %s: %w", path, err)
	}

	if undecoded := meta.Undecoded(); len(undecoded) > 0 {
		keys := make([]string, len(undecoded))
		for i, k := range undecoded {
			keys[i] = k.String()
		}
		return nil, fmt.Errorf("config: %s: unknown key(s): %s", path, strings.Join(keys, ", "))
	}

	// Address, username and password all take "$NAME", so a camera can be
	// configured entirely from the environment (a Kubernetes Secret, say)
	// with nothing site specific left in the file itself.
	for i, cam := range cfg.Cameras {
		for _, f := range []struct {
			key string
			v   *string
		}{
			{"address", &cfg.Cameras[i].Address},
			{"username", &cfg.Cameras[i].Username},
			{"password", &cfg.Cameras[i].Password},
		} {
			name, isRef := EnvRef(*f.v)
			if !isRef {
				*f.v = Literal(*f.v)
				continue
			}
			val, ok := os.LookupEnv(name)
			if !ok {
				return nil, fmt.Errorf("config: %s: camera %q: %s: environment variable %s is not set", path, cam.Name, f.key, name)
			}
			*f.v = val
		}
	}

	if cfg.RTSP != nil {
		for _, f := range []struct {
			key string
			v   *string
		}{
			{"username", &cfg.RTSP.Username},
			{"password", &cfg.RTSP.Password},
		} {
			name, isRef := EnvRef(*f.v)
			if !isRef {
				*f.v = Literal(*f.v)
				continue
			}
			val, ok := os.LookupEnv(name)
			if !ok {
				return nil, fmt.Errorf("config: %s: rtsp: %s: environment variable %s is not set", path, f.key, name)
			}
			*f.v = val
		}
	}

	if cfg.Events != nil {
		for _, f := range []struct {
			key string
			v   *string
		}{
			{"mqtt_user", &cfg.Events.MQTTUser},
			{"mqtt_password", &cfg.Events.MQTTPassword},
		} {
			name, isRef := EnvRef(*f.v)
			if !isRef {
				*f.v = Literal(*f.v)
				continue
			}
			val, ok := os.LookupEnv(name)
			if !ok {
				return nil, fmt.Errorf("config: %s: events: %s: environment variable %s is not set", path, f.key, name)
			}
			*f.v = val
		}
	}

	if cfg.Control != nil {
		if name, isRef := EnvRef(cfg.Control.Password); isRef {
			val, ok := os.LookupEnv(name)
			if !ok {
				return nil, fmt.Errorf("config: %s: control: environment variable %s is not set", path, name)
			}
			cfg.Control.Password = val
		} else {
			cfg.Control.Password = Literal(cfg.Control.Password)
		}
	}

	if err := cfg.Validate(); err != nil {
		return nil, fmt.Errorf("config: %s: %w", path, err)
	}

	return &cfg, nil
}

// LoadRaw decodes the TOML file at path with the same unknown-key
// rejection Load applies, but performs no environment resolution: a
// camera's Password field comes back exactly as written, including an
// unresolved "$NAME" reference, and no environment variable needs to be
// set for this to succeed.
//
// This exists for callers that read a config only to write it back, such
// as the control page's camera form. Editing the file's text should not
// require the file's secrets to pass through the process first, and
// resolving them here would mean writing a real password back to disk in
// place of the "$NAME" reference that was deliberately keeping it out of
// the file.
//
// Never use the Config this returns to actually connect to a camera; its
// passwords may not be passwords at all.
func LoadRaw(path string) (*Config, error) {
	var cfg Config
	meta, err := toml.DecodeFile(path, &cfg)
	if err != nil {
		return nil, fmt.Errorf("config: %s: %w", path, err)
	}

	if undecoded := meta.Undecoded(); len(undecoded) > 0 {
		keys := make([]string, len(undecoded))
		for i, k := range undecoded {
			keys[i] = k.String()
		}
		return nil, fmt.Errorf("config: %s: unknown key(s): %s", path, strings.Join(keys, ", "))
	}

	return &cfg, nil
}

// Validate checks the constraints Load cannot express through decoding
// alone: names and addresses present, streams recognized, and no two
// cameras or streams that would fight over the same connection. A camera
// permits exactly one connection per stream, so a duplicate here is not a
// harmless redundancy, it is two runners that will fight for one session
// and the loser blocks the winner until the camera times the session out.
func (c *Config) Validate() error {
	if c.Events != nil {
		if e := c.Events; e.NVR != "" && !slices.Contains(NVRKinds, e.NVR) {
			return fmt.Errorf("[events] nvr is %q; use %s", e.NVR, strings.Join(NVRKinds, ", "))
		}
		if t := c.Events.NVRTopic; t != "" && (!strings.Contains(t, "{camera}") || strings.ContainsAny(t, "#+")) {
			return fmt.Errorf("[events] nvr_topic %q needs {camera} where the camera's name goes, and no wildcards", t)
		}
		for _, u := range c.Events.Webhooks {
			if !strings.HasPrefix(u, "http://") && !strings.HasPrefix(u, "https://") {
				return fmt.Errorf("[events] webhooks: %q is not an http or https URL", u)
			}
		}
	}
	if c.Control != nil && c.Control.Listen != "" &&
		c.Control.Password == "" && !c.Control.AllowNoPassword {
		return fmt.Errorf("control: listen is set with no password; set one or set allow_no_password = true")
	}

	if r := c.RTSP; r != nil && (r.Username != "" || r.Password != "") {
		// A password with no username would read as "protected" in the
		// file and be open on the wire: gortsplib refuses an empty
		// username, and so would the Basic check on the HTTP port.
		if r.Username == "" || r.Password == "" {
			return fmt.Errorf("rtsp: set both username and password, or neither")
		}
		// Basic authentication sends "user:password" and splits it at the
		// first colon, so a colon in the username can never match.
		if strings.Contains(r.Username, ":") {
			return fmt.Errorf("rtsp: username cannot contain a colon")
		}
	}

	if o := c.ONVIF; o != nil && !o.AllowNoPassword {
		if _, _, ok := c.RTSP.Credentials(); !ok {
			return fmt.Errorf("onvif: needs the [rtsp] username and password, which Frigate logs in with; set them, or set allow_no_password = true under [onvif]")
		}
	}

	if h := c.HomeKit; h != nil {
		if h.Pin != "" && !ValidHomeKitPin(strings.ReplaceAll(h.Pin, "-", "")) {
			return fmt.Errorf("homekit: pin must be 8 digits, and not one HomeKit refuses such as 12345678 or all one digit")
		}
		if h.Port < 0 || h.Port > 65535 {
			return fmt.Errorf("homekit: port %d is not a port", h.Port)
		}
	}

	// An empty Cameras list is deliberately not rejected here: the loop
	// below simply does not run, and Validate returns nil. A fresh install
	// has no cameras configured yet and must still start, serve its setup
	// page, and let somebody add the first one -- see cmd/reostream's
	// first-run handling. Do not add a len(c.Cameras) == 0 check back as a
	// tidiness fix; it would make that first run impossible.
	seenNames := make(map[string]bool, len(c.Cameras))
	// seenAddrStreams tracks, per normalized address, which stream names
	// are already claimed by which camera, so two differently named
	// cameras that both point at one physical camera and both ask for its
	// main stream are caught here. Two cameras sharing an address but
	// asking for disjoint streams are deliberately NOT rejected: a real
	// camera's main, sub and extern are already independent Baichuan
	// connections (see the supervisor package's doc comment), so splitting
	// them across two config entries is no different from one entry
	// listing all three, and forbidding it would only punish an unusual
	// but harmless way of writing the file.
	seenAddrStreams := make(map[string]map[string]string)
	for _, cam := range c.Cameras {
		if cam.Name == "" {
			return fmt.Errorf("camera has no name")
		}
		if cam.Address == "" {
			return fmt.Errorf("camera %q has no address", cam.Name)
		}
		if cam.MotionTopic != "" && (c.Events == nil || c.Events.MQTT == "") {
			return fmt.Errorf("camera %q: motion_topic needs an [events] section with mqtt", cam.Name)
		}
		if err := cam.validateLight(c.Events); err != nil {
			return err
		}
		if err := cam.validateSound(c.Events); err != nil {
			return err
		}
		if err := c.validateMarks(cam); err != nil {
			return err
		}
		if cam.ReplyWait < 0 || cam.ReplyWait > 120 {
			return fmt.Errorf("camera %q: reply_wait is %d; use 0 to 120 seconds", cam.Name, cam.ReplyWait)
		}
		if cam.ReplyWait != 0 && cam.ReplyOnPress == "" {
			return fmt.Errorf("camera %q: reply_wait needs reply_on_press", cam.Name)
		}
		if r := cam.Rotate; r != nil && *r != 0 && *r != 90 && *r != 180 && *r != 270 {
			return fmt.Errorf("camera %q: rotate is %d; use 0, 90, 180 or 270", cam.Name, *r)
		}
		if g := cam.TalkGainDB; g < -12 || g > 12 || g%3 != 0 {
			return fmt.Errorf("camera %q: talk_gain_db is %d; use -12 to 12 in steps of 3", cam.Name, g)
		}
		if cam.OneConnection && (cam.Sleeps() || cam.Channel != 0) {
			return fmt.Errorf("camera %q: one_connection is for a camera on its own; a battery camera or one behind a recorder is handled already", cam.Name)
		}
		if cam.OneConnection && (slices.Contains(cam.Streams, "zoom") || slices.Contains(cam.Streams, "zoom_sub")) {
			// A camera's own zoom lens is asked for the way a camera is,
			// not the way a recorder's is, which a shared connection would
			// do; no camera that needs one_connection has had a zoom lens.
			return fmt.Errorf("camera %q: one_connection does not serve a zoom lens yet; leave zoom and zoom_sub out of streams", cam.Name)
		}
		if cam.AlwaysOn && !cam.Sleeps() {
			return fmt.Errorf("camera %q: always_on is for a battery camera, one with a uid or battery = true", cam.Name)
		}
		if cam.MotionWake != nil && !cam.Sleeps() {
			return fmt.Errorf("camera %q: motion_wake is for a battery camera, one with a uid or battery = true", cam.Name)
		}
		if cam.WakeOnRTSP && !cam.Sleeps() {
			return fmt.Errorf("camera %q: wake_on_rtsp is for a battery camera, one with a uid or battery = true", cam.Name)
		}
		if cam.Channel < 0 || cam.Channel > 63 {
			return fmt.Errorf("camera %q: channel %d is out of range (0 to 63)", cam.Name, cam.Channel)
		}
		if seenNames[cam.Name] {
			return fmt.Errorf("camera name %q is used more than once", cam.Name)
		}
		seenNames[cam.Name] = true

		// A battery camera may list no streams: reostream then only reaches
		// it on demand (settings, recordings) and never holds it awake.
		if len(cam.Streams) == 0 && !cam.Sleeps() {
			return fmt.Errorf("camera %q has no streams", cam.Name)
		}
		seenStreams := make(map[string]bool, len(cam.Streams))
		if len(cam.Streams) == 0 && cam.Sleeps() {
			// What a battery camera that lists none runs, on demand.
			seenStreams["sub"], seenStreams["main"] = true, true
		}
		for _, s := range cam.Streams {
			if !validStreamNames[s] {
				return fmt.Errorf("camera %q: unknown stream %q", cam.Name, s)
			}
			if seenStreams[s] {
				return fmt.Errorf("camera %q: stream %q is listed more than once", cam.Name, s)
			}
			seenStreams[s] = true
		}

		// A hub serves each of its cameras as a channel on one address, so
		// it is address and channel together that name one camera.
		naddr := NormalizeAddr(cam.Address)
		if cam.Channel != 0 {
			naddr = fmt.Sprintf("%s#%d", naddr, cam.Channel)
		}
		for _, s := range cam.Streams {
			if owner, taken := seenAddrStreams[naddr][s]; taken {
				return fmt.Errorf("camera %q and camera %q share address %q on stream %q: "+
					"a camera allows only one connection per stream, and a second runner "+
					"against the same one gets a session the camera refuses",
					owner, cam.Name, cam.Address, s)
			}
		}
		if seenAddrStreams[naddr] == nil {
			seenAddrStreams[naddr] = make(map[string]string, len(cam.Streams))
		}
		for _, s := range cam.Streams {
			seenAddrStreams[naddr][s] = cam.Name
		}

		for _, want := range cam.RTSP {
			if !validStreamNames[want] {
				return fmt.Errorf("camera %q: unknown rtsp stream %q", cam.Name, want)
			}
			if !seenStreams[want] {
				// Serving a stream the camera is not pulling would publish a
				// URL that never carries a frame, and a URL that is silent
				// rather than absent is much harder to diagnose.
				return fmt.Errorf("camera %q: rtsp stream %q is not in streams", cam.Name, want)
			}
		}
		if c.RTSP == nil && len(cam.RTSP) > 0 {
			return fmt.Errorf("camera %q sets rtsp but there is no [rtsp] section", cam.Name)
		}
	}
	return nil
}

func (c *Config) validateMarks(cam Camera) error {
	switch cam.MarkBy {
	case "", "nvr", "camera":
	default:
		return fmt.Errorf("camera %q: mark_by is %q; use \"nvr\" or \"camera\"", cam.Name, cam.MarkBy)
	}
	for _, m := range cam.AlsoMark {
		if m == cam.Name {
			return fmt.Errorf("camera %q: also_mark names itself", cam.Name)
		}
		if !slices.ContainsFunc(c.Cameras, func(o Camera) bool { return o.Name == m }) {
			return fmt.Errorf("camera %q: also_mark names %q, which is not a camera here", cam.Name, m)
		}
	}
	return nil
}

// MarksByNVR reports whether cam's also_mark follows the recorder's
// detections rather than its own: mark_by, else the recorder when one is
// heard over MQTT.
func (cam Camera) MarksByNVR(ev *EventsConfig) bool {
	switch cam.MarkBy {
	case "nvr":
		return true
	case "camera":
		return false
	}
	return ev != nil && ev.MQTT != ""
}

// SoundClip names the clip uploaded under Sound on detection in
// sound_clips. A quick reply's name cannot hold the parentheses.
const SoundClip = "(clip)"

// FrigateSound reports whether reostream plays cam's clip from Frigate.
func (cam Camera) FrigateSound() bool {
	return cam.SoundFollows != "" && cam.SoundControl != "camera" && cam.SoundBy != "camera"
}

// CameraSound reports whether reostream plays cam's clip on the camera's
// own detections.
func (cam Camera) CameraSound() bool {
	return cam.SoundBy == "camera" && cam.SoundControl != "camera"
}

func (cam Camera) validateSoundPlay() error {
	switch cam.SoundOrder {
	case "", "rotate", "random", "all":
	default:
		return fmt.Errorf("camera %q: sound_order is %q; use \"rotate\", \"random\" or \"all\"", cam.Name, cam.SoundOrder)
	}
	if cam.SoundAfter < 0 || cam.SoundAfter > 600 {
		return fmt.Errorf("camera %q: sound_after is %d; use 0 to 600 seconds", cam.Name, cam.SoundAfter)
	}
	for _, c := range cam.SoundClips {
		if strings.TrimSpace(c) == "" {
			return fmt.Errorf("camera %q: sound_clips holds an empty name", cam.Name)
		}
	}
	return nil
}

func (cam Camera) validateSound(ev *EventsConfig) error {
	if err := cam.validateSoundPlay(); err != nil {
		return err
	}
	switch cam.SoundBy {
	case "", "nvr":
	case "camera":
		if cam.Sleeps() {
			return fmt.Errorf("camera %q: sound_by = \"camera\" is for a wired camera", cam.Name)
		}
		if cam.SoundCooldown < 0 || cam.SoundCooldown > 86400 {
			return fmt.Errorf("camera %q: sound_cooldown is %d; use 0 to 86400 seconds", cam.Name, cam.SoundCooldown)
		}
		if LightHoursDark(cam.SoundHours) {
			if cam.Channel != 0 {
				return fmt.Errorf("camera %q: sound_hours = \"dark\" needs the camera itself, not a recorder channel", cam.Name)
			}
		} else if cam.SoundHours != "" {
			if _, _, err := ParseHours(cam.SoundHours); err != nil {
				return fmt.Errorf("camera %q: sound_hours: %v", cam.Name, err)
			}
		}
		return nil
	default:
		return fmt.Errorf("camera %q: sound_by is %q; use \"nvr\" or \"camera\"", cam.Name, cam.SoundBy)
	}
	switch cam.SoundControl {
	case "", "camera":
	case "frigate", "nvr":
		if cam.SoundFollows == "" {
			return fmt.Errorf("camera %q: sound_control = %q needs sound_follows, the recorder's camera", cam.Name, cam.SoundControl)
		}
	default:
		return fmt.Errorf("camera %q: sound_control is %q; use \"nvr\" or \"camera\"", cam.Name, cam.SoundControl)
	}
	if cam.SoundControl == "camera" {
		return nil
	}
	if cam.SoundFollows == "" {
		if len(cam.SoundLabels) > 0 || len(cam.SoundZones) > 0 || cam.SoundCooldown != 0 || cam.SoundHours != "" {
			return fmt.Errorf("camera %q: sound_labels, sound_zones, sound_cooldown and sound_hours need sound_follows", cam.Name)
		}
		return nil
	}
	if ev == nil || ev.MQTT == "" {
		return fmt.Errorf("camera %q: sound_follows needs an [events] section with mqtt", cam.Name)
	}
	if cam.Sleeps() {
		return fmt.Errorf("camera %q: sound_follows is for a wired camera", cam.Name)
	}
	if cam.SoundCooldown < 0 || cam.SoundCooldown > 86400 {
		return fmt.Errorf("camera %q: sound_cooldown is %d; use 0 to 86400 seconds", cam.Name, cam.SoundCooldown)
	}
	if LightHoursDark(cam.SoundHours) {
		if cam.Channel != 0 {
			return fmt.Errorf("camera %q: sound_hours = \"dark\" needs the camera itself, not a recorder channel", cam.Name)
		}
	} else if cam.SoundHours != "" {
		if _, _, err := ParseHours(cam.SoundHours); err != nil {
			return fmt.Errorf("camera %q: sound_hours: %v", cam.Name, err)
		}
	}
	return nil
}

// FrigateLights reports whether reostream drives cam's light from Frigate.
func (cam Camera) FrigateLights() bool {
	return cam.LightFollows != "" && cam.LightControl != "camera"
}

func (cam Camera) validateLight(ev *EventsConfig) error {
	switch cam.LightControl {
	case "", "camera":
	case "frigate", "nvr":
		if cam.LightFollows == "" {
			return fmt.Errorf("camera %q: light_control = %q needs light_follows, the recorder's camera", cam.Name, cam.LightControl)
		}
	default:
		return fmt.Errorf("camera %q: light_control is %q; use \"nvr\" or \"camera\"", cam.Name, cam.LightControl)
	}
	if cam.LightControl == "camera" {
		// Kept for switching back, not run, so nothing it needs is
		// required now; it is checked again when it is switched on.
		return nil
	}
	if cam.LightFollows == "" {
		if len(cam.LightLabels) > 0 || len(cam.LightZones) > 0 || cam.LightHold != 0 || cam.LightHours != "" {
			return fmt.Errorf("camera %q: light_labels, light_zones, light_hold and light_hours need light_follows", cam.Name)
		}
		return nil
	}
	if ev == nil || ev.MQTT == "" {
		return fmt.Errorf("camera %q: light_follows needs an [events] section with mqtt", cam.Name)
	}
	if cam.Sleeps() {
		// Lighting it would wake it, and it would report nothing until it
		// had, so it would miss the start of everything it should light.
		return fmt.Errorf("camera %q: light_follows is for a wired camera", cam.Name)
	}
	if cam.LightHold < 0 || cam.LightHold > 3600 {
		return fmt.Errorf("camera %q: light_hold is %d; use 0 to 3600 seconds", cam.Name, cam.LightHold)
	}
	if LightHoursDark(cam.LightHours) {
		// The mode comes from the camera's own alarm session, which a
		// channel behind a recorder does not have.
		if cam.Channel != 0 {
			return fmt.Errorf("camera %q: light_hours = \"dark\" needs the camera itself, not a recorder channel", cam.Name)
		}
	} else if cam.LightHours != "" {
		if _, _, err := ParseHours(cam.LightHours); err != nil {
			return fmt.Errorf("camera %q: light_hours: %v", cam.Name, err)
		}
	}
	return nil
}

// LightHoursDark reports whether light_hours asks for the camera's own day
// and night mode rather than a clock window.
func LightHoursDark(s string) bool { return strings.EqualFold(strings.TrimSpace(s), "dark") }

// ParseHours reads "HH:MM-HH:MM" as minutes after midnight. From and to
// may be the same only as a mistake, so that is refused.
func ParseHours(s string) (from, to int, err error) {
	a, b, ok := strings.Cut(strings.ReplaceAll(s, " ", ""), "-")
	if !ok {
		return 0, 0, fmt.Errorf("%q is not HH:MM-HH:MM", s)
	}
	if from, err = parseClock(a); err != nil {
		return 0, 0, err
	}
	if to, err = parseClock(b); err != nil {
		return 0, 0, err
	}
	if from == to {
		return 0, 0, fmt.Errorf("%q starts and ends at the same time; leave it out for any time", s)
	}
	return from, to, nil
}

func parseClock(s string) (int, error) {
	var h, m int
	if n, err := fmt.Sscanf(s, "%d:%d", &h, &m); err != nil || n != 2 || len(s) < 4 || h < 0 || h > 23 || m < 0 || m > 59 {
		return 0, fmt.Errorf("%q is not a time of day, HH:MM", s)
	}
	return h*60 + m, nil
}
