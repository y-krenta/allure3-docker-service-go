package httpapi

import (
	"log/slog"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"github.com/go-chi/httplog/v3"

	"github.com/y-krenta/allure3-docker-service-go/internal/auth"
)

// Base paths for the route groups registered in Routes.
const (
	projectsEndpoint       = "/projects"
	healthEndpoint         = "/health"
	configEndpoint         = "/config"
	versionEndpoint        = "/version"
	loginEndpoint          = "/auth/login"
	refreshEndpoint        = "/auth/refresh"
	logoutEndpoint         = "/auth/logout"
	changePasswordEndpoint = "/auth/change-password"
)

// Routes builds the service's HTTP handler. Request logging wraps request ID
// assignment and cross-origin protection. CleanPath runs before GetHead so
// HEAD requests use the same normalized paths as GET requests.
//
// Health checks are public. Without authentication, project routes are open
// and /auth routes are absent. With authentication, only admins can modify
// projects. Admins and viewers can read them, as can anonymous callers when
// public reads are enabled.
//
// Login, refresh and logout validate their own credentials. Password changes
// always require an admin or viewer access token, even with public reads.
func (s *Server) Routes() http.Handler {
	r := chi.NewRouter()
	csrf := http.NewCrossOriginProtection()

	r.Use(
		httplog.RequestLogger(slog.Default(), &httplog.Options{
			RecoverPanics: true,
			Schema:        httplog.SchemaECS,
		}),
		requestID,
		csrf.Handler,
		middleware.CleanPath,
		middleware.GetHead,
	)

	r.Get(healthEndpoint, s.healthCheck)

	if s.users != nil {
		r.Post(loginEndpoint, s.login)
		r.Post(refreshEndpoint, s.refresh)
		r.Post(logoutEndpoint, s.logout)
		r.With(s.requireRole(auth.RoleAdmin, auth.RoleViewer)).
			Post(changePasswordEndpoint, s.changePassword)
	}

	r.Group(func(r chi.Router) {
		if s.tokens != nil && !s.publicReads {
			r.Use(s.requireRole(auth.RoleAdmin, auth.RoleViewer))
		}
		r.Get(projectsEndpoint, s.listProjects)
		r.Get(configEndpoint, s.getConfig)
		r.Get(versionEndpoint, s.getVersion)
		r.Get(projectsEndpoint+"/{id}", s.getProject)
		r.Get(projectsEndpoint+"/{id}/reports/*", s.serveProjectReport)
		r.Get(projectsEndpoint+"/{id}/generation", s.generationStatus)
		r.Get(projectsEndpoint+"/{id}/report/export", s.exportReport)
		r.Get(projectsEndpoint+"/{id}/latest-report", s.latestReport)
	})

	r.Group(func(r chi.Router) {
		if s.tokens != nil {
			r.Use(s.requireRole(auth.RoleAdmin))
		}
		r.Post(projectsEndpoint, s.createProject)
		r.Post(projectsEndpoint+"/{id}/results", s.sendResults)
		r.Post(projectsEndpoint+"/{id}/generation", s.startGeneration)
		r.Post(projectsEndpoint+"/{id}/history/clean", s.clearHistory)
		r.Post(projectsEndpoint+"/{id}/history/seed", s.seedHistory)
		r.Delete(projectsEndpoint+"/{id}", s.deleteProject)
		r.Delete(projectsEndpoint+"/{id}/results", s.clearResults)
	})

	return r
}

// healthCheck reports service liveness. GET /health, no params, always 200.
func (s *Server) healthCheck(w http.ResponseWriter, _ *http.Request) {
	_, err := w.Write([]byte("service is ok\n"))
	if err != nil {
		return
	}

}
