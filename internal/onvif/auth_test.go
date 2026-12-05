package onvif

import (
	"crypto/sha1"
	"encoding/base64"
	"fmt"
	"strings"
	"testing"
	"time"
)

const (
	nsWSSE     = "http://docs.oasis-open.org/wss/2004/01/oasis-200401-wss-wssecurity-secext-1.0.xsd"
	nsWSU      = "http://docs.oasis-open.org/wss/2004/01/oasis-200401-wss-wssecurity-utility-1.0.xsd"
	typeDigest = "http://docs.oasis-open.org/wss/2004/01/oasis-200401-wss-username-token-profile-1.0#PasswordDigest"
	typeText   = "http://docs.oasis-open.org/wss/2004/01/oasis-200401-wss-username-token-profile-1.0#PasswordText"
)

var testNow = time.Date(2026, 12, 5, 13, 0, 0, 0, time.UTC)

// digestHeader is a WS-Security header the way Frigate's onvif-zeep client
// writes one: the nonce base64, the digest over nonce bytes, Created and
// the password.
func digestHeader(user, pass, nonce, created string) string {
	h := sha1.Sum([]byte(nonce + created + pass))
	return fmt.Sprintf(`<soap-env:Header><wsse:Security xmlns:wsse="%s"><wsse:UsernameToken><wsse:Username>%s</wsse:Username><wsse:Password Type="%s">%s</wsse:Password><wsse:Nonce EncodingType="http://docs.oasis-open.org/wss/2004/01/oasis-200401-wss-soap-message-security-1.0#Base64Binary">%s</wsse:Nonce><wsu:Created xmlns:wsu="%s">%s</wsu:Created></wsse:UsernameToken></wsse:Security></soap-env:Header>`,
		nsWSSE, user, typeDigest, base64.StdEncoding.EncodeToString(h[:]), base64.StdEncoding.EncodeToString([]byte(nonce)), nsWSU, created)
}

func textHeader(user, pass string) string {
	return fmt.Sprintf(`<soap-env:Header><wsse:Security xmlns:wsse="%s"><wsse:UsernameToken><wsse:Username>%s</wsse:Username><wsse:Password Type="%s">%s</wsse:Password></wsse:UsernameToken></wsse:Security></soap-env:Header>`,
		nsWSSE, user, typeText, pass)
}

func envelopeWith(header, body string) string {
	return `<?xml version='1.0' encoding='utf-8'?>` +
		`<soap-env:Envelope xmlns:soap-env="http://www.w3.org/2003/05/soap-envelope">` + header +
		`<soap-env:Body>` + body + `</soap-env:Body></soap-env:Envelope>`
}

const getProfiles = `<ns0:GetProfiles xmlns:ns0="http://www.onvif.org/ver10/media/wsdl"/>`

func checkWith(t *testing.T, a *authenticator, header string) error {
	t.Helper()
	env, err := readEnvelope(strings.NewReader(envelopeWith(header, getProfiles)))
	if err != nil {
		t.Fatal(err)
	}
	return a.check(env.Security)
}

func newAuth() *authenticator {
	return &authenticator{user: "frigate", pass: "s3cret", now: func() time.Time { return testNow }}
}

func TestDigestAccepted(t *testing.T) {
	if err := checkWith(t, newAuth(), digestHeader("frigate", "s3cret", "nonce-1", "2026-12-05T12:59:58Z")); err != nil {
		t.Fatal(err)
	}
}

// onvif-zeep-async 4.0 (Frigate 0.18) writes Created with a numeric offset.
func TestDigestWithOffsetCreatedAccepted(t *testing.T) {
	if err := checkWith(t, newAuth(), digestHeader("frigate", "s3cret", "nonce-2", "2026-12-05T12:59:58+00:00")); err != nil {
		t.Fatal(err)
	}
}

func TestTextAccepted(t *testing.T) {
	if err := checkWith(t, newAuth(), textHeader("frigate", "s3cret")); err != nil {
		t.Fatal(err)
	}
}

func TestWrongPasswordRefused(t *testing.T) {
	if checkWith(t, newAuth(), digestHeader("frigate", "nope", "nonce-3", "2026-12-05T12:59:58Z")) == nil {
		t.Fatal("wrong digest accepted")
	}
	if checkWith(t, newAuth(), textHeader("frigate", "nope")) == nil {
		t.Fatal("wrong text password accepted")
	}
	if checkWith(t, newAuth(), digestHeader("someone", "s3cret", "nonce-4", "2026-12-05T12:59:58Z")) == nil {
		t.Fatal("wrong username accepted")
	}
}

func TestMissingTokenRefused(t *testing.T) {
	if checkWith(t, newAuth(), "") == nil {
		t.Fatal("no token accepted")
	}
}

func TestOldCreatedRefused(t *testing.T) {
	if checkWith(t, newAuth(), digestHeader("frigate", "s3cret", "nonce-5", "2026-12-05T12:50:00Z")) == nil {
		t.Fatal("a token 10 minutes old was accepted")
	}
}

func TestReplayedNonceRefused(t *testing.T) {
	a := newAuth()
	h := digestHeader("frigate", "s3cret", "nonce-6", "2026-12-05T12:59:58Z")
	if err := checkWith(t, a, h); err != nil {
		t.Fatal(err)
	}
	if checkWith(t, a, h) == nil {
		t.Fatal("the same nonce was accepted twice")
	}
}

func TestOpenAcceptsAnything(t *testing.T) {
	a := &authenticator{open: true, now: func() time.Time { return testNow }}
	if err := checkWith(t, a, ""); err != nil {
		t.Fatal(err)
	}
}

func TestEnvelopeNamesTheOperation(t *testing.T) {
	env, err := readEnvelope(strings.NewReader(envelopeWith("", getProfiles)))
	if err != nil {
		t.Fatal(err)
	}
	if env.Op != "GetProfiles" {
		t.Fatalf("Op = %q", env.Op)
	}
}

// Frigate polls back to back while it tracks, each poll a new nonce; the
// kept nonces are swept at most once a second, not on every request.
func TestReplayCacheIsSweptAtMostOncePerSecond(t *testing.T) {
	now := testNow
	a := &authenticator{user: "frigate", pass: "s3cret", now: func() time.Time { return now }}
	for i := 0; i < 500; i++ {
		if err := checkWith(t, a, digestHeader("frigate", "s3cret", fmt.Sprintf("n%d", i), "2026-12-05T12:59:58Z")); err != nil {
			t.Fatal(err)
		}
	}
	if a.sweeps > 1 {
		t.Fatalf("%d sweeps for 500 requests in one second", a.sweeps)
	}
	now = now.Add(11 * time.Minute)
	checkWith(t, a, digestHeader("frigate", "s3cret", "late", now.Format(time.RFC3339)))
	if len(a.seen) != 1 {
		t.Fatalf("%d nonces kept after they expired", len(a.seen))
	}
}
