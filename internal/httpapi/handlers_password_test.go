package httpapi

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/y-krenta/allure3-docker-service-go/internal/auth"
)

func requestPasswordChange(h http.Handler, token, media, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodPost, "/auth/change-password", strings.NewReader(body))
	r.Header.Set("Content-Type", media)
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func passwordServer(t *testing.T) *Server {
	t.Helper()
	s, _ := newAuthServer(t)
	users, err := auth.OpenUsers(filepath.Join(t.TempDir(), "users.db"), time.Second)
	require.NoError(t, err)
	t.Cleanup(func() { _ = users.Close() })
	require.NoError(t, users.BootstrapAdmin("alice", "original"))
	require.NoError(t, users.Add("bob", "original", auth.RoleViewer))
	s.EnableAuth(users, s.tokens, true, s.denylist)
	return s
}

// TestChangeOwnPassword checks account isolation and revocation of both old tokens.
func TestChangeOwnPassword(t *testing.T) {
	for _, tc := range []struct{ name, other string }{{"alice", "bob"}, {"bob", "alice"}} {
		t.Run(tc.name, func(t *testing.T) {
			s := passwordServer(t)
			h := s.Routes()
			w := postLogin(s, fmt.Sprintf(`{"username":%q,"password":"original"}`, tc.name))
			require.Equal(t, http.StatusOK, w.Code)
			var pair loginResponse
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &pair))
			require.NotEmpty(t, pair.RefreshToken)
			require.Equal(t, http.StatusOK, postRefresh(s, refreshBody(pair.RefreshToken)).Code)
			body := fmt.Sprintf(`{"username":%q,"current_password":"original","new_password":"replacement"}`, tc.other)
			w = requestPasswordChange(h, pair.AccessToken, "application/json", body)
			require.Equal(t, http.StatusNoContent, w.Code)
			require.Empty(t, w.Body.String())
			_, _, ok := s.users.Authenticate(tc.name, "original")
			require.False(t, ok)
			_, version, ok := s.users.Authenticate(tc.name, "replacement")
			require.True(t, ok)
			require.Equal(t, uint64(2), version)
			_, version, ok = s.users.Authenticate(tc.other, "original")
			require.True(t, ok)
			require.Equal(t, uint64(1), version)
			require.Equal(t, http.StatusUnauthorized, requestPasswordChange(h, pair.AccessToken, "application/json", `{"current_password":"replacement","new_password":"third"}`).Code)
			require.Equal(t, http.StatusUnauthorized, postRefresh(s, refreshBody(pair.RefreshToken)).Code)
		})
	}
}

// TestChangePasswordErrors checks rejected requests leave credentials unchanged.
func TestChangePasswordErrors(t *testing.T) {
	s := passwordServer(t)
	h := s.Routes()
	token, err := s.tokens.Issue("alice", auth.RoleAdmin, 1, auth.Access)
	require.NoError(t, err)
	refresh, err := s.tokens.Issue("alice", auth.RoleAdmin, 1, auth.Refresh)
	require.NoError(t, err)
	const valid = `{"current_password":"original","new_password":"replacement"}`
	for _, tc := range []struct {
		name, raw, media, body string
		want                   int
	}{
		{"anonymous", "", "application/json", valid, 401},
		{"refresh", refresh, "application/json", valid, 401},
		{"wrong password", token, "application/json", `{"current_password":"wrong","new_password":"replacement"}`, 401},
		{"empty new", token, "application/json", `{"current_password":"original","new_password":""}`, 400},
		{"too long", token, "application/json", fmt.Sprintf(`{"current_password":"original","new_password":%q}`, strings.Repeat("x", 73)), 400},
		{"malformed", token, "application/json", "{", 400},
		{"media", token, "text/plain", valid, 415},
		{"oversized", token, "application/json", strings.Repeat(" ", maxAuthBodyBytes) + valid, 413},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := requestPasswordChange(h, tc.raw, tc.media, tc.body)
			require.Equal(t, tc.want, w.Code)
			require.NotContains(t, w.Body.String(), "original")
			require.NotContains(t, w.Body.String(), "replacement")
		})
	}
	_, version, ok := s.users.Authenticate("alice", "original")
	require.True(t, ok)
	require.Equal(t, uint64(1), version)
	disabled, _ := newTestServer(t)
	require.Equal(t, http.StatusNotFound, requestPasswordChange(disabled.Routes(), token, "application/json", valid).Code)
}
