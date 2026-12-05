package resurrection

import (
	"fmt"
	"sync"
	"time"
)

type AlertTrackerOptions struct {
	MinimumDownJobs  int     `json:"minimum_down_jobs"`
	PercentThreshold float64 `json:"percent_threshold"`
	TimeThreshold    int     `json:"time_threshold"`
}

type JobInstanceKey struct {
	Deployment string
	Job        string
	ID         string
}

// AlertTracker tracks which agent instances have been unhealthy and when.
type AlertTracker struct {
	mu               sync.Mutex
	unhealthyAgents  map[JobInstanceKey]time.Time
	minimumDownJobs  int
	percentThreshold float64
	timeThreshold    int
}

func NewAlertTracker(opts AlertTrackerOptions) *AlertTracker {
	minDown := 5
	if opts.MinimumDownJobs > 0 {
		minDown = opts.MinimumDownJobs
	}
	pctThresh := 0.2
	if opts.PercentThreshold > 0 {
		pctThresh = opts.PercentThreshold
	}
	timeThresh := 600
	if opts.TimeThreshold > 0 {
		timeThresh = opts.TimeThreshold
	}
	return &AlertTracker{
		unhealthyAgents:  make(map[JobInstanceKey]time.Time),
		minimumDownJobs:  minDown,
		percentThreshold: pctThresh,
		timeThreshold:    timeThresh,
	}
}

func (at *AlertTracker) Record(key JobInstanceKey, createdAt int64) {
	at.mu.Lock()
	defer at.mu.Unlock()
	at.unhealthyAgents[key] = time.Unix(createdAt, 0)
}

func (at *AlertTracker) RecordAlert(deployment string, jobsToInstanceIDs map[string][]string, createdAt int64) {
	for job, ids := range jobsToInstanceIDs {
		for _, id := range ids {
			at.Record(JobInstanceKey{Deployment: deployment, Job: job, ID: id}, createdAt)
		}
	}
}

func (at *AlertTracker) cutoff() time.Time {
	return time.Now().Add(-time.Duration(at.timeThreshold) * time.Second)
}

// UnhealthyCountForDeployment returns the number of agents in the given
// deployment whose alert timestamp falls within the time threshold. It
// intentionally scopes to one deployment so that unhealthy agents in an
// unrelated deployment cannot inflate another deployment's meltdown percentage.
func (at *AlertTracker) UnhealthyCountForDeployment(deployment string) int {
	at.mu.Lock()
	defer at.mu.Unlock()
	cutoff := at.cutoff()
	count := 0
	for key, t := range at.unhealthyAgents {
		if key.Deployment == deployment && t.After(cutoff) {
			count++
		}
	}
	return count
}

func (at *AlertTracker) UnhealthyCount(keys []JobInstanceKey) int {
	at.mu.Lock()
	defer at.mu.Unlock()
	cutoff := at.cutoff()
	count := 0
	for _, key := range keys {
		if t, ok := at.unhealthyAgents[key]; ok && t.After(cutoff) {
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
