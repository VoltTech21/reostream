package onvif

import (
	"crypto/sha1"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"strings"
	"sync"
	"time"
)

// createdWindow is how far a token's Created may be from reostream's clock,
// either way. Frigate's ignore_time_mismatch reads the clock first
// (GetSystemDateAndTime, which needs no login) and corrects for it.
const createdWindow = 5 * time.Minute

// authenticator checks a request's WS-Security UsernameToken against the
// [rtsp] login. PasswordDigest is what Frigate sends by default;
// PasswordText with its tls_insecure option.
type authenticator struct {
	user, pass string
	// open lets any request in: [onvif] allow_no_password with no login.
	open bool
	now  func() time.Time

	mu sync.Mutex
	// seen is each digest nonce accepted, until it is too old to replay.
	seen map[string]time.Time
	// swept is when seen was last cleared of old nonces; sweeps counts
	// how often (for a test). Frigate polls back to back while it tracks,
	// so seen is swept at most once a second, not on every request.
	swept  time.Time
	sweeps int
}

var errNotAuthorized = errors.New("onvif: not authorized")

func (a *authenticator) check(t *usernameToken) error {
	if a.open {
		return nil
	}
	if t == nil {
		return errNotAuthorized
	}
	if subtle.ConstantTimeCompare([]byte(t.Username), []byte(a.user)) != 1 {
		return errNotAuthorized
	}
	if strings.HasSuffix(t.Password.Type, "#PasswordText") {
		if subtle.ConstantTimeCompare([]byte(t.Password.Value), []byte(a.pass)) != 1 {
			return errNotAuthorized
		}
		return nil
	}
	nonce, err := base64.StdEncoding.DecodeString(strings.TrimSpace(t.Nonce))
	if err != nil || len(nonce) == 0 {
		return errNotAuthorized
	}
	created := strings.TrimSpace(t.Created)
	when, err := time.Parse(time.RFC3339Nano, created)
	if err != nil {
		return errNotAuthorized
	}
	now := a.now()
	if d := now.Sub(when); d > createdWindow || d < -createdWindow {
		return errNotAuthorized
	}
	sum := sha1.Sum(append(append(nonce, created...), a.pass...))
	want := base64.StdEncoding.EncodeToString(sum[:])
	if subtle.ConstantTimeCompare([]byte(strings.TrimSpace(t.Password.Value)), []byte(want)) != 1 {
		return errNotAuthorized
	}

	a.mu.Lock()
	defer a.mu.Unlock()
	if a.seen == nil {
		a.seen = map[string]time.Time{}
	}
	if now.Sub(a.swept) >= time.Second {
		a.swept = now
		a.sweeps++
		for n, at := range a.seen {
			if now.Sub(at) > 2*createdWindow {
				delete(a.seen, n)
			}
		}
	}
	key := string(nonce) + "|" + created
	if _, dup := a.seen[key]; dup {
		return errNotAuthorized
	}
	a.seen[key] = now
	return nil
}
