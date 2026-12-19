package events

import (
	"encoding/json"
	"fmt"
	"time"
)

type Heartbeat struct {
	HeartbeatID       string
	Timestamp         time.Time
	Deployment        string
	AgentID           string
	Job               string
	Index             string
	InstanceID        string
	JobState          string
	Teams             []string
	Vitals            map[string]interface{}
	HBMetrics         []Metric
	NumberOfProcesses *int
	timestampInvalid  bool
}

func NewHeartbeat(attributes map[string]interface{}) *Heartbeat {
	h := &Heartbeat{}

	if v, ok := attributes["number_of_processes"]; ok {
		switch np := v.(type) {
		case int:
			h.NumberOfProcesses = &np
		case int64:
			n := int(np)
			h.NumberOfProcesses = &n
		case float64:
			n := int(np)
			h.NumberOfProcesses = &n
		}
	}

	h.HeartbeatID, _ = attributes["id"].(string)
	switch tv := attributes["timestamp"].(type) {
	case nil:
	case int:
		h.Timestamp = time.Unix(int64(tv), 0)
	case int64:
		h.Timestamp = time.Unix(tv, 0)
	case float64:
		h.Timestamp = time.Unix(int64(tv), 0)
	case time.Time:
		h.Timestamp = tv
	default:
		h.timestampInvalid = true
	}
	h.Deployment, _ = attributes["deployment"].(string)
	h.AgentID, _ = attributes["agent_id"].(string)
	h.Job, _ = attributes["job"].(string)
	if v := attributes["index"]; v != nil {
		h.Index = fmt.Sprintf("%v", v)
	}
	h.InstanceID, _ = attributes["instance_id"].(string)
	h.JobState, _ = attributes["job_state"].(string)
	if v, ok := attributes["teams"]; ok {
		if teams, ok := v.([]interface{}); ok {
			for _, t := range teams {
				if team, ok := t.(string); ok {
					h.Teams = append(h.Teams, team)
				}
			}
		} else if teams, ok := v.([]string); ok {
			h.Teams = teams
		}
	}
	if v, ok := attributes["vitals"]; ok {
		if vitals, ok := v.(map[string]interface{}); ok {
			h.Vitals = vitals
		}
	}
	if h.Vitals == nil {
		h.Vitals = map[string]interface{}{}
	}

	h.populateMetrics()
	return h
}

func (h *Heartbeat) ID() string   { return h.HeartbeatID }
func (h *Heartbeat) Kind() string { return "heartbeat" }

func (h *Heartbeat) Validate() []string {
	var errs []string
	if h.HeartbeatID == "" {
		errs = append(errs, "id is missing")
	}
	if h.timestampInvalid {
		errs = append(errs, "timestamp is invalid")
	} else if h.Timestamp.IsZero() {
		errs = append(errs, "timestamp is missing")
	}
	return errs
}

func (h *Heartbeat) Valid() bool {
	return len(h.Validate()) == 0
}

func (h *Heartbeat) ToJSON() (string, error) {
	data, err := json.Marshal(NewEventData(h))
	if err != nil {
		return "", err
	}
	return string(data), nil
}

func (h *Heartbeat) Metrics() []Metric {
	return h.HBMetrics
}

func (h *Heartbeat) String() string {
	return NewEventData(h).ShortDescription()
}

func (h *Heartbeat) addMetric(name string, value interface{}) {
	if value == nil {
		return
	}
	tags := map[string]string{"index": h.Index}
	if h.Job != "" {
		tags["job"] = h.Job
	}
	if h.InstanceID != "" {
		tags["id"] = h.InstanceID
	}
	h.HBMetrics = append(h.HBMetrics, Metric{
		Name:      name,
		Value:     fmt.Sprintf("%v", value),
		Timestamp: h.Timestamp.Unix(),
		Tags:      tags,
	})
}

func (h *Heartbeat) populateMetrics() {
	load := getSlice(h.Vitals, "load")
	if len(load) > 0 {
		h.addMetric("system.load.1m", load[0])
	}

	cpu := getMap(h.Vitals, "cpu")
	h.addMetric("system.cpu.user", cpu["user"])
	h.addMetric("system.cpu.sys", cpu["sys"])
	h.addMetric("system.cpu.wait", cpu["wait"])

	mem := getMap(h.Vitals, "mem")
	h.addMetric("system.mem.percent", mem["percent"])
	h.addMetric("system.mem.kb", mem["kb"])

	swap := getMap(h.Vitals, "swap")
	h.addMetric("system.swap.percent", swap["percent"])
	h.addMetric("system.swap.kb", swap["kb"])

	disk := getMap(h.Vitals, "disk")
	systemDisk := getMap(disk, "system")
	h.addMetric("system.disk.system.percent", systemDisk["percent"])
	h.addMetric("system.disk.system.inode_percent", systemDisk["inode_percent"])

	ephemeralDisk := getMap(disk, "ephemeral")
	h.addMetric("system.disk.ephemeral.percent", ephemeralDisk["percent"])
	h.addMetric("system.disk.ephemeral.inode_percent", ephemeralDisk["inode_percent"])

	persistentDisk := getMap(disk, "persistent")
	h.addMetric("system.disk.persistent.percent", persistentDisk["percent"])
	h.addMetric("system.disk.persistent.inode_percent", persistentDisk["inode_percent"])

	healthy := 0
	if h.JobState == "running" {
		healthy = 1
	}
	h.addMetric("system.healthy", healthy)
}

func getMap(m map[string]interface{}, key string) map[string]interface{} {
	if v, ok := m[key]; ok {
		if vm, ok := v.(map[string]interface{}); ok {
			return vm
		}
	}
	return map[string]interface{}{}
}

func getSlice(m map[string]interface{}, key string) []interface{} {
	if v, ok := m[key]; ok {
		if vs, ok := v.([]interface{}); ok {
			return vs
		}
	}
	return nil
}
