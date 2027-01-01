// Command opsctl is the operator's tool. Run it without arguments for help.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/jackc/pgx/v5/pgxpool"

	"order-sync/internal/adapter/postgres"
	"order-sync/internal/adapter/secrets"
	"order-sync/internal/platform/config"
	"order-sync/internal/platform/telemetry"
	"order-sync/internal/usecase"
)

const usage = `opsctl looks at the sync queue and repairs it.

Read only:
  queue-stats                 the queue at a glance, and why jobs failed
  inspect <order_id>          everything about one job
  blockers                    who holds up the database: locks, old transactions
      --min 10s               how long a transaction must have been open

Change something. Without --execute these only say what they would do:
  replay <order_id>           send a dead or failed order again
      --erp-checked           you looked in the ERP and the order is not there:
                              needs --seen with the code from before you looked
  replay --tenant T --error E send many again, up to 100; either flag is enough
  mark-synced <order_id>      the order is in the ERP already: close the job
      --erp-reference R       its reference there
  To do it, add: --execute --by NAME --seen CODE
  inspect and every dry run print the code. It stands for the job as it was
  then: if anything happens to the job in between, nothing is changed.

Releases:
  migrate                     apply the schema changes, before the new release
  backfill-erp-reference      fill the column for old jobs, after it
`

func main() {
	slog.SetDefault(telemetry.NewLogger(os.Stderr, "opsctl"))
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()
	if err := run(ctx, os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "opsctl:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, out io.Writer) error {
	if len(args) == 0 {
		fmt.Fprint(out, usage)
		return errors.New("no command given")
	}
	name, args := args[0], args[1:]
	switch name {
	case "help", "-h", "--help":
		fmt.Fprint(out, usage)
		return nil
	case "queue-stats":
		return queueStats(ctx, args, out)
	case "inspect":
		return inspect(ctx, args, out)
	case "blockers":
		return blockers(ctx, args, out)
	case "replay":
		return replay(ctx, args, out)
	case "mark-synced":
		return markSynced(ctx, args, out)
	case "migrate":
		return migrate(ctx, args)
	case "backfill-erp-reference":
		return backfill(ctx, args)
	default:
		return fmt.Errorf("unknown command %q, see opsctl help", name)
	}
}

// parse reads flags before and after the positional arguments, and insists on
// how many of those there are.
func parse(fs *flag.FlagSet, args []string, min, max int) ([]string, error) {
	fs.SetOutput(io.Discard) // the error says it
	var positional []string
	for {
		if err := fs.Parse(args); err != nil {
			return nil, err
		}
		if fs.NArg() == 0 {
			break
		}
		positional = append(positional, fs.Arg(0))
		args = fs.Args()[1:]
	}
	if len(positional) < min || len(positional) > max {
		return nil, fmt.Errorf("wrong number of arguments for %s, see opsctl help", fs.Name())
	}
	return positional, nil
}

type poolFunc func(context.Context, string, postgres.PasswordFunc) (*pgxpool.Pool, error)

// connect opens the database. Read-only commands pass NewReadOnlyPool.
func connect(ctx context.Context, newPool poolFunc) (*pgxpool.Pool, error) {
	cfg, password, err := settings(ctx)
	if err != nil {
		return nil, err
	}
	return newPool(ctx, cfg.DatabaseURL, password)
}

func settings(ctx context.Context) (config.Config, postgres.PasswordFunc, error) {
	cfg, err := config.Load()
	if err != nil {
		return config.Config{}, nil, err
	}
	password, err := secrets.Source(ctx, cfg.DBSecretARN)
	return cfg, password, err
}

func newOps(pool *pgxpool.Pool) usecase.Ops {
	return usecase.Ops{Orders: postgres.Orders{Pool: pool}, Jobs: postgres.Ops{Pool: pool}}
}
