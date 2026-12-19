package director_test

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"time"

	"github.com/cloudfoundry/bosh/src/bosh-monitor/pkg/director"
	"github.com/cloudfoundry/bosh/src/bosh-monitor/pkg/events"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("EventLogger", func() {
	var (
		server  *httptest.Server
		posted  chan string
		eventLg *director.EventLogger
		cancel  context.CancelFunc
	)

	BeforeEach(func() {
		posted = make(chan string, 10)
		server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/events" {
				var body map[string]interface{}
				Expect(json.NewDecoder(r.Body).Decode(&body)).To(Succeed())
				posted <- body["object_name"].(string)
			}
		}))
		client := director.NewClient(director.Config{Endpoint: server.URL, User: "admin", Password: "admin"}, slog.New(slog.DiscardHandler))
		eventLg = director.NewEventLogger(client, slog.New(slog.DiscardHandler))
		var ctx context.Context
		ctx, cancel = context.WithCancel(context.Background())
		go eventLg.Run(ctx)
	})

	AfterEach(func() {
		cancel()
		server.Close()
	})

	It("records each alert as a director event", func() {
		eventLg.Dispatch("alert", events.NewAlertFromData(events.AlertData{ID: "alert-1", Severity: 2, Title: "t", CreatedAt: time.Now()}))
		Eventually(posted).Should(Receive(Equal("alert-1")))
	})

	It("ignores heartbeats", func() {
		eventLg.Dispatch("heartbeat", &events.Heartbeat{HeartbeatID: "hb-1"})
		eventLg.Dispatch("alert", events.NewAlertFromData(events.AlertData{ID: "alert-2", Severity: 2, Title: "t", CreatedAt: time.Now()}))
		Eventually(posted).Should(Receive(Equal("alert-2")))
		Consistently(posted, 100*time.Millisecond).ShouldNot(Receive())
	})
})
