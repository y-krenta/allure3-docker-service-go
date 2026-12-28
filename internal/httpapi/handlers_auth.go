package httpapi

import (
	"errors"
	"log/slog"
	"net/http"

	"github.com/y-krenta/allure3-docker-service-go/internal/auth"
)

// maxAuthBodyBytes caps the body of the auth endpoints. A name and a
// password, or a refresh token, fit in a few hundred bytes, and bcrypt reads
// only 72 of a password; the endpoints are open before any login, so nothing
// larger is read at all.
const maxAuthBodyBytes = 4 << 10

// tokenResponse is the body that hands out tokens. Field names follow
// OAuth 2.0 (RFC 6749, section 5.1): expires_in is the access token's
// lifetime in seconds, so a client knows when to renew without decoding it.
type tokenResponse struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token,omitempty"`
	ExpiresIn    int    `json:"expires_in"`
}

// login handles POST /auth/login: a JSON body with username and password
// gets an access and a refresh token for that user's role. Every failed
// check - wrong password, unknown name, no password - is the same 401, so
// the answer does not tell which names exist. The response is no-store: it
// carries secrets no cache may keep.
//
// The body is read by readJSON, so one not declared as application/json is a
// 415 before it is read. That closes login CSRF: another site's form can post
// the same JSON as text/plain without a CORS preflight and log the visitor in
// as the attacker, but a browser sends application/json across origins only
// after a preflight, which this service never answers.
func (s *Server) login(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if !readJSON(w, r, maxAuthBodyBytes, &req) {
		return
	}

	role, version, ok := s.users.Authenticate(req.Username, req.Password)
	if !ok {
		writeError(w, r, http.StatusUnauthorized, "invalid username or password")
		return
	}

	access, err := s.tokens.Issue(req.Username, role, version, auth.Access)
	if err != nil {
		slog.Error("failed to issue access token", "err", err)
		http.Error(w, msgInternalError, http.StatusInternalServerError)
		return
	}

	refresh, err := s.tokens.Issue(req.Username, role, version, auth.Refresh)
	if err != nil {
		slog.Error("failed to issue refresh token", "err", err)
		http.Error(w, msgInternalError, http.StatusInternalServerError)
		return
	}

	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, r, tokenResponse{
		AccessToken:  access,
		RefreshToken: refresh,
		ExpiresIn:    int(s.tokens.AccessTTL().Seconds()),
	})
}

// refresh exchanges a refresh token for an access token with the account's
// current role and auth version. A password change invalidates all earlier
// refresh tokens for the account. Logout revokes an individual refresh token.
// Invalid, stale and revoked tokens receive the same 401 response.
func (s *Server) refresh(w http.ResponseWriter, r *http.Request) {
	var req struct {
		RefreshToken string `json:"refresh_token"`
	}
	if !readJSON(w, r, maxAuthBodyBytes, &req) {
		return
	}

	claims, err := s.tokens.Parse(req.RefreshToken, auth.Refresh)
	if err != nil {
		writeError(w, r, http.StatusUnauthorized, "invalid refresh token")
		return
	}

	role, version, found := s.users.RoleAndVersion(claims.Subject)
	if !found || version != claims.AuthVersion {
		writeError(w, r, http.StatusUnauthorized, "invalid refresh token")
		return
	}

	revoked, err := s.denylist.Revoked(claims.ID)
	if err != nil {
		slog.Error("failed to check refresh token revocation", "err", err)
		http.Error(w, msgInternalError, http.StatusInternalServerError)
		return
	}

	if revoked {
		writeError(w, r, http.StatusUnauthorized, "invalid refresh token")
		return
	}

	access, err := s.tokens.Issue(claims.Subject, role, version, auth.Access)
	if err != nil {
		slog.Error("failed to issue access token", "err", err)
		http.Error(w, msgInternalError, http.StatusInternalServerError)
		return
	}

	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, r, tokenResponse{
		AccessToken: access,
		ExpiresIn:   int(s.tokens.AccessTTL().Seconds()),
	})
}

func (s *Server) logout(w http.ResponseWriter, r *http.Request) {
	var req struct {
		RefreshToken string `json:"refresh_token"`
	}

	if !readJSON(w, r, maxAuthBodyBytes, &req) {
		return
	}

	claims, err := s.tokens.Parse(req.RefreshToken, auth.Refresh)
	if err != nil {
		writeError(w, r, http.StatusUnauthorized, "invalid refresh token")
		return
	}

	err = s.denylist.Revoke(claims.ID, claims.ExpiresAt.Time)
	if err != nil {
		slog.Error("failed to revoke refresh token", "err", err)
		http.Error(w, msgInternalError, http.StatusInternalServerError)
		return
	}

	w.WriteHeader(http.StatusNoContent)
}

// changePassword changes the password of the user identified by requireRole.
// A successful change invalidates earlier access and refresh tokens and
// returns 204 without issuing replacements.
func (s *Server) changePassword(w http.ResponseWriter, r *http.Request) {
	username, ok := r.Context().Value(subjectKey{}).(string)

	if !ok || username == "" {
		slog.Error("missing authenticated username in request context")
		http.Error(w, msgInternalError, http.StatusInternalServerError)

		return
	}

	var req struct {
		CurrentPassword string `json:"current_password"`
		NewPassword     string `json:"new_password"`
	}

	if !readJSON(w, r, maxAuthBodyBytes, &req) {
		return
	}

	err := s.users.ChangePassword(
		username,
		req.CurrentPassword,
		req.NewPassword,
	)

	if errors.Is(err, auth.ErrInvalidCredentials) {
		w.Header().Set("WWW-Authenticate", "Bearer")
		writeError(w, r, http.StatusUnauthorized, "invalid credentials")

		return
	}

	if errors.Is(err, auth.ErrInvalidNewPassword) {
		writeError(w, r, http.StatusBadRequest, "new password must be between 1 and 72 bytes")

		return
	}

	if err != nil {
		slog.Error("failed to change password", "err", err)
		http.Error(w, msgInternalError, http.StatusInternalServerError)

		return
	}

	w.WriteHeader(http.StatusNoContent)
}
