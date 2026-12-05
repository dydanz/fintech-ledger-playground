package main

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"
	"golang.org/x/term"

	"fintech-ledger-playground/internal/config"
	"fintech-ledger-playground/internal/iam/access"
	"fintech-ledger-playground/internal/iam/audit"
	"fintech-ledger-playground/internal/iam/store"
	"fintech-ledger-playground/internal/logger"
	"fintech-ledger-playground/internal/repository"
	"fintech-ledger-playground/internal/service"
	"fintech-ledger-playground/internal/startup"
)

// bootstrapSuperAdmin connects to Postgres and Redis and runs
// runBootstrap on the process's stdin.
func bootstrapSuperAdmin(cfg config.Config, log *slog.Logger, args []string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute) // time to type the password
	defer cancel()
	db, err := startup.ConnectPostgres(ctx, log, cfg.DatabaseURL, 2)
	if err != nil {
		return err
	}
	defer db.Close()
	rdb, err := connectRedis(ctx, log, cfg)
	if err != nil {
		return err
	}
	defer rdb.Close()
	return runBootstrap(ctx, log, db, rdb, cfg.BcryptCost, args, os.Stdin, os.Stdout, os.Stderr)
}

// runBootstrap is `iam-api bootstrap-superadmin --email --by --reason`.
// For a new email the password is read from stdin: typed twice without
// echo on a terminal, else the first line. Never a flag, env var or file.
// It prints the user id, never the email. The iam.bootstrap event is the
// service's.
func runBootstrap(ctx context.Context, log *slog.Logger, db *pgxpool.Pool, rdb redis.UniversalClient, bcryptCost int,
	args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("bootstrap-superadmin", flag.ContinueOnError)
	fs.SetOutput(stderr)
	email := fs.String("email", "", "the super admin's email; registered if new")
	by := fs.String("by", "", "who is running this (kept as the membership's granted_by)")
	reason := fs.String("reason", "", "why, 10-500 characters (kept in the membership and the audit log)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected arguments %q", fs.Args())
	}
	st := store.New(db, audit.NewWriter()).WithRefresher(access.New(rdb))
	svc := service.NewSuperAdminService(st, bcryptCost)
	res, err := svc.Bootstrap(logger.WithContext(ctx, log), *email, *by, *reason, passwordPrompt(stdin, stderr))
	var v *service.ValidationError
	switch {
	case errors.As(err, &v):
		return err
	case errors.Is(err, store.ErrSuperAdminExists):
		return errors.New("super-admins already has an active member: only the first super admin is bootstrapped; add others with the admin API")
	case errors.Is(err, repository.ErrEmailTaken):
		return errors.New("that email was registered while this ran; run it again to add the existing user")
	case errors.Is(err, store.ErrCacheStale):
		fmt.Fprintln(stderr, "warning: Redis wasn't updated; if the user is logged in, they get the access at their next login")
	case err != nil:
		return err
	}
	how := "an existing user"
	if res.Created {
		how = "registered by this run"
	}
	fmt.Fprintf(stdout, "user %s is now a super admin (%s)\n", res.UserID, how)
	return nil
}

// passwordPrompt reads the new user's password from in, prompting on
// prompt. On a terminal it's typed twice without echo; otherwise it's the
// first line of in (e.g. a pipe in tests), without the line ending.
func passwordPrompt(in io.Reader, prompt io.Writer) func() (string, error) {
	return func() (string, error) {
		if f, ok := in.(*os.File); ok && term.IsTerminal(int(f.Fd())) {
			read := func(label string) ([]byte, error) {
				fmt.Fprint(prompt, label)
				defer fmt.Fprintln(prompt)
				return term.ReadPassword(int(f.Fd()))
			}
			p1, err := read("Password for the new user (8-72 bytes): ")
			if err != nil {
				return "", err
			}
			p2, err := read("Again: ")
			if err != nil {
				return "", err
			}
			if !bytes.Equal(p1, p2) {
				return "", &service.ValidationError{Msg: "the passwords don't match"}
			}
			return string(p1), nil
		}
		line, err := bufio.NewReader(in).ReadString('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return "", err
		}
		return strings.TrimRight(line, "\r\n"), nil
	}
}
