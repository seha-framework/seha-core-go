package main

import (
	"context"
	"fmt"
	"github.com/seha-framework/seha-core-go/i18n"
	"io"
	"strconv"

	"github.com/seha-framework/seha-core-go/auth/password"
	"github.com/seha-framework/seha-core-go/config"
	"github.com/seha-framework/seha-core-go/data"
	"github.com/seha-framework/seha-core-go/seed"
)

func cmdDeposit(root string, args []string, out, errw io.Writer) int {
	var o seed.Options
	var targets []string
	for i := 0; i < len(args); i++ {
		switch {
		case args[i] == "--seed" && i+1 < len(args):
			i++
			n, err := strconv.ParseUint(args[i], 10, 64)
			if err != nil || n == 0 {
				fmt.Fprintln(errw, i18n.T("lode deposit: --seed expects a positive integer"))
				return 2
			}
			o.Seed = n
		case len(args[i]) > 0 && args[i][0] != '-':
			targets = append(targets, args[i])
		default:
			fmt.Fprintln(errw, i18n.T("usage: lode deposit [name...] [--seed N]"))
			return 2
		}
	}
	cfg, err := config.Load(root, envOrLocal())
	if err != nil {
		i18n.Fprintf(errw, "lode deposit: %v\n", err)
		return 1
	}
	o.Prod = cfg.Env == config.EnvProd
	set, err := seed.Load(root)
	if err != nil {
		i18n.Fprintf(errw, "lode deposit: %v\n", err)
		return 1
	}
	deps, err := set.Order(targets)
	if err != nil {
		i18n.Fprintf(errw, "lode deposit: %v\n", err)
		return 1
	}
	h, err := password.New(password.Params{
		MemoryKiB: cfg.Password.MemoryKiB, Iterations: cfg.Password.Iterations,
		Parallelism: cfg.Password.Parallelism,
		MinLength:   cfg.Password.MinLength, MaxLength: cfg.Password.MaxLength,
	})
	if err != nil {
		i18n.Fprintf(errw, "lode deposit: %v\n", err)
		return 1
	}
	o.Hasher = h
	db, err := data.Open(root, cfg.Database)
	if err != nil {
		i18n.Fprintf(errw, "lode deposit: %v\n", err)
		return 1
	}
	defer db.Close()
	res, err := set.Run(context.Background(), db, deps, o)
	if err != nil {
		i18n.Fprintf(errw, "lode deposit: %v (nothing was inserted)\n", err)
		return 1
	}
	for _, r := range res {
		fmt.Fprintf(out, "%-20s %d ligne(s)\n", r.Deposit, r.Rows)
	}
	return 0
}
