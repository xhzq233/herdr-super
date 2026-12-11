package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"herdr-super/internal/agyaccount"
	"herdr-super/internal/terminal"
	"herdr-super/internal/web"
)

func main() {
	if agyaccount.IsCLIInvocation(os.Args[0], os.Args[1:]) {
		os.Exit(agyaccount.RunCLI(agyaccount.CLIArgs(os.Args[0], os.Args[1:]), os.Stdout, os.Stderr, os.Getenv))
	}
	if len(os.Args) == 3 && os.Args[1] == terminal.AttachClientCommand {
		if err := terminal.RunAttach(os.Args[2], os.Stdin, os.Stdout); err != nil {
			fmt.Fprintf(os.Stderr, "herdr-super-web: %v\n", err)
			os.Exit(1)
		}
		return
	}

	cfg, err := web.ParseConfig(os.Args[1:], os.Getenv)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			_, _ = os.Stdout.WriteString(web.UsageText())
			os.Exit(0)
		}
		fmt.Fprintf(os.Stderr, "herdr-super-web: %v\n", err)
		os.Exit(2)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if err := web.Run(ctx, cfg, os.Stdout, os.Stderr); err != nil {
		fmt.Fprintf(os.Stderr, "herdr-super-web: %v\n", err)
		os.Exit(1)
	}
}
