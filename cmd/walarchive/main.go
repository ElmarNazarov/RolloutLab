// Command rolloutlab-walarchive is the WAL archive helper of the team profile's metadata
// PostgreSQL (RL-NFR-11). It runs inside the metadata server container:
//
//	archive_command = 'rolloutlab-walarchive push %p %f'
//	restore_command = 'rolloutlab-walarchive fetch %f %p'
//	pg_basebackup -D - -Ft -X none | rolloutlab-walarchive base-push
//	rolloutlab-walarchive base-fetch latest | tar -x -C "$PGDATA"
//	rolloutlab-walarchive base-list
//
// The object store is configured by ROLLOUTLAB_PITR_S3_* (ENDPOINT, BUCKET, KEY_PREFIX, REGION,
// ACCESS_KEY[_FILE], SECRET_KEY[_FILE], CREATE_BUCKET). Exit status: 0 success, 1 not found
// (restore_command: end of the archive) or a retryable archive failure, 2 usage, 128 integrity or
// infrastructure failure during fetch (above 125, so PostgreSQL aborts recovery instead of
// treating a corrupt or unreachable archive as its end).
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	"github.com/rolloutlab/rolloutlab/internal/domain"
	"github.com/rolloutlab/rolloutlab/internal/pitr"
	"github.com/rolloutlab/rolloutlab/internal/storage"
)

const (
	exitOK       = 0
	exitNotFound = 1
	exitUsage    = 2
	exitAbort    = 128
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := run(ctx, os.Args[1:], os.Stdin, os.Stdout, os.Stderr, os.Getenv, openArchive)
	stop()
	os.Exit(code)
}

func openArchive(ctx context.Context, getenv func(string) string) (*pitr.Archive, error) {
	cfg, ok, err := storage.S3ConfigFromEnv("ROLLOUTLAB_PITR_S3_", getenv)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, errors.New("ROLLOUTLAB_PITR_S3_ENDPOINT is not set")
	}
	obj, err := storage.NewS3ObjectStore(ctx, cfg)
	if err != nil {
		return nil, err
	}
	return &pitr.Archive{Obj: obj, Prefix: cfg.Prefix, Spool: getenv("ROLLOUTLAB_PITR_SPOOL")}, nil
}

type opener func(context.Context, func(string) string) (*pitr.Archive, error)

func run(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer, getenv func(string) string, open opener) int {
	usage := func() int {
		fmt.Fprintln(stderr, "usage: rolloutlab-walarchive push <path> <name> | fetch <name> <path> | base-push [label] | base-fetch <label|latest> | base-list")
		return exitUsage
	}
	if len(args) == 0 {
		return usage()
	}
	want := map[string]int{"push": 3, "fetch": 3, "base-fetch": 2, "base-list": 1}
	if n, ok := want[args[0]]; ok && len(args) != n {
		return usage()
	}
	if args[0] == "base-push" && len(args) > 2 {
		return usage()
	}
	if _, ok := want[args[0]]; !ok && args[0] != "base-push" {
		return usage()
	}
	a, err := open(ctx, getenv)
	if err != nil {
		fmt.Fprintln(stderr, "rolloutlab-walarchive:", err)
		if args[0] == "fetch" || args[0] == "base-fetch" {
			return exitAbort
		}
		return exitNotFound
	}
	switch args[0] {
	case "push":
		if err := a.PushWAL(ctx, args[1], args[2]); err != nil {
			fmt.Fprintln(stderr, "rolloutlab-walarchive push:", err)
			return exitNotFound
		}
	case "fetch":
		if err := a.FetchWAL(ctx, args[1], args[2]); err != nil {
			if domain.CodeOf(err) == domain.CodeNotFound {
				return exitNotFound
			}
			fmt.Fprintln(stderr, "rolloutlab-walarchive fetch:", err)
			return exitAbort
		}
	case "base-push":
		label := ""
		if len(args) == 2 {
			label = args[1]
		}
		l, sum, err := a.PushBase(ctx, stdin, label)
		if err != nil {
			fmt.Fprintln(stderr, "rolloutlab-walarchive base-push:", err)
			return exitNotFound
		}
		fmt.Fprintf(stdout, "%s sha256:%s\n", l, sum)
	case "base-fetch":
		if _, err := a.FetchBase(ctx, args[1], stdout); err != nil {
			fmt.Fprintln(stderr, "rolloutlab-walarchive base-fetch:", err)
			if domain.CodeOf(err) == domain.CodeNotFound {
				return exitNotFound
			}
			return exitAbort
		}
	case "base-list":
		bases, err := a.Bases(ctx)
		if err != nil {
			fmt.Fprintln(stderr, "rolloutlab-walarchive base-list:", err)
			return exitNotFound
		}
		for _, b := range bases {
			fmt.Fprintln(stdout, b)
		}
	}
	return exitOK
}
