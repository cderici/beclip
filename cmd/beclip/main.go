// Command beclip is the BeClip server and its admin tool.
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/cderici/beclip/internal/clock"
	"github.com/cderici/beclip/internal/config"
	"github.com/cderici/beclip/internal/events"
	"github.com/cderici/beclip/internal/items"
	"github.com/cderici/beclip/internal/seal"
	"github.com/cderici/beclip/internal/server"
	"github.com/cderici/beclip/internal/store"
)

const usage = `usage: beclip <command>

commands:
  serve    run the HTTP server
`

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := run(ctx, os.Args[1:], os.Getenv, os.Stdout, os.Stderr)
	stop()
	os.Exit(code)
}

// run executes one command and returns the process exit code:
// 0 on success, 1 on a runtime error, 2 on a usage error.
func run(ctx context.Context, args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, usage)
		return 2
	}
	var err error
	switch args[0] {
	case "serve":
		err = serve(ctx, getenv, stdout)
	default:
		fmt.Fprintf(stderr, "beclip: unknown command %q\n%s", args[0], usage)
		return 2
	}
	if err != nil {
		fmt.Fprintf(stderr, "beclip: %v\n", err)
		return 1
	}
	return 0
}

func serve(ctx context.Context, getenv func(string) string, logOut io.Writer) error {
	cfg, err := config.Load(getenv)
	if err != nil {
		return err
	}
	if err := cfg.VerifyPaths(); err != nil {
		return err
	}
	master, err := seal.LoadKeyFile(cfg.KeyFile)
	if err != nil {
		return err
	}
	sealer, err := seal.New(master)
	if err != nil {
		return err
	}
	log := slog.New(slog.NewJSONHandler(logOut, nil))

	if err := os.MkdirAll(cfg.DataDir, 0o700); err != nil {
		return fmt.Errorf("BECLIP_DATA_DIR: %w", err)
	}
	db, err := store.Open(ctx, filepath.Join(cfg.DataDir, "beclip.db"))
	if err != nil {
		return err
	}
	defer db.Close()

	clk := clock.Real{}
	hub := events.New()
	itemSvc, err := items.New(ctx, db.Items(), sealer, hubPublisher{hub}, clk, items.Config{
		RetentionItems: cfg.RetentionItems,
		RetentionDays:  cfg.RetentionDays,
		SensitiveTTL:   cfg.SensitiveTTL,
		MaxTextBytes:   cfg.MaxTextBytes,
	})
	if err != nil {
		return err
	}
	sweepCtx, stopSweeper := context.WithCancel(ctx)
	sweeperDone := make(chan struct{})
	go func() {
		runSweeper(sweepCtx, clk, sweepInterval, log, itemSvc.Sweep)
		close(sweeperDone)
	}()
	// Runs before db.Close (defers run last-in first-out), so no sweep
	// touches a closed database.
	defer func() { stopSweeper(); <-sweeperDone }()

	handler := server.New(server.Deps{
		Ready: db.Ping,
	})
	ln, err := net.Listen("tcp", cfg.Listen)
	if err != nil {
		return fmt.Errorf("BECLIP_LISTEN: %w", err)
	}
	srv := &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       120 * time.Second,
		ErrorLog:          slog.NewLogLogger(log.Handler(), slog.LevelWarn),
	}
	log.Info("listening", "addr", ln.Addr().String())

	errc := make(chan error, 1)
	go func() { errc <- srv.Serve(ln) }()
	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
	}
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		return err
	}
	if err := <-errc; !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	log.Info("stopped")
	return nil
}

// sweepInterval is how often expiry and retention run.
const sweepInterval = 30 * time.Second

// runSweeper calls each sweep function on every tick until ctx ends.
// A failing sweep is logged and retried on the next tick.
func runSweeper(ctx context.Context, clk clock.Clock, interval time.Duration, log *slog.Logger, sweeps ...func(context.Context) error) {
	t := clk.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C():
			for _, sweep := range sweeps {
				if err := sweep(ctx); err != nil && ctx.Err() == nil {
					log.Error("sweep failed", "err", err)
				}
			}
		}
	}
}

// hubPublisher lets the item service announce changes through the hub.
type hubPublisher struct{ hub *events.Hub }

func (p hubPublisher) Publish(userID int64, ev items.Event) {
	p.hub.Publish(userID, events.Event{Type: ev.Type, Data: ev})
}
