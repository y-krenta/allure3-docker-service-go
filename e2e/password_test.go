package e2e

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

type sessionTokens struct {
	Access  string `json:"access_token"`
	Refresh string `json:"refresh_token"`
}

func TestPasswordChange(t *testing.T) {
	c := newClient(t)
	initial := rand.Text()
	replacement := rand.Text()
	var restart func()
	if os.Getenv("E2E_BASE_URL") == "" {
		env := []string{"SECURITY_ENABLED=true", "SECURITY_USER=alice", "SECURITY_PASS=" + initial, "JWT_SECRET_KEY=" + rand.Text() + rand.Text(), "STATIC_CONTENT_PROJECTS=" + t.TempDir()}
		start := func() *service {
			t.Helper()
			svc, err := startService(env...)
			require.NoError(t, err)
			c.base = svc.url
			return svc
		}
		svc := start()
		t.Cleanup(func() {
			if svc != nil {
				svc.stop()
			}
		})
		restart = func() {
			svc.stop()
			svc = nil
			svc = start()
		}
	} else {
		c.base = strings.TrimRight(os.Getenv("E2E_AUTH_URL"), "/")
		if c.base == "" {
			t.Skip("E2E_AUTH_URL must point to a disposable auth service")
		}
		initial = os.Getenv("E2E_AUTH_PASS")
		require.NotEmpty(t, initial)
	}

	transport := &http.Client{Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	call := func(method, path, access string, payload map[string]string, want int) sessionTokens {
		t.Helper()
		var body bytes.Buffer
		if payload != nil {
			require.NoError(t, json.NewEncoder(&body).Encode(payload))
		}
		req := c.request(method, path, &body)
		if payload != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		if access != "" {
			req.Header.Set("Authorization", "Bearer "+access)
		}
		resp, err := transport.Do(req)
		require.NoError(t, err)
		defer func() { _ = resp.Body.Close() }()
		require.Equal(t, want, resp.StatusCode, "%s %s", method, path)
		var tokens sessionTokens
		if want == http.StatusOK && method == http.MethodPost {
			require.NoError(t, json.NewDecoder(resp.Body).Decode(&tokens))
			require.NotEmpty(t, tokens.Access)
		}
		return tokens
	}
	login := func(password string, want int) sessionTokens {
		t.Helper()
		pair := call(http.MethodPost, "/auth/login", "", map[string]string{"username": "alice", "password": password}, want)
		if want == http.StatusOK {
			require.NotEmpty(t, pair.Refresh)
		}
		return pair
	}
	refresh := func(pair sessionTokens, want int) sessionTokens {
		t.Helper()
		return call(http.MethodPost, "/auth/refresh", "", map[string]string{"refresh_token": pair.Refresh}, want)
	}
	projects := func(pair sessionTokens, want int) {
		t.Helper()
		call(http.MethodGet, "/projects", pair.Access, nil, want)
	}
	projects(sessionTokens{}, http.StatusUnauthorized)
	old := login(initial, http.StatusOK)
	projects(old, http.StatusOK)
	second := refresh(old, http.StatusOK)
	projects(second, http.StatusOK)
	call(http.MethodPost, "/auth/change-password", old.Access, map[string]string{"current_password": initial, "new_password": replacement}, http.StatusNoContent)

	verify := func() {
		t.Helper()
		projects(old, http.StatusUnauthorized)
		projects(second, http.StatusUnauthorized)
		refresh(old, http.StatusUnauthorized)
		login(initial, http.StatusUnauthorized)
		current := login(replacement, http.StatusOK)
		projects(current, http.StatusOK)
		projects(refresh(current, http.StatusOK), http.StatusOK)
	}
	verify()
	if restart != nil {
		restart()
		verify()
	}
}
