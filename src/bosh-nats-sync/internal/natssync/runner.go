package natssync

import (
	"context"
	"log/slog"
	"time"
)

type Runner struct {
	config *Config
	logger *slog.Logger
	sync   *usersSync
}

func NewRunner(cfg *Config, logger *slog.Logger) *Runner {
	return &Runner{
		config: cfg,
		logger: logger,
		sync:   newUsersSync(cfg, logger, defaultCommandRunner),
	}
}

func (r *Runner) Run(ctx context.Context) error {
	r.logger.Info("Nats Sync starting...")

	// Bootstrap: write the initial NATS config from on-disk subject files
	// immediately, before the director is queried.  This replaces the
	// placeholder token written by pre-start so that health_monitor and the
	// director can authenticate against NATS during director startup.  A
	// failed write or NATS reload here is retried by the next sync.
	if err := r.sync.bootstrap(); err != nil {
		r.logger.Error("Bootstrap failed, will retry on the next sync", "error", err)
	}

	interval := time.Duration(r.config.Intervals.PollUserSync) * time.Second
	// A Timer re-armed after each pass, rather than a Ticker, so every sync is
	// followed by a full interval of quiet. A Ticker would fire again
	// immediately after a pass that outlasted the interval (e.g. while waiting
	// on a slow director).
	timer := time.NewTimer(interval)
	defer timer.Stop()

	for {
		select {
		case <-ctx.Done():
			return nil
		case <-timer.C:
			if err := r.sync.execute(ctx); err != nil {
				// A context error means we're shutting down, not a fatal sync failure.
				if ctx.Err() != nil {
					return nil
				}
				r.logger.Error("Fatal error during sync, shutting down", "error", err)
				return err
			}
			timer.Reset(interval)
		}
	}
}
