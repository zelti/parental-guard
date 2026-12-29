package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/zelti/parental-guard/internal/adguard"
	"github.com/zelti/parental-guard/internal/config"
	"github.com/zelti/parental-guard/internal/store"
	"github.com/zelti/parental-guard/internal/tracker"
	"github.com/zelti/parental-guard/internal/web"
)

const shutdownTimeout = 10 * time.Second

func main() {
	logger := slog.New(slog.NewTextHandler(os.Stdout, nil))

	// El .env es opcional: sus variables solo se usan si no están ya definidas en el entorno.
	if err := config.LoadDotEnv(".env"); err != nil {
		logger.Error("error al leer el archivo .env", "error", err)
		os.Exit(1)
	}

	cfg, err := config.Load()
	if err != nil {
		logger.Error("error al cargar la configuración", "error", err)
		os.Exit(1)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// Subcomandos de consola (solo lectura). Sin subcomando, o con uno desconocido, arranca el servidor.
	if args := os.Args[1:]; len(args) > 0 && args[0] == subcommandQuerylog {
		os.Exit(runQuerylogCommand(ctx, cfg, args[1:], os.Stdout, os.Stderr))
	}

	if err := run(ctx, cfg, logger); err != nil {
		logger.Error("no se pudo ejecutar el servidor web", "error", err)
		os.Exit(1)
	}
}

func newServer(cfg config.Config, handler http.Handler) *http.Server {
	return &http.Server{
		Addr:              cfg.Port,
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      15 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
}

func run(ctx context.Context, cfg config.Config, logger *slog.Logger) error {
	st, err := store.Open(cfg.DBPath)
	if err != nil {
		return err
	}
	defer st.Close()

	var workers sync.WaitGroup
	defer workers.Wait() // corre después de cancel y antes de st.Close
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	// Con ADGUARD_URL se conectan el catálogo del asistente, el conteo de tiempo y el bloqueo de reglas.
	var opts []web.Option
	if cfg.AdGuardURL != "" {
		client, err := adguard.New(cfg.AdGuardURL, cfg.AdGuardUser, cfg.AdGuardPassword)
		if err != nil {
			return err
		}
		enforcer := tracker.NewEnforcer(client, st, cfg.Location, logger)
		opts = append(opts, web.WithCatalog(client), web.WithDevices(client), web.WithEnforcer(enforcer))

		// Worker periódico: cuenta tiempo desde el querylog y sincroniza bloqueos en AdGuard.
		workers.Add(1)
		go func() {
			defer workers.Done()
			tracker.New(client, st, cfg.Location, logger, tracker.WithEnforcer(enforcer)).Run(ctx)
		}()
	} else {
		logger.Warn("falta ADGUARD_URL: el asistente no podrá listar los servicios, no se contará el tiempo de uso y no se aplicarán bloqueos")
	}

	site, err := web.New(cfg, logger, st, opts...)
	if err != nil {
		return err
	}
	srv := newServer(cfg, site.Handler())

	errCh := make(chan error, 1)
	go func() {
		logger.Info("iniciando servidor HTTP", "puerto", cfg.Port, "zona_horaria", cfg.TimeZone)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
			return
		}
		errCh <- nil
	}()

	select {
	case err := <-errCh:
		return err
	case <-ctx.Done():
		logger.Info("señal de cierre recibida, apagando servidor")
		shutdownCtx, cancelShutdown := context.WithTimeout(context.Background(), shutdownTimeout)
		defer cancelShutdown()

		if err := srv.Shutdown(shutdownCtx); err != nil {
			return err
		}
		return <-errCh
	}
}
