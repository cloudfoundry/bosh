package resurrection

import (
	"fmt"
	"sync"
	"time"
)

type AlertTrackerOptions struct {
	MinimumDownJobs  int
	PercentThreshold float64
	TimeThreshold    int
}

type JobInstanceKey struct {
	Deployment string
	Job        string
	ID         string
}

type AlertTracker struct {
	mu               sync.Mutex
	unhealthyAgents  map[JobInstanceKey]int64
	minimumDownJobs  int
	percentThreshold float64
	timeThreshold    int
}

func NewAlertTracker(opts AlertTrackerOptions) *AlertTracker {
	return &AlertTracker{
		unhealthyAgents:  make(map[JobInstanceKey]int64),
		minimumDownJobs:  opts.MinimumDownJobs,
		percentThreshold: opts.PercentThreshold,
		timeThreshold:    opts.TimeThreshold,
	}
}

func (at *AlertTracker) Record(key JobInstanceKey, createdAt int64) {
	at.mu.Lock()
	defer at.mu.Unlock()
	at.unhealthyAgents[key] = createdAt
}

func (at *AlertTracker) RecordAlert(deployment string, jobsToInstanceIDs map[string][]string, createdAt int64) {
	for job, ids := range jobsToInstanceIDs {
		for _, id := range ids {
			at.Record(JobInstanceKey{Deployment: deployment, Job: job, ID: id}, createdAt)
		}
	}
}

func (at *AlertTracker) UnhealthyCount(keys []JobInstanceKey) int {
	at.mu.Lock()
	defer at.mu.Unlock()
	cutoff := time.Now().Unix() - int64(at.timeThreshold)
	for key, createdAt := range at.unhealthyAgents {
		if createdAt < cutoff {
			delete(at.unhealthyAgents, key)
		}
	}
	count := 0
	for _, key := range keys {
		if _, ok := at.unhealthyAgents[key]; ok {
			count++
		}
	}
	return count
}

func (at *AlertTracker) State(deployment string, agentCount, unhealthyCount int) *DeploymentState {
	return &DeploymentState{
		deployment:     deployment,
		agentCount:     agentCount,
		unhealthyCount: unhealthyCount,
		countThreshold: at.minimumDownJobs,
		pctThreshold:   at.percentThreshold,
	}
}

type DeploymentState struct {
	deployment     string
	agentCount     int
	unhealthyCount int
	countThreshold int
	pctThreshold   float64
}

func (ds *DeploymentState) state() string {
	if ds.unhealthyCount > 0 {
		if ds.unhealthyCount >= ds.countThreshold && ds.unhealthyPercent() >= ds.pctThreshold {
			return "meltdown"
		}
		return "managed"
	}
	return "normal"
}

func (ds *DeploymentState) Meltdown() bool { return ds.state() == "meltdown" }
func (ds *DeploymentState) Managed() bool  { return ds.state() == "managed" }

func (ds *DeploymentState) unhealthyPercent() float64 {
	if ds.agentCount == 0 {
		return 0
	}
	return float64(ds.unhealthyCount) / float64(ds.agentCount)
}

func (ds *DeploymentState) Summary() string {
	return fmt.Sprintf("deployment: '%s'; %d of %d agents are unhealthy (%.1f%%)",
		ds.deployment, ds.unhealthyCount, ds.agentCount, ds.unhealthyPercent()*100)
}
