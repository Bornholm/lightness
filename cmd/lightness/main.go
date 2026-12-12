// Command lightness runs the lightness server.
package main

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/bornholm/lightness/internal/config"
	"github.com/bornholm/lightness/internal/setup"
	"github.com/pkg/errors"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintf(os.Stderr, "[FATAL] %+v\n", err)
		os.Exit(1)
	}
}

func run() error {
	conf, err := config.Parse()
	if err != nil {
		return errors.WithStack(err)
	}

	setup.Logger(conf.Logger)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	app, err := setup.New(ctx, conf)
	if err != nil {
		return errors.WithStack(err)
	}
	defer app.Close()

	if len(conf.IdentityProviders) == 0 {
		slog.Warn("no identity provider is configured: nobody can sign in", slog.String("variable", config.Prefix+"IDPS"))
	}

	server := &http.Server{
		Addr:              conf.HTTP.Address,
		Handler:           app.Server,
		ReadHeaderTimeout: 10 * time.Second,
	}

	failed := make(chan error, 1)

	go func() {
		slog.Info("listening", slog.String("address", conf.HTTP.Address), slog.String("base_url", conf.HTTP.BaseURL))

		if err := server.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
			failed <- errors.WithStack(err)
		}
	}()

	select {
	case err := <-failed:
		return err
	case <-ctx.Done():
	}

	shutdown, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	return errors.WithStack(server.Shutdown(shutdown))
}
