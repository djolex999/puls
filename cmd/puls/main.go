// Command puls checks whether the sites in a YAML file are up, fast enough,
// and have a TLS certificate that is not about to expire.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/djolex999/puls/internal/check"
	"github.com/djolex999/puls/internal/config"
	"github.com/djolex999/puls/internal/notify"
	"github.com/djolex999/puls/internal/report"
)

const usageText = `Usage:
  puls check <file> [--json] [--telegram]

Checks every site in the YAML file concurrently and prints a table. With
--json it prints one JSON array instead, with durations in milliseconds.
With --telegram it also sends one Telegram message per failed site.

--telegram reads PULS_TELEGRAM_TOKEN and PULS_TELEGRAM_CHAT_ID from the
environment and refuses to run if either is empty.

Exit codes:
  0  every site is ok or slow
  1  at least one site failed
  2  the config is invalid or the command line is wrong
`

// run executes the command line and returns the process exit code.
//
// WHY it takes writers and returns an int: main stays a two-line wrapper, and
// tests can exercise every exit path without spawning a process.
func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		usage(stderr)
		return 2
	}

	switch args[0] {
	case "check":
		// The only command; handled below.
	case "help", "-h", "--help":
		usage(stdout)
		return 0
	default:
		fmt.Fprintf(stderr, "puls: unknown command %q\n\n", args[0])
		usage(stderr)
		return 2
	}

	fs := flag.NewFlagSet("check", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() { usage(stderr) }
	jsonOutput := fs.Bool("json", false, "print one JSON array instead of a table")
	telegram := fs.Bool("telegram", false, "send one Telegram message per failed site")

	// WHY this split: the flag package stops parsing at the first positional
	// argument, so `puls check sites.yaml --json` would leave --json unread.
	// Gathering flags first makes their position on the line irrelevant.
	var flags, positional []string
	for _, arg := range args[1:] {
		if strings.HasPrefix(arg, "-") {
			flags = append(flags, arg)
		} else {
			positional = append(positional, arg)
		}
	}

	if err := fs.Parse(append(flags, positional...)); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		// The flag package already printed which flag was bad; add the usage.
		usage(stderr)
		return 2
	}

	if fs.NArg() != 1 {
		usage(stderr)
		return 2
	}

	// WHY before config.Load and the checks: an operator who asked for alerts
	// should hear about missing credentials immediately, not after a full run
	// whose result cannot be delivered. Only names are printed, never values.
	telegramToken := os.Getenv("PULS_TELEGRAM_TOKEN")
	telegramChatID := os.Getenv("PULS_TELEGRAM_CHAT_ID")
	if *telegram {
		var missing []string
		if telegramToken == "" {
			missing = append(missing, "PULS_TELEGRAM_TOKEN")
		}
		if telegramChatID == "" {
			missing = append(missing, "PULS_TELEGRAM_CHAT_ID")
		}
		if len(missing) > 0 {
			fmt.Fprintf(stderr, "puls: --telegram needs %s\n", strings.Join(missing, " and "))
			return 2
		}
	}

	cfg, err := config.Load(fs.Arg(0))
	if err != nil {
		// WHY exit 2: an unreadable file and an invalid config are both
		// operator mistakes, and the spec reserves 0 and 1 for check outcomes.
		fmt.Fprintf(stderr, "puls: %v\n", err)
		return 2
	}

	// WHY signal.NotifyContext: Ctrl-C cancels the ctx handed to every check,
	// so in-flight requests stop instead of waiting out their own timeouts.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// WHY no http.Client.Timeout: each attempt gets its own context deadline
	// from cfg.Timeout, and Ctrl-C cancels every in-flight check through ctx.
	// Client.Timeout applies per Do call, not across sites, but the caller
	// cannot cancel it.
	client := &http.Client{}

	results := check.CheckAll(ctx, client, cfg)

	if *jsonOutput {
		err = report.JSON(stdout, results)
	} else {
		err = report.Table(stdout, results)
	}
	if err != nil {
		// A failed write is not a check failure, so it must not look like exit 1.
		fmt.Fprintf(stderr, "puls: write output: %v\n", err)
		return 2
	}

	exitCode := report.ExitCode(results)

	// WHY only on failure and why the error is a warning: the exit code
	// describes the health of the sites. An undelivered alert is worth
	// telling the operator about, but it must not turn a healthy run into a
	// failed one.
	if *telegram && exitCode == 1 {
		if err := notify.Telegram(ctx, client, telegramToken, telegramChatID, results); err != nil {
			fmt.Fprintf(stderr, "puls: warning: %v\n", err)
		}
	}

	return exitCode
}

// usage writes the command-line help to w.
func usage(w io.Writer) {
	fmt.Fprint(w, usageText)
}

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}
