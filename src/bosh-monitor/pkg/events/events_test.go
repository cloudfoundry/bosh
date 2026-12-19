package events_test

import (
	"encoding/json"
	"time"

	"github.com/cloudfoundry/bosh/src/bosh-monitor/pkg/events"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Alert", func() {
	Describe("NewAlert", func() {
		It("creates an alert from attributes", func() {
			attrs := map[string]interface{}{
				"id":         "alert-1",
				"severity":   2,
				"title":      "Test Alert",
				"summary":    "Something went wrong",
				"source":     "test-source",
				"deployment": "test-deployment",
				"created_at": 1234567890,
			}
			alert := events.NewAlert(attrs)
			Expect(alert.ID()).To(Equal("alert-1"))
			Expect(alert.Kind()).To(Equal("alert"))
			Expect(alert.Severity).To(Equal(2))
			Expect(alert.Title).To(Equal("Test Alert"))
			Expect(alert.Summary).To(Equal("Something went wrong"))
			Expect(alert.Source).To(Equal("test-source"))
			Expect(alert.Deployment).To(Equal("test-deployment"))
			Expect(alert.CreatedAt.Unix()).To(Equal(int64(1234567890)))
		})

		It("uses title as summary when summary is missing", func() {
			attrs := map[string]interface{}{
				"id":         "alert-1",
				"severity":   2,
				"title":      "Test Alert",
				"created_at": 1234567890,
			}
			alert := events.NewAlert(attrs)
			Expect(alert.Summary).To(Equal("Test Alert"))
		})
	})

	Describe("Validate", func() {
		It("returns no errors for valid alert", func() {
			alert := events.NewAlert(validAlertAttrs())
			Expect(alert.Validate()).To(BeEmpty())
		})

		It("returns error when id is missing", func() {
			attrs := validAlertAttrs()
			delete(attrs, "id")
			alert := events.NewAlert(attrs)
			Expect(alert.Validate()).To(ContainElement("id is missing"))
		})

		It("returns error when severity is missing", func() {
			attrs := validAlertAttrs()
			delete(attrs, "severity")
			alert := events.NewAlert(attrs)
			Expect(alert.Validate()).To(ContainElement("severity is missing"))
		})

		It("returns error when title is missing", func() {
			attrs := validAlertAttrs()
			delete(attrs, "title")
			alert := events.NewAlert(attrs)
			Expect(alert.Validate()).To(ContainElement("title is missing"))
		})

		It("returns error when created_at is missing", func() {
			attrs := validAlertAttrs()
			delete(attrs, "created_at")
			alert := events.NewAlert(attrs)
			Expect(alert.Validate()).To(ContainElement("timestamp is missing"))
		})

		It("reports Ruby's errors for a null id, a negative severity and a non-numeric created_at", func() {
			attrs := validAlertAttrs()
			attrs["id"] = nil
			attrs["severity"] = -3
			attrs["created_at"] = "foobar"
			Expect(events.NewAlert(attrs).Validate()).To(Equal([]string{
				"id is missing",
				"severity is invalid (non-negative integer expected)",
				"created_at is invalid UNIX timestamp",
			}))
		})

		It("returns error when severity is null", func() {
			attrs := validAlertAttrs()
			attrs["severity"] = nil
			Expect(events.NewAlert(attrs).Validate()).To(ConsistOf("severity is missing"))
		})

		It("returns error when severity is not an integer", func() {
			attrs := validAlertAttrs()
			attrs["severity"] = 2.5
			Expect(events.NewAlert(attrs).Validate()).To(ConsistOf("severity is invalid (non-negative integer expected)"))
		})

		It("returns error when title is null", func() {
			attrs := validAlertAttrs()
			attrs["title"] = nil
			Expect(events.NewAlert(attrs).Validate()).To(ConsistOf("title is missing"))
		})
	})

	Describe("null attributes", func() {
		It("generates an id when id is null", func() {
			attrs := validAlertAttrs()
			attrs["id"] = nil
			alert := events.NewAlert(attrs)
			events.EnsureID(alert)
			Expect(alert.ID()).NotTo(BeEmpty())
			Expect(alert.ID()).NotTo(Equal("<nil>"))
		})

		It("falls back to the title when summary is null", func() {
			attrs := validAlertAttrs()
			attrs["summary"] = nil
			Expect(events.NewAlert(attrs).Summary).To(Equal("Test Alert"))
		})

		It("leaves null string attributes empty", func() {
			alert := events.NewAlert(map[string]interface{}{
				"category": nil, "source": nil, "deployment": nil, "job": nil, "instance_id": nil,
			})
			Expect([]string{alert.Category, alert.Source, alert.Deployment, alert.Job, alert.InstanceID}).To(HaveEach(BeEmpty()))
		})
	})

	Describe("ToJSON", func() {
		It("returns valid JSON", func() {
			alert := events.NewAlert(validAlertAttrs())
			j, err := alert.ToJSON()
			Expect(err).NotTo(HaveOccurred())
			var parsed map[string]interface{}
			Expect(json.Unmarshal([]byte(j), &parsed)).To(Succeed())
			Expect(parsed["kind"]).To(Equal("alert"))
			Expect(parsed["severity"]).To(BeEquivalentTo(2))
			Expect(parsed["title"]).To(Equal("Test Alert"))
		})
	})

	Describe("String", func() {
		It("formats the time as Ruby's Time#to_s does", func() {
			attrs := validAlertAttrs()
			attrs["created_at"] = 1766052000
			Expect(events.NewAlert(attrs).String()).To(Equal("Alert @ 2025-12-18 10:00:00 UTC, severity 2: Something went wrong"))
		})
	})

	Describe("Metrics", func() {
		It("returns nil for alerts", func() {
			alert := events.NewAlert(validAlertAttrs())
			Expect(alert.Metrics()).To(BeNil())
		})
	})
})

var _ = Describe("Heartbeat", func() {
	Describe("NewHeartbeat", func() {
		It("creates a heartbeat from attributes", func() {
			hb := events.NewHeartbeat(validHeartbeatAttrs())
			Expect(hb.ID()).To(Equal("hb-1"))
			Expect(hb.Kind()).To(Equal("heartbeat"))
			Expect(hb.Deployment).To(Equal("test-deployment"))
			Expect(hb.AgentID).To(Equal("agent-1"))
			Expect(hb.Job).To(Equal("test-job"))
			Expect(hb.Index).To(Equal("0"))
			Expect(hb.InstanceID).To(Equal("instance-1"))
			Expect(hb.JobState).To(Equal("running"))
		})
	})

	Describe("Validate", func() {
		It("returns no errors for valid heartbeat", func() {
			hb := events.NewHeartbeat(validHeartbeatAttrs())
			Expect(hb.Validate()).To(BeEmpty())
		})

		It("returns error when id is missing", func() {
			attrs := validHeartbeatAttrs()
			delete(attrs, "id")
			hb := events.NewHeartbeat(attrs)
			Expect(hb.Validate()).To(ContainElement("id is missing"))
		})

		It("returns error when timestamp is missing", func() {
			attrs := validHeartbeatAttrs()
			delete(attrs, "timestamp")
			hb := events.NewHeartbeat(attrs)
			Expect(hb.Validate()).To(ContainElement("timestamp is missing"))
		})

		It("returns error when timestamp is not numeric", func() {
			attrs := validHeartbeatAttrs()
			attrs["timestamp"] = "foobar"
			Expect(events.NewHeartbeat(attrs).Validate()).To(ConsistOf("timestamp is invalid"))
		})
	})

	Describe("null attributes", func() {
		It("leaves null string attributes empty", func() {
			hb := events.NewHeartbeat(map[string]interface{}{
				"id": nil, "deployment": nil, "agent_id": nil, "job": nil, "index": nil, "instance_id": nil, "job_state": nil,
			})
			Expect([]string{hb.HeartbeatID, hb.Deployment, hb.AgentID, hb.Job, hb.Index, hb.InstanceID, hb.JobState}).To(HaveEach(BeEmpty()))
		})

		It("renders a numeric index as a string", func() {
			attrs := validHeartbeatAttrs()
			attrs["index"] = float64(3)
			Expect(events.NewHeartbeat(attrs).Index).To(Equal("3"))
		})
	})

	Describe("Metrics", func() {
		It("populates metrics from vitals", func() {
			hb := events.NewHeartbeat(validHeartbeatAttrs())
			metrics := hb.Metrics()
			Expect(len(metrics)).To(BeNumerically(">", 0))

			metricNames := make(map[string]bool)
			for _, m := range metrics {
				metricNames[m.Name] = true
			}

			Expect(metricNames).To(HaveKey("system.load.1m"))
			Expect(metricNames).To(HaveKey("system.cpu.user"))
			Expect(metricNames).To(HaveKey("system.cpu.sys"))
			Expect(metricNames).To(HaveKey("system.cpu.wait"))
			Expect(metricNames).To(HaveKey("system.mem.percent"))
			Expect(metricNames).To(HaveKey("system.mem.kb"))
			Expect(metricNames).To(HaveKey("system.swap.percent"))
			Expect(metricNames).To(HaveKey("system.swap.kb"))
			Expect(metricNames).To(HaveKey("system.disk.system.percent"))
			Expect(metricNames).To(HaveKey("system.disk.system.inode_percent"))
			Expect(metricNames).To(HaveKey("system.disk.ephemeral.percent"))
			Expect(metricNames).To(HaveKey("system.disk.ephemeral.inode_percent"))
			Expect(metricNames).To(HaveKey("system.disk.persistent.percent"))
			Expect(metricNames).To(HaveKey("system.disk.persistent.inode_percent"))
			Expect(metricNames).To(HaveKey("system.healthy"))
		})

		It("sets system.healthy to 1 when running", func() {
			hb := events.NewHeartbeat(validHeartbeatAttrs())
			for _, m := range hb.Metrics() {
				if m.Name == "system.healthy" {
					Expect(m.Value).To(Equal("1"))
				}
			}
		})

		It("sets system.healthy to 0 when not running", func() {
			attrs := validHeartbeatAttrs()
			attrs["job_state"] = "failing"
			hb := events.NewHeartbeat(attrs)
			for _, m := range hb.Metrics() {
				if m.Name == "system.healthy" {
					Expect(m.Value).To(Equal("0"))
				}
			}
		})

		It("includes an empty index tag for a heartbeat without an index", func() {
			attrs := validHeartbeatAttrs()
			delete(attrs, "index")
			for _, m := range events.NewHeartbeat(attrs).Metrics() {
				Expect(m.Tags).To(HaveKeyWithValue("index", ""))
			}
		})

		It("includes tags with job, index, and id", func() {
			hb := events.NewHeartbeat(validHeartbeatAttrs())
			for _, m := range hb.Metrics() {
				Expect(m.Tags["job"]).To(Equal("test-job"))
				Expect(m.Tags["index"]).To(Equal("0"))
				Expect(m.Tags["id"]).To(Equal("instance-1"))
			}
		})
	})

	Describe("ToJSON", func() {
		It("returns valid JSON", func() {
			hb := events.NewHeartbeat(validHeartbeatAttrs())
			j, err := hb.ToJSON()
			Expect(err).NotTo(HaveOccurred())
			var parsed map[string]interface{}
			Expect(json.Unmarshal([]byte(j), &parsed)).To(Succeed())
			Expect(parsed["kind"]).To(Equal("heartbeat"))
			Expect(parsed["deployment"]).To(Equal("test-deployment"))
			Expect(parsed["agent_id"]).To(Equal("agent-1"))
		})
	})
})

func validAlertAttrs() map[string]interface{} {
	return map[string]interface{}{
		"id":         "alert-1",
		"severity":   2,
		"title":      "Test Alert",
		"summary":    "Something went wrong",
		"source":     "test-source",
		"deployment": "test-deployment",
		"created_at": time.Now().Unix(),
	}
}

func validHeartbeatAttrs() map[string]interface{} {
	return map[string]interface{}{
		"id":          "hb-1",
		"timestamp":   time.Now().Unix(),
		"deployment":  "test-deployment",
		"agent_id":    "agent-1",
		"job":         "test-job",
		"index":       "0",
		"instance_id": "instance-1",
		"job_state":   "running",
		"teams":       []interface{}{"team-1"},
		"vitals": map[string]interface{}{
			"load": []interface{}{0.1, 0.2, 0.3},
			"cpu":  map[string]interface{}{"user": "10", "sys": "5", "wait": "1"},
			"mem":  map[string]interface{}{"percent": "50", "kb": "1024000"},
			"swap": map[string]interface{}{"percent": "10", "kb": "512000"},
			"disk": map[string]interface{}{
				"system":     map[string]interface{}{"percent": "30", "inode_percent": "5"},
				"ephemeral":  map[string]interface{}{"percent": "40", "inode_percent": "6"},
				"persistent": map[string]interface{}{"percent": "50", "inode_percent": "7"},
			},
		},
	}
}
