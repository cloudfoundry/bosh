package events

import (
	"encoding/json"
	"fmt"
	"time"
)

const rubyTimeFormat = "2006-01-02 15:04:05 UTC"

type EventData struct {
	Kind       string                 `json:"kind"`
	ID         string                 `json:"id"`
	Severity   int                    `json:"severity,omitempty"`
	Category   string                 `json:"category,omitempty"`
	Title      string                 `json:"title,omitempty"`
	Summary    string                 `json:"summary,omitempty"`
	Source     string                 `json:"source,omitempty"`
	Deployment string                 `json:"deployment,omitempty"`
	CreatedAt  int64                  `json:"created_at,omitempty"`
	Timestamp  int64                  `json:"timestamp,omitempty"`
	AgentID    string                 `json:"agent_id,omitempty"`
	Job        string                 `json:"job,omitempty"`
	Index      string                 `json:"index,omitempty"`
	InstanceID string                 `json:"instance_id,omitempty"`
	JobState   string                 `json:"job_state,omitempty"`
	Vitals     map[string]interface{} `json:"vitals,omitempty"`
	Metrics    []Metric               `json:"metrics,omitempty"`
	Teams      []string               `json:"teams,omitempty"`
	// NumberOfProcesses is a pointer so that nil (absent from wire) is
	// distinguishable from an explicit 0 (agent reporting zero processes).
	NumberOfProcesses *int `json:"number_of_processes,omitempty"`

	JobsToInstanceIDs map[string][]string `json:"jobs_to_instance_ids,omitempty"`
}

func NewEventData(event Event) *EventData {
	ed := &EventData{
		Kind: event.Kind(),
		ID:   event.ID(),
	}

	switch e := event.(type) {
	case *Alert:
		ed.Severity = e.Severity
		ed.Category = e.Category
		ed.Title = e.Title
		ed.Summary = e.Summary
		ed.Source = e.Source
		ed.Deployment = e.Deployment
		ed.Job = e.Job
		ed.InstanceID = e.InstanceID
		ed.CreatedAt = e.CreatedAt.Unix()
		ed.JobsToInstanceIDs = e.JobsToInstanceIDs
	case *Heartbeat:
		ed.Timestamp = e.Timestamp.Unix()
		ed.Deployment = e.Deployment
		ed.AgentID = e.AgentID
		ed.Job = e.Job
		ed.Index = e.Index
		ed.InstanceID = e.InstanceID
		ed.JobState = e.JobState
		ed.Vitals = e.Vitals
		ed.Teams = e.Teams
		ed.Metrics = e.HBMetrics
		ed.NumberOfProcesses = e.NumberOfProcesses
	}

	return ed
}

// MarshalJSON emits the keys Ruby's Alert#to_hash and Heartbeat#to_hash
// always emit, even when empty, plus the alert fields Ruby leaves out.
func (d EventData) MarshalJSON() ([]byte, error) {
	m := map[string]interface{}{"kind": d.Kind, "id": d.ID, "deployment": d.Deployment}
	switch d.Kind {
	case "alert":
		m["severity"] = d.Severity
		m["category"] = d.Category
		m["title"] = d.Title
		m["summary"] = d.Summary
		m["source"] = d.Source
		m["created_at"] = d.CreatedAt
		if d.Job != "" {
			m["job"] = d.Job
		}
		if d.InstanceID != "" {
			m["instance_id"] = d.InstanceID
		}
		if d.JobsToInstanceIDs != nil {
			m["jobs_to_instance_ids"] = d.JobsToInstanceIDs
		}
	case "heartbeat":
		m["timestamp"] = d.Timestamp
		m["agent_id"] = d.AgentID
		m["job"] = d.Job
		m["index"] = d.Index
		m["instance_id"] = d.InstanceID
		m["job_state"] = d.JobState
		m["vitals"] = d.Vitals
		m["teams"] = d.Teams
		if d.Teams == nil {
			m["teams"] = []string{}
		}
		m["metrics"] = d.Metrics
		if d.Metrics == nil {
			m["metrics"] = []Metric{}
		}
		if d.NumberOfProcesses != nil {
			m["number_of_processes"] = *d.NumberOfProcesses
		}
	}
	return json.Marshal(m)
}

func (d *EventData) ShortDescription() string {
	if d.Kind == "alert" {
		return fmt.Sprintf("Severity %d: %s %s", d.Severity, d.Source, d.Title)
	}
	desc := fmt.Sprintf("Heartbeat from %s/%s (agent_id=%s", d.Job, d.InstanceID, d.AgentID)
	if d.Index != "" {
		desc += " index=" + d.Index
	}
	return desc + ") @ " + time.Unix(d.Timestamp, 0).UTC().Format(rubyTimeFormat)
}

func (d *EventData) PlainText() string {
	if d.Kind != "alert" {
		return d.ShortDescription()
	}
	result := ""
	if d.Source != "" {
		result += d.Source + "\n"
	}
	if d.Title != "" {
		result += d.Title + "\n"
	} else {
		result += "Unknown Alert\n"
	}
	result += fmt.Sprintf("Severity: %d\n", d.Severity)
	if d.Summary != "" {
		result += "Summary: " + d.Summary + "\n"
	}
	return result + "Time: " + time.Unix(d.CreatedAt, 0).UTC().Format(rubyTimeFormat) + "\n"
}
