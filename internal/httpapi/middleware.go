package httpapi

import (
	"context"
	"log/slog"
	"net/http"
	"slices"
	"strings"

	"github.com/go-chi/httplog/v3"
	"github.com/google/uuid"
	"github.com/y-krenta/allure3-docker-service-go/internal/auth"
)

// subjectKey identifies the authenticated username in the request context.
type subjectKey struct{}

// requestID generates a UUIDv7 per request, echoes it back as the
// X-Request-ID header and adds it as request_id to httplog's line for the
// request. It must run inside httplog's middleware: outside it,
// httplog.SetAttrs finds nothing to add to and drops the ID silently.
func requestID(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id, err := uuid.NewV7()
		if err != nil {
			slog.Error("failed to generate new UUID", "error", err)
			http.Error(w, msgInternalError, http.StatusInternalServerError)
			return
		}
		httplog.SetAttrs(r.Context(), slog.String("request_id", id.String()))
		w.Header().Set("X-Request-ID", id.String())
		next.ServeHTTP(w, r)

	})

}

// requireRole verifies the Bearer access token and the account's auth version.
// It returns 401 with a Bearer challenge for missing or invalid credentials
// and 403 for a role outside allowed. On success, it passes the verified
// username to the next handler under subjectKey{} in the request context.
func (s *Server) requireRole(allowed ...auth.Role) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			scheme, raw, _ := strings.Cut(r.Header.Get("Authorization"), " ")
			claims, err := s.tokens.Parse(raw, auth.Access)

			if err != nil || !strings.EqualFold(scheme, "Bearer") {
				w.Header().Set("WWW-Authenticate", "Bearer")
				writeError(w, r, http.StatusUnauthorized, "missing or invalid token")

				return
			}

			_, version, found := s.users.RoleAndVersion(claims.Subject)

			if !found || version != claims.AuthVersion {
				w.Header().Set("WWW-Authenticate", "Bearer")
				writeError(w, r, http.StatusUnauthorized, "missing or invalid token")

				return
			}

			if !slices.Contains(allowed, claims.Role) {
				writeError(w, r, http.StatusForbidden, "insufficient role")

				return
			}

			ctx := context.WithValue(r.Context(), subjectKey{}, claims.Subject)
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}
