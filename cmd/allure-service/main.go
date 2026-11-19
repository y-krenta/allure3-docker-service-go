package main

import (
	"context"
	"errors"
	"log"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/y-krenta/allure3-docker-service-go/internal/auth"
	"github.com/y-krenta/allure3-docker-service-go/internal/config"
	"github.com/y-krenta/allure3-docker-service-go/internal/httpapi"
	"github.com/y-krenta/allure3-docker-service-go/internal/projects"
	"github.com/y-krenta/allure3-docker-service-go/internal/report"
	"github.com/y-krenta/allure3-docker-service-go/internal/watcher"
)

// shutdownTimeout is how long in-flight requests get to finish once a signal
// has arrived. Shutdown returning does not stop a handler - only the process
// exiting does - so this is really the budget before running requests are cut
// off mid-response.
//
// Its ceiling is whatever the supervisor allows between SIGTERM and SIGKILL:
// docker stop gives ten seconds unless stop_grace_period says otherwise, and
// the compose file in this repo raises that to thirty to leave room for this.
// Raising the number here without raising it there buys nothing, because the
// process is killed first.
//
// It deliberately does not try to cover every handler. An export or a large
// upload may legitimately run for minutes, and holding a shutdown open that
// long is worse than cutting them off.
const shutdownTimeout = 25 * time.Second

// serviceVersion is what GET /version reports as this build's own version.
// A release replaces it at link time with
// -ldflags="-X main.serviceVersion=<version>"; every other build - go run, a
// plain go build, the tests - keeps "dev".
//
// It is a var rather than a const deliberately. -X patches a string variable
// in the linked binary, and a constant has nothing to patch: the compiler has
// already copied its value into every use, so making this const would leave
// every release quietly reporting "dev". A typo in the flag's path fails the
// same silent way, which is why the release workflow asks the running
// container what version it believes it is.
var serviceVersion = "dev"

func main() {
	cfg, err := config.Load()
	if err != nil {
		log.Fatalf("invalid configuration:\n%v", err)
	}
	checkInterval := time.Duration(cfg.CheckResultsEverySeconds) * time.Second

	if cfg.TLS {
		log.Fatal("TLS is not supported")
	}
	if cfg.OptimizeStorage {
		log.Printf("[WARN] OPTIMIZE_STORAGE is set but not implemented yet; it has no effect")
	}
	if cfg.DevMode {
		log.Printf("[WARN] DEV_MODE is set but not implemented yet; it has no effect")
	}

	baseURL := strings.TrimRight(cfg.PublicBaseURL, "/")
	u, err := url.Parse(baseURL)
	if err != nil {
		log.Fatalf("PUBLIC_BASE_URL must be an absolute URL, got %q, %v", cfg.PublicBaseURL, err)
	}
	if u.Scheme == "" || u.Host == "" {
		log.Fatalf("PUBLIC_BASE_URL must be an absolute URL, got %q", cfg.PublicBaseURL)
	}

	resolved, err := exec.LookPath(cfg.AllureBin)
	if err != nil {
		log.Fatalf("allure CLI not found (ALLURE_BIN=%q): %v", cfg.AllureBin, err)
	}

	pathDefaultLatestReportDir := projects.LatestReportDir(cfg.ProjectsDir, projects.DefaultProjectID)
	pathDefaultResultDir := projects.ResultsDir(cfg.ProjectsDir, projects.DefaultProjectID)

	err = os.MkdirAll(cfg.ProjectsDir, 0755)
	if err != nil {
		log.Fatalf("cannot create projects dir %q: %v", cfg.ProjectsDir, err)
	}

	err = os.MkdirAll(pathDefaultLatestReportDir, 0755)
	if err != nil {
		log.Fatalf("cannot create default latest report dir %q: %v", pathDefaultLatestReportDir, err)
	}
	err = os.MkdirAll(pathDefaultResultDir, 0755)
	if err != nil {
		log.Fatalf("cannot create default result dir %q: %v", pathDefaultResultDir, err)
	}

	if err := projects.CleanTmp(cfg.ProjectsDir); err != nil {
		log.Printf("[WARN] %v", err)
	}

	historyLimit := cfg.KeepHistoryLatest
	if !cfg.KeepHistory {
		historyLimit = 0
	}
	log.Printf("history limit %d, max concurrent builds %d, build heap %s",
		historyLimit, cfg.MaxConcurrentBuilds, describeHeap(cfg.BuildHeapMB))
	reports := report.New(cfg.ProjectsDir, cfg.AllureBin, historyLimit, baseURL, cfg.MaxConcurrentBuilds, cfg.BuildHeapMB)

	versionCtx, cancelVersion := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancelVersion()

	allureVersion, err := reports.Version(versionCtx)
	if err != nil {
		log.Fatalf("allure --version failed: %v", err)
	}
	log.Printf("allure %s (%s)", resolved, allureVersion)

	watchCtx, stopWatch := context.WithCancel(context.Background())
	watchDone := make(chan struct{})
	go func() {
		defer close(watchDone)
		watcher.Run(
			watchCtx,
			cfg.ProjectsDir,
			checkInterval,
			reports.Start,
		)
	}()

	s := httpapi.NewServer(cfg.ProjectsDir, reports, httpapi.RuntimeConfig{
		KeepHistory:       cfg.KeepHistory,
		KeepHistoryLatest: cfg.KeepHistoryLatest,
		CheckResultsEvery: checkInterval,
	}, httpapi.Versions{Allure: allureVersion, Service: serviceVersion})

	if cfg.SecurityEnable {
		users, tokens, err := newAuth(cfg)
		if err != nil {
			log.Fatalf("invalid security configuration: %v", err)
		}

		if u.Scheme == "http" {
			log.Printf("[WARN] SECURITY_ENABLED with an http:// PUBLIC_BASE_URL: passwords and tokens cross the network unencrypted")
		}

		denylistPath := filepath.Join(cfg.ProjectsDir, ".auth", "revoked.db")
		denylist, err := auth.OpenDenylist(denylistPath, time.Second)
		if err != nil {
			log.Fatalf("open auth denylist: %v", err)
		}
		purgeCtx, stopPurge := context.WithCancel(context.Background())
		purgeDone := make(chan struct{})

		go func() {
			defer close(purgeDone)
			denylist.RunPurge(purgeCtx, time.Hour)
		}()

		defer func() {
			stopPurge()
			<-purgeDone

			if err := denylist.Close(); err != nil {
				log.Printf("close auth denylist: %v", err)
			}
		}()

		s.EnableAuth(users, tokens, cfg.MakeViewerEndpointsPublic, denylist)
	}

	srv := &http.Server{
		Addr:              ":" + cfg.Port,
		Handler:           s.Routes(),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      15 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	log.Printf("Starting server on port %v", cfg.Port)
	go func() {
		errStartServer := srv.ListenAndServe()
		if errStartServer != nil && !errors.Is(errStartServer, http.ErrServerClosed) {
			log.Fatal(errStartServer)
		}
	}()

	quit := make(chan os.Signal, 1)
	signal.Notify(quit, os.Interrupt, syscall.SIGTERM)
	<-quit
	log.Println("Shutting down server...")
	stopWatch()
	<-watchDone
	ctx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()
	errShutdown := srv.Shutdown(ctx)
	if errShutdown != nil {
		log.Println(errShutdown)
	}
	log.Println("Server gracefully stopped")
}

// describeHeap renders BUILD_HEAP_MB for the startup log. 0 is not a heap of
// nothing but no cap at all - Node then takes a quarter of the memory per
// build - so it is spelled out rather than printed as "0 MB".
func describeHeap(mb int) string {
	if mb == 0 {
		return "left to Node"
	}
	return strconv.Itoa(mb) + " MB"
}

// newAuth builds what EnableAuth takes from the configuration: the admin, the
// viewer if one is configured, and tokens signed with JWT_SECRET_KEY under
// the configured TTLs. It relies on config.Load having checked that the
// admin is set and the viewer whole or absent; what is left to fail is a
// password bcrypt cannot take, and the error names the user, never the
// password. It costs a bcrypt hash per user and one more for Check's dummy,
// all at startup.
func newAuth(cfg config.Config) (*auth.Users, *auth.Tokens, error) {
	users, err := auth.NewUsers()
	if err != nil {
		return nil, nil, err
	}

	if err := users.Add(cfg.SecurityUser, cfg.SecurityPass, auth.RoleAdmin); err != nil {
		return nil, nil, err
	}

	if cfg.SecurityViewerUser != "" {
		if err := users.Add(cfg.SecurityViewerUser, cfg.SecurityViewerPass, auth.RoleViewer); err != nil {
			return nil, nil, err
		}
	}

	tokens := auth.NewTokens([]byte(cfg.JWTSecretKey), cfg.AccessTokenTTL, cfg.RefreshTokenTTL)
	return users, tokens, nil
}
