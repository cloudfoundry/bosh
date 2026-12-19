package resurrection

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/cloudfoundry/bosh/src/bosh-monitor/pkg/director"
	"github.com/cloudfoundry/bosh/src/bosh-monitor/pkg/events"
)

type Resurrector struct {
	tracker  *AlertTracker
	rules    *Manager
	director *director.Client
	logger   *slog.Logger
	alerts   chan *events.Alert
}

func NewResurrector(tracker *AlertTracker, rules *Manager, director *director.Client, logger *slog.Logger) *Resurrector {
	return &Resurrector{
		tracker:  tracker,
		rules:    rules,
		director: director,
		logger:   logger,
		alerts:   make(chan *events.Alert, 100),
	}
}

// Dispatch is called with the instance manager's lock held, so it must not
// block on the worker, which reads the manager through instanceKeys.
func (r *Resurrector) Dispatch(_ string, event events.Event) {
	alert, ok := event.(*events.Alert)
	if !ok || alert.Category != events.CategoryDeploymentHealth {
		return
	}
	select {
	case r.alerts <- alert:
	default:
		r.logger.Warn("(Resurrector) queue is full, dropping alert", "alert", alert.String())
	}
}

func (r *Resurrector) Run(ctx context.Context, emit func(events.Event) error, instanceKeys func(deployment string) []JobInstanceKey) {
	for {
		select {
		case <-ctx.Done():
			return
		case alert := <-r.alerts:
			r.process(alert, emit, instanceKeys)
		}
	}
}

func (r *Resurrector) process(alert *events.Alert, emit func(events.Event) error, instanceKeys func(string) []JobInstanceKey) {
	deployment := alert.Deployment
	if deployment == "" || len(alert.JobsToInstanceIDs) == 0 {
		r.logger.Warn("(Resurrector) event did not have deployment and jobs_to_instance_ids", "alert", alert.String())
		return
	}

	if alert.Severity == 2 {
		r.tracker.RecordAlert(deployment, alert.JobsToInstanceIDs, alert.CreatedAt.Unix())
	}

	keys := instanceKeys(deployment)
	state := r.tracker.State(deployment, len(keys), r.tracker.UnhealthyCount(keys))

	switch {
	case state.Meltdown():
		r.alert(emit, deployment, 1, "We are in meltdown",
			fmt.Sprintf("Skipping resurrection for instances: %s; %s", prettyInstances(alert.JobsToInstanceIDs), state.Summary()))
	case state.Managed():
		enabled := map[string][]string{}
		disabled := map[string][]string{}
		for job, ids := range alert.JobsToInstanceIDs {
			if r.rules.ResurrectionEnabled(deployment, job) {
				enabled[job] = ids
			} else {
				disabled[job] = ids
			}
		}

		if len(enabled) > 0 {
			queued, err := r.director.ScanAndFixQueued(deployment)
			if err != nil {
				r.logger.Error("(Resurrector) cannot list director tasks", "deployment", deployment, "error", err)
				return
			}
			if queued {
				r.logger.Info("(Resurrector) CCK is already queued", "deployment", deployment)
				return
			}
			r.alert(emit, deployment, 4, "Scan unresponsive VMs",
				fmt.Sprintf("Notifying Director to scan instances: %s; %s", prettyInstances(enabled), state.Summary()))
			if err := r.director.ScanAndFix(deployment, enabled); err != nil {
				r.logger.Error("(Resurrector) scan and fix failed", "error", err)
			}
		}

		if len(disabled) > 0 {
			r.alert(emit, deployment, 1, "Resurrection is disabled by resurrection config",
				fmt.Sprintf("Skipping resurrection for instances: %s; %s because of resurrection config", prettyInstances(disabled), state.Summary()))
		}
	default:
		r.logger.Info("(Resurrector) state is normal", "deployment", deployment)
	}
}

func (r *Resurrector) alert(emit func(events.Event) error, deployment string, severity int, title, summary string) {
	if err := emit(events.NewAlertFromData(events.AlertData{
		Severity:   severity,
		Title:      title,
		Summary:    summary,
		Source:     "HM plugin resurrector",
		Deployment: deployment,
		CreatedAt:  time.Now(),
	})); err != nil {
		r.logger.Error("(Resurrector) failed to process alert", "error", err)
	}
}

func prettyInstances(jobsToInstanceIDs map[string][]string) string {
	var instances []string
	for _, job := range slices.Sorted(maps.Keys(jobsToInstanceIDs)) {
		for _, id := range jobsToInstanceIDs[job] {
			instances = append(instances, job+"/"+id)
		}
	}
	return strings.Join(instances, ", ")
}
