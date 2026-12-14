package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"bosh-nats-sync/internal/natssync"
)

func main() {
	configFile := flag.String("c", "", "configuration file")
	flag.StringVar(configFile, "config", "", "configuration file")
	flag.Parse()

	if *configFile == "" {
		fmt.Fprintf(os.Stderr, "Usage: bosh-nats-sync -c <config_file>\n")
		flag.PrintDefaults()
		os.Exit(1)
	}

	cfg, err := natssync.LoadConfig(*configFile)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error loading config: %s\n", err)
		os.Exit(1)
	}

	logger, err := natssync.NewLogger(cfg)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error opening log: %s\n", err)
		os.Exit(1)
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	if err := natssync.NewRunner(cfg, logger).Run(ctx); err != nil {
		logger.Error("Fatal error, shutting down", "error", err)
		os.Exit(1)
	}
}
