package webui

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// A page's own fetch, signed out, gets a 401 it can read; a navigation is
// still sent to the sign-in page.
func TestSignedOutFetchIsTold(t *testing.T) {
	a := Auth{Password: "correct horse battery staple", LoginPath: "/login", CookieName: "s", Store: NewSessionStore()}
	h := a.Wrap(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("in")) }))
	for _, c := range []struct {
		mode string
		want int
	}{{"", http.StatusSeeOther}, {"navigate", http.StatusSeeOther}, {"cors", http.StatusUnauthorized}, {"same-origin", http.StatusUnauthorized}} {
		r := httptest.NewRequest(http.MethodPost, "/cameras/x/settings", nil)
		if c.mode != "" {
			r.Header.Set("Sec-Fetch-Mode", c.mode)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != c.want {
			t.Errorf("Sec-Fetch-Mode %q: %d, want %d", c.mode, w.Code, c.want)
		}
		if c.want == http.StatusUnauthorized && w.Header().Get("X-Signed-Out") != "1" {
			t.Errorf("Sec-Fetch-Mode %q: no X-Signed-Out", c.mode)
		}
	}
}
