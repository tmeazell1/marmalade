package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"

	"github.com/tmeazell1/marmalade/internal/check"
	"github.com/tmeazell1/marmalade/internal/config"
	"github.com/tmeazell1/marmalade/internal/httpclient"
)

func main() {
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	if len(args) == 0 || args[0] != "check" {
		fmt.Fprintln(os.Stderr, "Usage: marmalade check [--config path]")
		return 2
	}
	flags := flag.NewFlagSet("check", flag.ContinueOnError)
	path := flags.String("config", "", "optional YAML configuration path")
	if err := flags.Parse(args[1:]); err != nil {
		return 2
	}
	if flags.NArg() != 0 {
		fmt.Fprintln(os.Stderr, "Unexpected arguments")
		return 2
	}
	cfg, err := config.Load(*path, os.LookupEnv)
	if err != nil {
		fmt.Fprintln(os.Stderr, "Configuration error:", err)
		return 1
	}
	client := httpclient.New(slog.New(slog.NewTextHandler(os.Stderr, nil)))
	exit := 0
	for _, result := range check.Run(context.Background(), cfg, client) {
		if result.Err != nil {
			fmt.Printf("%s: FAILED (%s)\n", result.Service, result.Err)
			exit = 1
		} else {
			fmt.Printf("%s: OK (version %s)\n", result.Service, result.Version)
		}
	}
	return exit
}
