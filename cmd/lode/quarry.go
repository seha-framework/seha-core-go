package main

import (
	"context"
	"io"
	"os"
	"os/signal"
	"strconv"
	"syscall"

	"github.com/seha-framework/seha-core-go/config"
	"github.com/seha-framework/seha-core-go/data"
	"github.com/seha-framework/seha-core-go/i18n"
	"github.com/seha-framework/seha-core-go/quarry"
)

// cmdQuarry serves the local database console until interrupted.
func cmdQuarry(root string, args []string, out, errw io.Writer) int {
	port := 0
	for i := 0; i < len(args); i++ {
		if args[i] == "--port" && i+1 < len(args) {
			i++
			p, err := strconv.Atoi(args[i])
			if err != nil || p < 1024 || p > 65535 {
				i18n.Fprintf(errw, "lode quarry: --port expects a number from 1024 to 65535\n")
				return 2
			}
			port = p
			continue
		}
		i18n.Fprintf(errw, "usage: lode quarry [--port N]\n")
		return 2
	}
	env := envOrLocal()
	if env == config.EnvProd {
		i18n.Fprintf(errw, "lode quarry: refused in production\n")
		return 1
	}
	cfg, err := config.Load(root, env)
	if err != nil {
		i18n.Fprintf(errw, "lode quarry: %v\n", err)
		return 1
	}
	db, err := data.Open(root, cfg.Database)
	if err != nil {
		i18n.Fprintf(errw, "lode quarry: %v\n", err)
		return 1
	}
	defer db.Close()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	name := cfg.Database.Driver
	if conn, err := db.Conn(ctx); err == nil {
		if n, err := db.Dialect().DatabaseName(ctx, conn); err == nil && n != "" {
			name = n
		}
		conn.Close()
	}
	s := &quarry.Server{DB: db, Database: name, Log: errw}
	ln, link, err := s.Listen(port)
	if err != nil {
		i18n.Fprintf(errw, "lode quarry: %v\n", err)
		return 1
	}
	i18n.Fprintf(out, "quarry  %s (%s, env %s)\nopen    %s\nThe link works once and only on this machine. Ctrl+C stops the console.\n", name, db.Dialect().Name(), env, link)
	if err := s.Serve(ctx, ln); err != nil {
		i18n.Fprintf(errw, "lode quarry: %v\n", err)
		return 1
	}
	return 0
}
