package httpapi

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/y-krenta/allure3-docker-service-go/internal/auth"
)

// TestRoutesCrossOriginProtection checks that the service protects login
// and project writes before role checks while allowing same-origin and CI writes.
func TestRoutesCrossOriginProtection(t *testing.T) {
	s, tokens := newAuthServer(t)
	h := s.Routes()
	access, err := tokens.Issue("admin", auth.RoleAdmin, 1, auth.Access)
	require.NoError(t, err)
	tests := []struct {
		name       string
		method     string
		target     string
		body       string
		origin     string
		fetchSite  string
		withAccess bool
		want       int
	}{
		{
			name:   "login from a foreign origin",
			method: http.MethodPost,
			target: "/auth/login",
			body:   `{"username":"admin","password":"admin-pass"}`,
			origin: "https://foreign.example",
			want:   http.StatusForbidden,
		},
		{
			name:      "cross-site browser login",
			method:    http.MethodPost,
			target:    "/auth/login",
			body:      `{"username":"admin","password":"admin-pass"}`,
			fetchSite: "cross-site",
			want:      http.StatusForbidden,
		},
		{
			name:   "foreign origin rejected before authentication",
			method: http.MethodPost,
			target: "/projects",
			body:   `{"project_id":"foreign-anonymous"}`,
			origin: "https://foreign.example",
			want:   http.StatusForbidden,
		},
		{
			name:       "foreign origin rejected with valid credentials",
			method:     http.MethodPost,
			target:     "/projects",
			body:       `{"project_id":"foreign-admin"}`,
			origin:     "https://foreign.example",
			withAccess: true,
			want:       http.StatusForbidden,
		},
		{
			name:       "same-origin project creation",
			method:     http.MethodPost,
			target:     "/projects",
			body:       `{"project_id":"same-origin"}`,
			origin:     "http://example.com",
			fetchSite:  "same-origin",
			withAccess: true,
			want:       http.StatusCreated,
		},
		{
			name:       "CI project creation without browser headers",
			method:     http.MethodPost,
			target:     "/projects",
			body:       `{"project_id":"ci"}`,
			withAccess: true,
			want:       http.StatusCreated,
		},
		{
			name:      "health remains accessible cross-site",
			method:    http.MethodGet,
			target:    "/health",
			origin:    "https://foreign.example",
			fetchSite: "cross-site",
			want:      http.StatusOK,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := httptest.NewRequest(tt.method, tt.target, strings.NewReader(tt.body))
			r.Header.Set("Content-Type", "application/json")
			if tt.origin != "" {
				r.Header.Set("Origin", tt.origin)
			}
			if tt.fetchSite != "" {
				r.Header.Set("Sec-Fetch-Site", tt.fetchSite)
			}
			if tt.withAccess {
				r.Header.Set("Authorization", "Bearer "+access)
			}
			w := httptest.NewRecorder()

			h.ServeHTTP(w, r)

			assert.Equal(t, tt.want, w.Code)
			if tt.want == http.StatusForbidden {
				assert.NotContains(t, w.Body.String(), "access_token")
			}
		})
	}
}
