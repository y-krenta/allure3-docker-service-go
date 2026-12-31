package httpapi

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/y-krenta/allure3-docker-service-go/internal/auth"
)

// TestRequireRolePassesSubject checks that the handler receives the verified token subject.
func TestRequireRolePassesSubject(t *testing.T) {
	s, tokens := newAuthServer(t)
	require.NoError(t, s.users.Add("alice", "alice-pass", auth.RoleAdmin))
	for _, tc := range []struct {
		name  string
		role  auth.Role
		other string
	}{
		{"alice", auth.RoleAdmin, "viewer"},
		{"viewer", auth.RoleViewer, "admin"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw, err := tokens.Issue(tc.name, tc.role, 1, auth.Access)
			require.NoError(t, err)
			r := httptest.NewRequest(http.MethodPost, "/?username="+tc.other, nil)
			r.Header.Set("Authorization", "Bearer "+raw)
			w := httptest.NewRecorder()
			next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				require.Equal(t, tc.name, r.Context().Value(subjectKey{}))
				w.WriteHeader(http.StatusNoContent)
			})
			s.requireRole(auth.RoleAdmin, auth.RoleViewer)(next).ServeHTTP(w, r)
			require.Equal(t, http.StatusNoContent, w.Code)
		})
	}
}
