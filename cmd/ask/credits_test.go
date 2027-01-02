package ask

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestCreditSentences(t *testing.T) {
	for name, c := range map[string]struct{ answer, want string }{
		"Premium, API off": {
			`{"enabled":true,"monthly_included":{"remaining":3200,"total":5000,"renews_at":"2027-01-14T23:30:00.000Z"},"free_starter_balance":0,"bought_balance":1234567,"api_credits_enabled":false}`,
			"Monthly credits: 3,200 (assistant only, until 14 January)\nBought credits: 1,234,567 (assistant and API)\nAPI requests use bought credits: off\nTurn it on at https://app.laevitas.ch/profile/subscription/credits",
		},
		"Free, API on": {
			`{"monthly_included":null,"free_starter_balance":100,"bought_balance":0,"api_credits_enabled":true}`,
			"Free starter credits: 100 (assistant only)\nBought credits: 0 (assistant and API)\nAPI requests use bought credits: on",
		},
		"API switch not offered yet": {`{"monthly_included":null,"bought_balance":999}`, "Bought credits: 999 (assistant and API)"},
		"credits not in use":         {`{"enabled":false}`, "Credits are not in use on this account yet."},
	} {
		t.Run(name, func(t *testing.T) {
			var credits accountCredits
			if err := json.Unmarshal([]byte(c.answer), &credits); err != nil {
				t.Fatal(err)
			}
			if got := strings.Join(credits.lines(), "\n"); got != c.want {
				t.Errorf("got\n%s\nwant\n%s", got, c.want)
			}
		})
	}
}

func TestCreditsSayWhoseTheyAre(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/assistant/credits" && r.Header.Get("Authorization") == "Bearer user-jwt":
			_, _ = fmt.Fprint(w, `{"enabled":true,"monthly_included":null,"bought_balance":1}`)
		case r.URL.Path == "/api/v1/account/credits":
			_, _ = fmt.Fprint(w, `{"monthly_included":null,"bought_balance":2}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	for name, c := range map[string]struct{ token, apiKey, want string }{
		"signed in": {"user-jwt", "", "The account you are signed in to\n  Bought credits: 1 (assistant and API)\n"},
		"API key":   {"", "key-1", "The account of your API key\n  Bought credits: 2 (assistant and API)\n"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("LAEVITAS_CONFIG_DIR", t.TempDir())
			t.Setenv("LAEVITAS_BASE_URL", server.URL)
			t.Setenv("LAEVITAS_ACCESS_TOKEN", c.token)
			t.Setenv("LAEVITAS_API_KEY", c.apiKey)
			report, err := loadCredits(context.Background(), Options{BackendURL: server.URL})
			if err != nil {
				t.Fatal(err)
			}
			var out bytes.Buffer
			report.print(&out)
			if out.String() != c.want {
				t.Errorf("got %q, want %q", out.String(), c.want)
			}
		})
	}
}
