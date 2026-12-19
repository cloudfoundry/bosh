package runner

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/cloudfoundry/bosh/src/bosh-monitor/pkg/config"
	"github.com/cloudfoundry/bosh/src/bosh-monitor/pkg/director"
	"github.com/cloudfoundry/bosh/src/bosh-monitor/pkg/events"
	"github.com/cloudfoundry/bosh/src/bosh-monitor/pkg/instance"
	hmNats "github.com/cloudfoundry/bosh/src/bosh-monitor/pkg/nats"
	"github.com/cloudfoundry/bosh/src/bosh-monitor/pkg/pluginhost"
	"github.com/cloudfoundry/bosh/src/bosh-monitor/pkg/processor"
	"github.com/cloudfoundry/bosh/src/bosh-monitor/pkg/resurrection"
	"github.com/cloudfoundry/bosh/src/bosh-monitor/pkg/server"
)

// Must be comfortably smaller than server.PulseTimeout.
var pulseInterval = 10 * time.Second

type natsClient interface {
	Connect(ctx context.Context, cfg hmNats.Config) error
	Subscribe(handler hmNats.MessageHandler) error
	SubscribeDirectorAlerts(handler func(payload string)) error
	Close()
}

var newNATSClient = func(logger *slog.Logger) natsClient {
	return hmNats.NewClient(logger)
}

type Runner struct {
	cfg    *config.Config
	logger *slog.Logger

	mu     sync.Mutex
	cancel context.CancelFunc

	natsClient      natsClient
	directorClient  *director.Client
	instanceManager *instance.Manager
	eventProcessor  *processor.EventProcessor
	pluginHost      *pluginhost.Host
	httpServer      *server.Server
	resurrectionMgr *resurrection.Manager
	directorMonitor *hmNats.DirectorMonitor
}

func New(cfg *config.Config, logger *slog.Logger) *Runner {
	return &Runner{
		cfg:    cfg,
		logger: logger,
	}
}

func (r *Runner) Stop() {
	r.mu.Lock()
	cancel := r.cancel
	r.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (r *Runner) Run(ctx context.Context) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	r.mu.Lock()
	r.cancel = cancel
	r.mu.Unlock()

	r.directorClient = director.NewClient(director.Config{
		Endpoint:       r.cfg.Director.Endpoint,
		User:           r.cfg.Director.User,
		Password:       r.cfg.Director.Password,
		ClientID:       r.cfg.Director.ClientID,
		ClientSecret:   r.cfg.Director.ClientSecret,
		DirectorCACert: r.cfg.Director.DirectorCACert,
		UAACACert:      r.cfg.Director.UAACACert,
		UAAPublicKey:   r.cfg.Director.UAAPublicKey,
	}, r.logger)

	r.resurrectionMgr = resurrection.NewManager(r.logger)
	var alertTracker *resurrection.AlertTracker
	var resurrector *resurrection.Resurrector
	r.pluginHost = pluginhost.NewHost(r.logger)
	eventLogger := director.NewEventLogger(r.directorClient, r.logger)
	targets := []processor.PluginDispatcher{r.pluginHost, eventLogger}
	if rc := r.cfg.Resurrector; rc != nil {
		alertTracker = resurrection.NewAlertTracker(resurrection.AlertTrackerOptions{
			MinimumDownJobs:  *rc.MinimumDownJobs,
			PercentThreshold: *rc.PercentThreshold,
			TimeThreshold:    *rc.TimeThreshold,
		})
		resurrector = resurrection.NewResurrector(alertTracker, r.resurrectionMgr, r.directorClient, r.logger)
		targets = append(targets, resurrector)
	}
	r.eventProcessor = processor.NewEventProcessor(targets, r.logger)
	defer r.shutdown()

	agentTimeout := time.Duration(r.cfg.Intervals.AgentTimeout) * time.Second
	rogueAgentAlert := time.Duration(r.cfg.Intervals.RogueAgentAlert) * time.Second
	r.instanceManager = instance.NewManager(r.eventProcessor, r.logger, agentTimeout, rogueAgentAlert, alertTracker)
	go eventLogger.Run(ctx)
	if resurrector != nil {
		go resurrector.Run(ctx, r.eventProcessor.Process, r.instanceManager.InstanceKeys)
	}

	r.httpServer = server.New(r.cfg.HTTP.Host, r.cfg.HTTP.Port, r.instanceManager, r.logger)
	if err := r.httpServer.Start(); err != nil {
		return err
	}

	if err := r.pluginHost.StartPlugins(r.cfg.Plugins); err != nil {
		return fmt.Errorf("failed to start plugins: %w", err)
	}

	r.eventProcessor.EnablePruning(r.cfg.Intervals.PruneEvents)

	r.natsClient = newNATSClient(r.logger)
	natsCfg := hmNats.Config{
		Endpoint:              r.cfg.Mbus.Endpoint,
		ServerCAPath:          r.cfg.Mbus.ServerCAPath,
		ClientCertificatePath: r.cfg.Mbus.ClientCertificatePath,
		ClientPrivateKeyPath:  r.cfg.Mbus.ClientPrivateKeyPath,
		ConnectionWaitTimeout: r.cfg.Mbus.ConnectionWaitTimeout,
	}
	if err := r.natsClient.Connect(ctx, natsCfg); err != nil {
		return fmt.Errorf("failed to connect to NATS: %w", err)
	}

	if err := r.natsClient.Subscribe(func(kind, subject string, payload []byte) {
		r.instanceManager.ProcessEvent(kind, subject, payload)
	}); err != nil {
		return fmt.Errorf("failed to subscribe to NATS: %w", err)
	}

	r.directorMonitor = hmNats.NewDirectorMonitor(r.natsClient, r.eventProcessor, r.logger)
	if err := r.directorMonitor.Subscribe(); err != nil {
		return fmt.Errorf("failed to subscribe to director alerts: %w", err)
	}

	ready := make(chan struct{})
	go r.startDirectorTasks(ctx, ready)
	go r.startPeriodicTasks(ctx, pulseInterval, ready)

	<-ctx.Done()
	return nil
}

func (r *Runner) startDirectorTasks(ctx context.Context, ready chan<- struct{}) {
	pollDirector := time.NewTicker(time.Duration(r.cfg.Intervals.PollDirector) * time.Second)
	resurrectionConfig := time.NewTicker(time.Duration(r.cfg.Intervals.ResurrectionConfig) * time.Second)
	defer pollDirector.Stop()
	defer resurrectionConfig.Stop()

	r.pollDirector()
	r.fetchResurrectionConfig()
	close(ready)

	for {
		select {
		case <-ctx.Done():
			return
		case <-pollDirector.C:
			r.pollDirector()
		case <-resurrectionConfig.C:
			r.fetchResurrectionConfig()
		}
	}
}

func (r *Runner) startPeriodicTasks(ctx context.Context, pulseInterval time.Duration, ready <-chan struct{}) {
	logStats := time.NewTicker(time.Duration(r.cfg.Intervals.LogStats) * time.Second)
	analyzeAgents := time.NewTicker(time.Duration(r.cfg.Intervals.AnalyzeAgents) * time.Second)
	analyzeInstances := time.NewTicker(time.Duration(r.cfg.Intervals.AnalyzeInstances) * time.Second)
	// If this loop wedges the pulse stops, /healthz goes unhealthy and monit
	// restarts the monitor.
	pulse := time.NewTicker(pulseInterval)

	defer logStats.Stop()
	defer analyzeAgents.Stop()
	defer analyzeInstances.Stop()
	defer pulse.Stop()

	gracePeriod := time.Duration(r.cfg.Intervals.PollGracePeriod) * time.Second
	var graceTimer <-chan time.Time
	graceExpired := false

	for {
		select {
		case <-ctx.Done():
			return
		case <-ready:
			ready = nil
			graceTimer = time.After(gracePeriod)
		case <-graceTimer:
			graceExpired = true
		case <-logStats.C:
			r.logStats()
		case <-analyzeAgents.C:
			if graceExpired {
				r.instanceManager.AnalyzeAgents()
			}
		case <-analyzeInstances.C:
			if graceExpired {
				r.instanceManager.AnalyzeInstances()
			}
		case <-pulse.C:
			r.httpServer.Pulse()
		}
	}
}

func (r *Runner) pollDirector() {
	r.logger.Info("Fetching deployments from director...")
	if err := r.instanceManager.FetchDeployments(r.directorClient); err != nil {
		r.logger.Error("Failed to fetch deployments", "error", err)
		r.alertDirectorError(err)
	}
}

func (r *Runner) fetchResurrectionConfig() {
	configs, err := r.directorClient.ResurrectionConfig()
	if err != nil {
		r.logger.Error("Failed to fetch resurrection config", "error", err)
		r.alertDirectorError(err)
		return
	}
	r.resurrectionMgr.UpdateRules(configs)
}

func (r *Runner) alertDirectorError(err error) {
	if perr := r.eventProcessor.Process(events.NewAlertFromData(events.AlertData{
		Severity:  3,
		Title:     "Health monitor failed to connect to director",
		Summary:   err.Error(),
		Source:    "hm",
		CreatedAt: time.Now(),
	})); perr != nil {
		r.logger.Error("Failed to process director error alert", "error", perr)
	}
}

func (r *Runner) logStats() {
	r.logger.Info("Health Monitor stats",
		"deployments", r.instanceManager.DeploymentsCount(),
		"agents", r.instanceManager.AgentsCount(),
		"instances", r.instanceManager.InstancesCount(),
		"heartbeats_received", r.instanceManager.HeartbeatsReceived(),
		"alerts_processed", r.instanceManager.AlertsProcessed(),
		"events_tracked", r.eventProcessor.EventsCount(),
	)
}

func (r *Runner) shutdown() {
	r.logger.Info("Shutting down...")

	r.eventProcessor.StopPruning()

	if r.pluginHost != nil {
		r.pluginHost.Shutdown()
	}

	if r.httpServer != nil {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := r.httpServer.Stop(shutdownCtx); err != nil {
			r.logger.Error("HTTP server shutdown error", "error", err)
		}
	}

	if r.natsClient != nil {
		r.natsClient.Close()
	}

	r.logger.Info("Shutdown complete")
}
