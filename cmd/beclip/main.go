// Command beclip is the BeClip server and its admin tool.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/cderici/beclip/internal/admin"
	"github.com/cderici/beclip/internal/auth"
	"github.com/cderici/beclip/internal/clock"
	"github.com/cderici/beclip/internal/config"
	"github.com/cderici/beclip/internal/events"
	"github.com/cderici/beclip/internal/items"
	"github.com/cderici/beclip/internal/seal"
	"github.com/cderici/beclip/internal/server"
	"github.com/cderici/beclip/internal/store"
	"github.com/cderici/beclip/web"
)

const usage = `usage: beclip <command>

commands:
  serve                                 run the HTTP server
  admin enroll [--name NAME]            print a one-time link that registers a passkey
  admin passkey list                    list the registered passkeys
  admin passkey delete ID               delete a passkey (an ID prefix works) and end its sessions
  admin sessions revoke                 end every session
  admin backup [--recipient R] FILE     write an age-encrypted snapshot of the database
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
	case "admin":
		var usageErr bool
		usageErr, err = adminCmd(ctx, args[1:], getenv, stdout, stderr)
		if usageErr {
			fmt.Fprint(stderr, usage)
			return 2
		}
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

	db, err := openDB(ctx, cfg)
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
		MaxFileBytes:   cfg.MaxFileBytes,
	})
	if err != nil {
		return err
	}
	authSvc, err := auth.New(db.Auth(), clk, auth.DefaultConfig(cfg.RPID, cfg.Origin))
	if err != nil {
		return err
	}
	sweepCtx, stopSweeper := context.WithCancel(ctx)
	sweeperDone := make(chan struct{})
	go func() {
		runSweeper(sweepCtx, clk, sweepInterval, log, itemSvc.Sweep, authSvc.Prune)
		close(sweeperDone)
	}()
	// Runs before db.Close (defers run last-in first-out), so no sweep
	// touches a closed database.
	defer func() { stopSweeper(); <-sweeperDone }()

	handler := server.New(server.Deps{
		Origin:         cfg.Origin,
		TrustedProxies: cfg.TrustedProxies,
		Ready:          db.Ping,
		Auth:           authSvc,
		Items:          itemSvc,
		Hub:            hub,
		Clock:          clk,
		Assets:         web.Files,
		Log:            log,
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
	srv.RegisterOnShutdown(handler.CloseStreams)
	log.Info("listening", "addr", ln.Addr().String())

	errc := make(chan error, 1)
	go func() { errc <- srv.Serve(ln) }()
	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
	}
	if err := shutdown(srv, shutdownTimeout, log); err != nil {
		return err
	}
	if err := <-errc; !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	log.Info("stopped")
	return nil
}

// openDB creates the data directory if needed and opens the database.
func openDB(ctx context.Context, cfg config.Config) (*store.DB, error) {
	if err := os.MkdirAll(cfg.DataDir, 0o700); err != nil {
		return nil, fmt.Errorf("BECLIP_DATA_DIR: %w", err)
	}
	return store.Open(ctx, filepath.Join(cfg.DataDir, "beclip.db"))
}

// adminCmd runs "beclip admin ...". usageErr reports a malformed command line.
func adminCmd(ctx context.Context, args []string, getenv func(string) string, stdout, stderr io.Writer) (usageErr bool, err error) {
	cmd := strings.Join(args[:min(len(args), 2)], " ")
	var rest []string
	switch {
	case len(args) >= 1 && args[0] == "enroll":
		cmd, rest = "enroll", args[1:]
	case len(args) >= 1 && args[0] == "backup":
		cmd, rest = "backup", args[1:]
	case cmd == "passkey list" || cmd == "passkey delete" || cmd == "sessions revoke":
		rest = args[2:]
	default:
		return true, nil
	}
	// Each subcommand declares only its own flags.
	fs := flag.NewFlagSet("admin "+cmd, flag.ContinueOnError)
	fs.SetOutput(stderr)
	var name, recipient *string
	switch cmd {
	case "enroll":
		name = fs.String("name", "owner", "name of the first user")
	case "backup":
		recipient = fs.String("recipient", "", "age recipient for the backup (default BECLIP_BACKUP_RECIPIENT)")
	}
	if err := fs.Parse(rest); err != nil {
		return true, nil
	}
	wantArgs := map[string]int{"enroll": 0, "passkey list": 0, "passkey delete": 1, "sessions revoke": 0, "backup": 1}[cmd]
	if fs.NArg() != wantArgs {
		return true, nil
	}

	cfg, err := config.Load(getenv)
	if err != nil {
		return false, err
	}
	db, err := openDB(ctx, cfg)
	if err != nil {
		return false, err
	}
	defer db.Close()
	if cmd == "backup" {
		r := *recipient
		if r == "" {
			r = cfg.BackupRecipient
		}
		return false, admin.Backup(ctx, db, cfg.DataDir, r, fs.Arg(0), stdout)
	}
	authSvc, err := auth.New(db.Auth(), clock.Real{}, auth.DefaultConfig(cfg.RPID, cfg.Origin))
	if err != nil {
		return false, err
	}
	switch cmd {
	case "enroll":
		link := func(token string) string { return server.EnrollLink(cfg.Origin, token) }
		return false, admin.Enroll(ctx, authSvc, link, *name, stdout)
	case "passkey list":
		return false, admin.PasskeyList(ctx, authSvc, stdout)
	case "passkey delete":
		return false, admin.PasskeyDelete(ctx, authSvc, fs.Arg(0), stdout)
	default: // "sessions revoke"
		return false, admin.SessionsRevoke(ctx, authSvc, stdout)
	}
}

// shutdownTimeout is how long serve waits for requests to finish when it
// stops, before it closes the remaining connections.
const shutdownTimeout = 10 * time.Second

// shutdown stops srv gracefully. A request still running after timeout
// (for example an event stream blocked writing to a client that stopped
// reading) has its connection closed instead.
func shutdown(srv *http.Server, timeout time.Duration, log *slog.Logger) error {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	if err := srv.Shutdown(ctx); err != nil {
		log.Warn("graceful shutdown timed out; closing connections", "err", err)
		return srv.Close()
	}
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
