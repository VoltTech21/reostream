package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func loadText(t *testing.T, text string) (*Config, error) {
	t.Helper()
	p := filepath.Join(t.TempDir(), "c.toml")
	if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return Load(p)
}

const onvifCam = `
[[camera]]
name = "cam1"
address = "192.0.2.10"
streams = ["main"]
`

func TestONVIFSectionDefaults(t *testing.T) {
	c, err := loadText(t, "[rtsp]\nusername = \"u\"\npassword = \"p\"\n[onvif]\n"+onvifCam)
	if err != nil {
		t.Fatal(err)
	}
	if c.ONVIF == nil {
		t.Fatal("[onvif] not read")
	}
	if got := c.ONVIF.ListenAddr(); got != "0.0.0.0:8563" {
		t.Fatalf("ListenAddr = %q", got)
	}
}

func TestONVIFIsOffWithoutTheSection(t *testing.T) {
	c, err := loadText(t, onvifCam)
	if err != nil {
		t.Fatal(err)
	}
	if c.ONVIF != nil {
		t.Fatal("ONVIF on with no [onvif] section")
	}
}

func TestONVIFNeedsALoginOrAllow(t *testing.T) {
	_, err := loadText(t, "[onvif]\n"+onvifCam)
	if err == nil || !strings.Contains(err.Error(), "allow_no_password") {
		t.Fatalf("no login: err = %v, want it to name allow_no_password", err)
	}
	if _, err := loadText(t, "[onvif]\nallow_no_password = true\n"+onvifCam); err != nil {
		t.Fatalf("allow_no_password: %v", err)
	}
}

// allow_no_password opens ONVIF only when there is no login to check.
func TestONVIFAllowNoPasswordWithALoginStillChecks(t *testing.T) {
	c, err := loadText(t, "[rtsp]\nusername = \"u\"\npassword = \"p\"\n[onvif]\nallow_no_password = true\n"+onvifCam)
	if err != nil {
		t.Fatal(err)
	}
	if c.ONVIFOpen() {
		t.Error("allow_no_password opened ONVIF although [rtsp] has a login")
	}
	c, _ = loadText(t, "[onvif]\nallow_no_password = true\n"+onvifCam)
	if !c.ONVIFOpen() {
		t.Error("no login and allow_no_password is not open")
	}
}
