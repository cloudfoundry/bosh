package events

import (
	"encoding/json"
	"fmt"
	"math"
	"time"
)

const (
	CategoryVMHealth         = "vm_health"
	CategoryDeploymentHealth = "deployment_health"
)

type Alert struct {
	AlertID         string
	Severity        int
	severityPresent bool
	severityValid   bool
	Category        string
	Title           string
	Summary         string
	Source          string
	Deployment      string
	Job             string
	InstanceID      string
	CreatedAt       time.Time

	createdAtInvalid bool

	JobsToInstanceIDs map[string][]string
}

type AlertData struct {
	ID                string
	Severity          int
	Category          string
	Title             string
	Summary           string
	Source            string
	Deployment        string
	Job               string
	InstanceID        string
	CreatedAt         time.Time
	JobsToInstanceIDs map[string][]string
}

func NewAlertFromData(d AlertData) *Alert {
	summary := d.Summary
	if summary == "" {
		summary = d.Title
	}
	return &Alert{
		AlertID:           d.ID,
		Severity:          d.Severity,
		severityPresent:   true,
		severityValid:     true,
		Category:          d.Category,
		Title:             d.Title,
		Summary:           summary,
		Source:            d.Source,
		Deployment:        d.Deployment,
		Job:               d.Job,
		InstanceID:        d.InstanceID,
		CreatedAt:         d.CreatedAt,
		JobsToInstanceIDs: d.JobsToInstanceIDs,
	}
}

func NewAlert(attributes map[string]interface{}) *Alert {
	a := &Alert{}

	a.AlertID, _ = attributes["id"].(string)
	if v := attributes["severity"]; v != nil {
		a.severityPresent = true
		switch sv := v.(type) {
		case int:
			a.Severity = sv
			a.severityValid = true
		case int64:
			a.Severity = int(sv)
			a.severityValid = true
		case float64:
			a.Severity = int(sv)
			a.severityValid = sv == math.Trunc(sv)
		}
	}
	a.Category, _ = attributes["category"].(string)
	a.Title, _ = attributes["title"].(string)
	if summary, ok := attributes["summary"].(string); ok {
		a.Summary = summary
	} else {
		a.Summary = a.Title
	}
	a.Source, _ = attributes["source"].(string)
	a.Deployment, _ = attributes["deployment"].(string)
	a.Job, _ = attributes["job"].(string)
	a.InstanceID, _ = attributes["instance_id"].(string)
	switch cv := attributes["created_at"].(type) {
	case nil:
	case int:
		a.CreatedAt = time.Unix(int64(cv), 0)
	case int64:
		a.CreatedAt = time.Unix(cv, 0)
	case float64:
		a.CreatedAt = time.Unix(int64(cv), 0)
	case time.Time:
		a.CreatedAt = cv
	default:
		a.createdAtInvalid = true
	}

	return a
}

func (a *Alert) ID() string   { return a.AlertID }
func (a *Alert) Kind() string { return "alert" }

func (a *Alert) Validate() []string {
	var errs []string
	if a.AlertID == "" {
		errs = append(errs, "id is missing")
	}
	if !a.severityPresent {
		errs = append(errs, "severity is missing")
	} else if !a.severityValid || a.Severity < 0 {
		// A non-numeric severity is invalid rather than treated as 0.
		errs = append(errs, "severity is invalid (non-negative integer expected)")
	}
	if a.Title == "" {
		errs = append(errs, "title is missing")
	}
	if a.createdAtInvalid {
		errs = append(errs, "created_at is invalid UNIX timestamp")
	} else if a.CreatedAt.IsZero() {
		errs = append(errs, "timestamp is missing")
	}
	return errs
}

func (a *Alert) Valid() bool {
	return len(a.Validate()) == 0
}

func (a *Alert) ToJSON() (string, error) {
	data, err := json.Marshal(NewEventData(a))
	if err != nil {
		return "", err
	}
	return string(data), nil
}

func (a *Alert) Metrics() []Metric {
	return nil
}

func (a *Alert) String() string {
	return fmt.Sprintf("Alert @ %s, severity %d: %s", a.CreatedAt.UTC().Format(rubyTimeFormat), a.Severity, a.Summary)
}
