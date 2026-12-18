package cgi

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// GetAbility asks by user name, not by channel.
func TestAbilityAsksForTheUser(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Query().Get("cmd") {
		case "Login":
			w.Write([]byte(loginReply("tok1")))
		case "GetAbility":
			b, _ := io.ReadAll(r.Body)
			if !strings.Contains(string(b), `"userName":"admin"`) {
				t.Errorf("GetAbility body %s", b)
			}
			w.Write([]byte(`[{"cmd":"GetAbility","code":0,"value":{"Ability":{"abilityChn":[{"supportPtz3DLocation":{"permit":6,"ver":1}}]}}}]`))
		}
	}))
	defer srv.Close()
	c, err := Dial(strings.TrimPrefix(srv.URL, "http://"), "admin", "")
	if err != nil {
		t.Fatal(err)
	}
	v, err := c.Ability(context.Background(), "admin")
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Ability struct {
			Chn []map[string]struct{ Ver int } `json:"abilityChn"`
		}
	}
	if json.Unmarshal(v, &got) != nil || got.Ability.Chn[0]["supportPtz3DLocation"].Ver != 1 {
		t.Fatalf("value %s", v)
	}
}
