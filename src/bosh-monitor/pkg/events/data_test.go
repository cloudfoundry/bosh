package events_test

import (
	"encoding/json"

	"github.com/cloudfoundry/bosh/src/bosh-monitor/pkg/events"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("NewEventData", func() {
	It("carries an alert's job, instance and affected instances", func() {
		attrs := validAlertAttrs()
		attrs["job"] = "web"
		attrs["instance_id"] = "inst-1"
		alert := events.NewAlert(attrs)
		alert.JobsToInstanceIDs = map[string][]string{"web": {"inst-1"}}

		data := events.NewEventData(alert)

		Expect(data.Kind).To(Equal("alert"))
		Expect(data.Severity).To(Equal(2))
		Expect(data.Job).To(Equal("web"))
		Expect(data.InstanceID).To(Equal("inst-1"))
		Expect(data.JobsToInstanceIDs).To(Equal(map[string][]string{"web": {"inst-1"}}))
	})

	It("carries a heartbeat's metrics", func() {
		hb := events.NewHeartbeat(validHeartbeatAttrs())

		data := events.NewEventData(hb)

		Expect(data.Kind).To(Equal("heartbeat"))
		Expect(data.Index).To(Equal("0"))
		Expect(data.Teams).To(Equal([]string{"team-1"}))
		Expect(data.Metrics).To(Equal(hb.Metrics()))
	})
})

var _ = Describe("EventData JSON", func() {
	keysOf := func(data *events.EventData) map[string]interface{} {
		raw, err := json.Marshal(data)
		Expect(err).NotTo(HaveOccurred())
		var parsed map[string]interface{}
		Expect(json.Unmarshal(raw, &parsed)).To(Succeed())
		return parsed
	}

	It("always emits the keys of Ruby's serialized alert", func() {
		parsed := keysOf(&events.EventData{Kind: "alert", ID: "a1", Title: "t", CreatedAt: 1})

		Expect(parsed).To(HaveLen(9))
		Expect(parsed).To(HaveKeyWithValue("severity", BeEquivalentTo(0)))
		Expect(parsed).To(HaveKeyWithValue("category", ""))
		Expect(parsed).To(HaveKeyWithValue("summary", ""))
		Expect(parsed).To(HaveKeyWithValue("source", ""))
		Expect(parsed).To(HaveKeyWithValue("deployment", ""))
		Expect(parsed).To(HaveKeyWithValue("created_at", BeEquivalentTo(1)))
	})

	It("adds an alert's job, instance and affected instances when set", func() {
		parsed := keysOf(&events.EventData{Kind: "alert", Job: "web", InstanceID: "i1", JobsToInstanceIDs: map[string][]string{"web": {"i1"}}})

		Expect(parsed).To(HaveKeyWithValue("job", "web"))
		Expect(parsed).To(HaveKeyWithValue("instance_id", "i1"))
		Expect(parsed).To(HaveKey("jobs_to_instance_ids"))
	})

	It("always emits the keys of Ruby's serialized heartbeat", func() {
		parsed := keysOf(&events.EventData{Kind: "heartbeat", ID: "h1", Timestamp: 1})

		Expect(parsed).To(HaveLen(12))
		Expect(parsed).To(HaveKeyWithValue("index", ""))
		Expect(parsed).To(HaveKeyWithValue("job", ""))
		Expect(parsed).To(HaveKeyWithValue("instance_id", ""))
		Expect(parsed).To(HaveKeyWithValue("teams", BeEmpty()))
		Expect(parsed).To(HaveKeyWithValue("metrics", BeEmpty()))
		Expect(parsed).NotTo(HaveKey("severity"))
	})

	It("emits number_of_processes only when the heartbeat had it", func() {
		zero := 0

		Expect(keysOf(&events.EventData{Kind: "heartbeat", NumberOfProcesses: &zero})).To(HaveKeyWithValue("number_of_processes", BeEquivalentTo(0)))
		Expect(keysOf(&events.EventData{Kind: "heartbeat"})).NotTo(HaveKey("number_of_processes"))
	})
})

var _ = Describe("EventData text", func() {
	It("renders an alert as Ruby's Alert#to_plain_text", func() {
		data := &events.EventData{Kind: "alert", Severity: 2, Source: "src", Title: "Down", Summary: "it is down", CreatedAt: 1766052000}

		Expect(data.PlainText()).To(Equal("src\nDown\nSeverity: 2\nSummary: it is down\nTime: 2025-12-18 10:00:00 UTC\n"))
		Expect(data.ShortDescription()).To(Equal("Severity 2: src Down"))
	})

	It("falls back to Unknown Alert for an untitled alert", func() {
		data := &events.EventData{Kind: "alert", CreatedAt: 1766052000}

		Expect(data.PlainText()).To(Equal("Unknown Alert\nSeverity: 0\nTime: 2025-12-18 10:00:00 UTC\n"))
	})

	It("renders a heartbeat as Ruby's Heartbeat#short_description", func() {
		data := &events.EventData{Kind: "heartbeat", Job: "web", InstanceID: "i1", AgentID: "a1", Index: "0", Timestamp: 1766052000}

		Expect(data.ShortDescription()).To(Equal("Heartbeat from web/i1 (agent_id=a1 index=0) @ 2025-12-18 10:00:00 UTC"))
		Expect(data.PlainText()).To(Equal(data.ShortDescription()))
	})

	It("leaves the index out of a heartbeat without one", func() {
		data := &events.EventData{Kind: "heartbeat", Job: "web", InstanceID: "i1", AgentID: "a1", Timestamp: 1766052000}

		Expect(data.ShortDescription()).To(Equal("Heartbeat from web/i1 (agent_id=a1) @ 2025-12-18 10:00:00 UTC"))
	})
})
