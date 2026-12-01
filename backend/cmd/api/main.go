// Command api serves the Clubins auth-hack reference API.
//
// It exposes the health check, the venues surface (including per-venue
// readings), and the renter-grant surface, all guarded by Logto-issued
// access tokens with the venue scopes; venue reads also accept renter
// grant tokens.
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/clubins/auth-hack/backend/internal/auth"
	"github.com/clubins/auth-hack/backend/internal/config"
	"github.com/clubins/auth-hack/backend/internal/grants"
	"github.com/clubins/auth-hack/backend/internal/pgdb"
	"github.com/clubins/auth-hack/backend/internal/server"
	"github.com/clubins/auth-hack/backend/internal/venues"
)

// shutdownTimeout bounds the graceful drain after SIGTERM/SIGINT.
const shutdownTimeout = 10 * time.Second

// openStores picks the store backends. DATABASE_URL set means Postgres:
// the API migrates its own schema (internal/pgdb) into the DSN's database
// and every store persists across restarts — the fix for "restart drops
// grants". Unset keeps the in-memory stores, the historic default: seeded
// sample data, dropped on restart. Either way the store types flow into
// the server through the same interfaces; nothing else changes. The
// returned close func releases the database pool, if any.
func openStores(ctx context.Context, cfg config.Config, logger *slog.Logger) (venues.Store, venues.ReadingsStore, grants.Store, func(), error) {
	if cfg.DatabaseURL == "" {
		logger.Info("stores: in-memory (set DATABASE_URL for Postgres persistence)")
		return venues.NewMemStore(venues.DefaultSeed()),
			venues.NewReadingsMemStore(venues.DefaultReadingsSeed()),
			grants.NewMemStore(),
			func() {}, nil
	}

	pool, err := pgdb.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		return nil, nil, nil, nil, fmt.Errorf("stores postgres: %w", err)
	}
	if err := pgdb.Migrate(ctx, pool); err != nil {
		pool.Close()
		return nil, nil, nil, nil, fmt.Errorf("stores postgres: %w", err)
	}
	store, err := venues.NewPgStore(pool, venues.DefaultSeed())
	if err != nil {
		pool.Close()
		return nil, nil, nil, nil, fmt.Errorf("stores postgres: %w", err)
	}
	readingsStore, err := venues.NewPgReadingsStore(pool, venues.DefaultReadingsSeed())
	if err != nil {
		pool.Close()
		return nil, nil, nil, nil, fmt.Errorf("stores postgres: %w", err)
	}
	logger.Info("stores: postgres",
		slog.String("database_url", redactedDSN(cfg.DatabaseURL)))
	return store, readingsStore, grants.NewPgStore(pool), pool.Close, nil
}

// redactedDSN strips the password from a postgres:// DSN for log output.
func redactedDSN(dsn string) string {
	if u, err := url.Parse(dsn); err == nil && u.User != nil {
		if _, has := u.User.Password(); has {
			u.User = url.UserPassword(u.User.Username(), "REDACTED")
		}
		return u.String()
	}
	return dsn
}

func main() {
	if err := run(os.Stdout); err != nil {
		slog.Error("api exited", slog.Any("err", err))
		os.Exit(1)
	}
}

func run(out io.Writer) error {
	cfg, err := config.FromEnv()
	if err != nil {
		return fmt.Errorf("config: %w", err)
	}

	logger := slog.New(slog.NewJSONHandler(out, &slog.HandlerOptions{Level: cfg.LogLevel}))
	slog.SetDefault(logger)

	store, readingsStore, grantStore, closeStores, err := openStores(context.Background(), cfg, logger)
	if err != nil {
		return err
	}
	defer closeStores()

	// Grant TTL bounds come from config (validated at parse time). The
	// default is the product's locked 8h–24h window; GRANT_MIN_TTL exists
	// for test/e2e environments that must prove expiry in seconds. The
	// default TTL tracks the minimum, as grants.DefaultTTL does.
	grantBounds := grants.Bounds{
		Min:     cfg.GrantMinTTL,
		Max:     cfg.GrantMaxTTL,
		Default: cfg.GrantMinTTL,
	}

	// The guard verifies Logto access tokens on every protected route.
	// Discovery and the first JWKS fetch run here so a broken IdP fails
	// the boot loudly instead of failing every request later.
	verifier, err := auth.NewTokenVerifier(context.Background(), auth.VerifierConfig{
		IssuerURL:    cfg.IssuerURL,
		Audience:     cfg.Audience,
		JWKSURL:      cfg.JWKSURL,
		JWKSCacheTTL: cfg.JWKSCacheTTL,
	})
	if err != nil {
		return fmt.Errorf("auth verifier: %w", err)
	}
	guard, err := auth.NewGuard(auth.GuardOptions{Verifier: verifier, Logger: logger})
	if err != nil {
		return fmt.Errorf("auth guard: %w", err)
	}

	srv := &http.Server{
		Addr: cfg.Addr(),
		Handler: server.New(server.Options{
			Logger:        logger,
			Store:         store,
			ReadingsStore: readingsStore,
			GrantStore:    grantStore,
			GrantBounds:   &grantBounds,
			Guard:         guard,
		}),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      15 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	// Serve until SIGTERM/SIGINT, then drain in-flight requests. Issuer and
	// audience are not secrets and pin the deployment's identity wiring.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	serveErr := make(chan error, 1)
	go func() {
		serveErr <- srv.ListenAndServe()
	}()

	logger.Info("listening",
		slog.String("addr", cfg.Addr()),
		slog.String("issuer_url", cfg.IssuerURL),
		slog.String("audience", cfg.Audience),
	)

	select {
	case err := <-serveErr:
		if !errors.Is(err, http.ErrServerClosed) {
			return fmt.Errorf("serve: %w", err)
		}
		return nil
	case <-ctx.Done():
	}

	logger.Info("shutdown signal received, draining")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		return fmt.Errorf("graceful shutdown: %w", err)
	}
	logger.Info("shutdown complete")
	return nil
}
