package resurrection

import (
	"fmt"
	"testing"
	"time"
)

// ---------------------------------------------------------------------------
// deploymentState.state() / summary()
// ---------------------------------------------------------------------------

func TestDeploymentStateNormal(t *testing.T) {
	// Ruby: "when the number of unresponsive agents is 0" → reports as "normal"
	ds := &DeploymentState{
		deployment:     "mycloud",
		agentCount:     10,
		unhealthyCount: 0,
		countThreshold: 5,
		pctThreshold:   0.2,
	}
	if ds.state() != "normal" {
		t.Errorf("expected 'normal', got %q", ds.state())
	}
	if ds.Meltdown() {
		t.Error("meltdown() should be false for 0 unhealthy")
	}
	if ds.Managed() {
		t.Error("managed() should be false for 0 unhealthy")
	}
}

func TestDeploymentStateManagedBelowCountThreshold(t *testing.T) {
	// Ruby: minimum_down_jobs=2, percent_threshold=0.0, alerts=1 → "managed"
	// (unhealthy count 1 < minimum_down_jobs 2)
	ds := &DeploymentState{
		deployment:     "deployment",
		agentCount:     10,
		unhealthyCount: 1,
		countThreshold: 2,
		pctThreshold:   0.0,
	}
	if ds.state() != "managed" {
		t.Errorf("expected 'managed', got %q", ds.state())
	}
	if !ds.Managed() {
		t.Error("managed() should be true")
	}
}

func TestDeploymentStateManagedAtCountBelowPercent(t *testing.T) {
	// Ruby: minimum_down_jobs=2, percent_threshold=0.21, alerts=2 → "managed"
	// (count threshold met but 20% < 21%)
	ds := &DeploymentState{
		deployment:     "deployment",
		agentCount:     10,
		unhealthyCount: 2,
		countThreshold: 2,
		pctThreshold:   0.21,
	}
	if ds.state() != "managed" {
		t.Errorf("expected 'managed', got %q", ds.state())
	}
}

func TestDeploymentStateMeltdown(t *testing.T) {
	// Ruby: minimum_down_jobs=2, percent_threshold=0.20, alerts=2 → "meltdown"
	// (count=2 ≥ 2, 20% ≥ 20%)
	ds := &DeploymentState{
		deployment:     "deployment",
		agentCount:     10,
		unhealthyCount: 2,
		countThreshold: 2,
		pctThreshold:   0.20,
	}
	if ds.state() != "meltdown" {
		t.Errorf("expected 'meltdown', got %q", ds.state())
	}
	if !ds.Meltdown() {
		t.Error("meltdown() should be true")
	}
}

func TestDeploymentStateSummary(t *testing.T) {
	ds := &DeploymentState{
		deployment:     "deployment",
		agentCount:     10,
		unhealthyCount: 2,
		countThreshold: 2,
		pctThreshold:   0.20,
	}
	want := "deployment: 'deployment'; 2 of 10 agents are unhealthy (20.0%)"
	if got := ds.Summary(); got != want {
		t.Errorf("summary mismatch\n  got:  %q\n  want: %q", got, want)
	}
}

func TestDeploymentStateSummaryZero(t *testing.T) {
	ds := &DeploymentState{
		deployment:     "deployment",
		agentCount:     10,
		unhealthyCount: 0,
		countThreshold: 5,
		pctThreshold:   0.2,
	}
	want := "deployment: 'deployment'; 0 of 10 agents are unhealthy (0.0%)"
	if got := ds.Summary(); got != want {
		t.Errorf("summary mismatch\n  got:  %q\n  want: %q", got, want)
	}
}

func TestDeploymentStateUnhealthyPercentZeroAgents(t *testing.T) {
	ds := &DeploymentState{agentCount: 0, unhealthyCount: 0}
	if p := ds.unhealthyPercent(); p != 0.0 {
		t.Errorf("unhealthyPercent with 0 agents should be 0.0, got %v", p)
	}
}

func TestNewAlertTrackerHonoursZeroOptions(t *testing.T) {
	at := NewAlertTracker(AlertTrackerOptions{})
	if at.minimumDownJobs != 0 || at.percentThreshold != 0 || at.timeThreshold != 0 {
		t.Errorf("expected zero options to be kept, got %d %v %d", at.minimumDownJobs, at.percentThreshold, at.timeThreshold)
	}
}

func TestAlertTrackerUnhealthyCountExcludesStale(t *testing.T) {
	at := NewAlertTracker(AlertTrackerOptions{TimeThreshold: 600})
	now := time.Now()
	keys := []JobInstanceKey{
		{Deployment: "dep", Job: "job", ID: "id-0"},
		{Deployment: "dep", Job: "job", ID: "id-1"},
		{Deployment: "dep", Job: "job", ID: "id-2"},
	}
	at.Record(keys[0], now.Add(-610*time.Second).Unix())
	at.Record(keys[1], now.Add(-600*time.Second).Unix())
	at.Record(keys[2], now.Add(-60*time.Second).Unix())

	if c := at.UnhealthyCount(keys); c != 2 {
		t.Errorf("expected the -600s and -60s entries to count, got %d", c)
	}
}

func TestAlertTrackerUnhealthyCountPrunesStaleEntries(t *testing.T) {
	at := NewAlertTracker(AlertTrackerOptions{TimeThreshold: 600})
	now := time.Now()
	at.Record(JobInstanceKey{Deployment: "dep", Job: "job", ID: "stale"}, now.Add(-610*time.Second).Unix())
	at.Record(JobInstanceKey{Deployment: "other", Job: "job", ID: "stale"}, now.Add(-610*time.Second).Unix())
	at.Record(JobInstanceKey{Deployment: "dep", Job: "job", ID: "fresh"}, now.Unix())

	at.UnhealthyCount(nil)

	if len(at.unhealthyAgents) != 1 {
		t.Errorf("expected only the fresh entry to remain, got %v", at.unhealthyAgents)
	}
}

func TestAlertTrackerUnhealthyCountIsolatesDeployments(t *testing.T) {
	at := NewAlertTracker(AlertTrackerOptions{TimeThreshold: 600})
	now := time.Now()
	for i := 0; i < 5; i++ {
		at.Record(JobInstanceKey{Deployment: "dep-a", Job: "worker", ID: fmt.Sprintf("id-%d", i)}, now.Unix())
	}
	depB := []JobInstanceKey{
		{Deployment: "dep-b", Job: "worker", ID: "id-0"},
		{Deployment: "dep-b", Job: "worker", ID: "id-1"},
	}
	at.Record(depB[0], now.Unix())
	at.Record(depB[1], now.Unix())

	if c := at.UnhealthyCount(depB); c != 2 {
		t.Errorf("deployment-B should report 2 unhealthy, got %d", c)
	}
}

// ---------------------------------------------------------------------------
// JobInstanceKey — map equality (Ruby: "hashes properly")
// ---------------------------------------------------------------------------

func TestJobInstanceKeyMapEquality(t *testing.T) {
	// Ruby: two keys constructed with same arguments should resolve to the same map entry
	key1 := JobInstanceKey{Deployment: "deployment", Job: "job", ID: "uuid0"}
	key2 := JobInstanceKey{Deployment: "deployment", Job: "job", ID: "uuid0"}
	m := map[JobInstanceKey]string{key1: "foo"}
	if m[key2] != "foo" {
		t.Errorf("expected map lookup with equal key to return 'foo', got %q", m[key2])
	}
}

func TestJobInstanceKeyMapInequality(t *testing.T) {
	key1 := JobInstanceKey{Deployment: "dep", Job: "job", ID: "uuid0"}
	key2 := JobInstanceKey{Deployment: "dep", Job: "job", ID: "uuid1"}
	m := map[JobInstanceKey]string{key1: "foo"}
	if _, ok := m[key2]; ok {
		t.Error("keys with different IDs should not match")
	}
}

func TestAlertTrackerUnhealthyCountForKeys(t *testing.T) {
	at := NewAlertTracker(AlertTrackerOptions{TimeThreshold: 600})
	now := time.Now()
	fresh := JobInstanceKey{Deployment: "dep", Job: "job", ID: "fresh"}
	stale := JobInstanceKey{Deployment: "dep", Job: "job", ID: "stale"}
	at.Record(fresh, now.Unix())
	at.Record(stale, now.Add(-610*time.Second).Unix())
	at.Record(JobInstanceKey{Deployment: "dep", Job: "job", ID: "gone"}, now.Unix())

	keys := []JobInstanceKey{fresh, stale, {Deployment: "dep", Job: "job", ID: "healthy"}}
	if c := at.UnhealthyCount(keys); c != 1 {
		t.Errorf("expected 1 fresh unhealthy key among those given, got %d", c)
	}
}
