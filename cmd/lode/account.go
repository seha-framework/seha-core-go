package main

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"github.com/seha-framework/seha-core-go/i18n"
	"io"
	"net/mail"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"time"

	"github.com/seha-framework/seha-core-go/auth"
	"github.com/seha-framework/seha-core-go/auth/password"
	"github.com/seha-framework/seha-core-go/auth/sqlstore"
	"github.com/seha-framework/seha-core-go/config"
	"github.com/seha-framework/seha-core-go/data"
)

var scopeRe = regexp.MustCompile(`^[a-z][a-z0-9_.:-]{0,63}$`)

// uuid7 returns an RFC 9562 version 7 UUID.
func uuid7(now time.Time) string {
	var b [16]byte
	binary.BigEndian.PutUint64(b[:8], uint64(now.UnixMilli())<<16)
	rand.Read(b[6:])
	b[6] = b[6]&0x0f | 0x70
	b[8] = b[8]&0x3f | 0x80
	h := hex.EncodeToString(b[:])
	return h[:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:]
}

// readSecret reads one line from stdin, without echo when stdin is a terminal.
// The password is never accepted as an argument: it would end up in shell history.
func readSecret(prompt string, errw io.Writer) (string, error) {
	fi, _ := os.Stdin.Stat()
	tty := fi != nil && fi.Mode()&os.ModeCharDevice != 0
	if tty {
		fmt.Fprint(errw, prompt)
		off := exec.Command("stty", "-echo")
		off.Stdin = os.Stdin
		if err := off.Run(); err != nil {
			return "", fmt.Errorf("cannot disable terminal echo: %w", err)
		}
		defer func() {
			on := exec.Command("stty", "echo")
			on.Stdin = os.Stdin
			on.Run()
			fmt.Fprintln(errw)
		}()
	}
	line, err := bufio.NewReader(os.Stdin).ReadString('\n')
	if err != nil && err != io.EOF {
		return "", err
	}
	return strings.TrimRight(line, "\r\n"), nil
}

func cmdAccountNew(root string, args []string, out, errw io.Writer) int {
	var email string
	var scopes []string
	for i := 0; i < len(args); i++ {
		switch {
		case args[i] == "--email" && i+1 < len(args):
			i++
			email = strings.ToLower(strings.TrimSpace(args[i]))
		case args[i] == "--scopes" && i+1 < len(args):
			i++
			for _, s := range strings.Split(args[i], ",") {
				if s = strings.TrimSpace(s); s != "" {
					scopes = append(scopes, s)
				}
			}
		default:
			fmt.Fprintln(errw, i18n.T("usage: lode account:new --email <address> [--scopes a,b] (password read from standard input)"))
			return 2
		}
	}
	if a, err := mail.ParseAddress(email); err != nil || a.Address != email || len(email) > 254 {
		fmt.Fprintln(errw, i18n.T("lode account:new: invalid email address"))
		return 2
	}
	for _, s := range scopes {
		if !scopeRe.MatchString(s) {
			i18n.Fprintf(errw, "lode account:new: invalid scope %q\n", s)
			return 2
		}
	}
	cfg, err := config.Load(root, envOrLocal())
	if err != nil {
		i18n.Fprintf(errw, "lode account:new: %v\n", err)
		return 1
	}
	pw, err := readSecret(i18n.T("password: "), errw)
	if err != nil {
		i18n.Fprintf(errw, "lode account:new: %v\n", err)
		return 1
	}
	h, err := password.New(password.Params{
		MemoryKiB: cfg.Password.MemoryKiB, Iterations: cfg.Password.Iterations,
		Parallelism: cfg.Password.Parallelism,
		MinLength:   cfg.Password.MinLength, MaxLength: cfg.Password.MaxLength,
	})
	if err != nil {
		i18n.Fprintf(errw, "lode account:new: %v\n", err)
		return 1
	}
	if err := h.CheckPolicy(pw); err != nil {
		i18n.Fprintf(errw, "lode account:new: %v\n", err)
		return 1
	}
	hash, err := h.Hash(pw)
	if err != nil {
		i18n.Fprintf(errw, "lode account:new: %v\n", err)
		return 1
	}
	db, err := data.Open(root, cfg.Database)
	if err != nil {
		i18n.Fprintf(errw, "lode account:new: %v\n", err)
		return 1
	}
	defer db.Close()
	accounts := sqlstore.New(db).Accounts
	ctx := context.Background()
	if existing, err := accounts.FindByEmail(ctx, email); err != nil {
		i18n.Fprintf(errw, "lode account:new: %v\n", err)
		return 1
	} else if existing != nil {
		fmt.Fprintln(errw, i18n.T("lode account:new: an account already exists for this address"))
		return 1
	}
	id := uuid7(time.Now())
	if err := accounts.Create(ctx, auth.Account{ID: id, Email: email, PasswordHash: hash, Scopes: scopes}); err != nil {
		i18n.Fprintf(errw, "lode account:new: %v\n", err)
		return 1
	}
	i18n.Fprintf(out, "account created  %s  %s\n", id, email)
	return 0
}
