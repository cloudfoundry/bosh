package resurrection_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync"
	"time"

	"github.com/cloudfoundry/bosh/src/bosh-monitor/pkg/director"
	"github.com/cloudfoundry/bosh/src/bosh-monitor/pkg/events"
	"github.com/cloudfoundry/bosh/src/bosh-monitor/pkg/resurrection"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Resurrector", func() {
	var (
		server      *httptest.Server
		mu          sync.Mutex
		tasksStatus int
		tasksBody   string
		putStatus   int
		tasksCalls  int
		scanBodies  []string
		emitted     []*events.Alert
		logs        *bytes.Buffer
		tracker     *resurrection.AlertTracker
		rules       *resurrection.Manager
		resurrector *resurrection.Resurrector
		agentCount  int
		cancel      context.CancelFunc
		done        chan struct{}
	)

	deploymentHealthAlert := func(severity int) *events.Alert {
		return events.NewAlertFromData(events.AlertData{
			Severity:          severity,
			Category:          events.CategoryDeploymentHealth,
			Title:             "d has instances with timed out agents",
			CreatedAt:         time.Now(),
			Deployment:        "d",
			JobsToInstanceIDs: map[string][]string{"j1": {"i1", "i2"}, "j2": {"i3", "i4"}},
		})
	}

	emittedAlerts := func() []*events.Alert {
		mu.Lock()
		defer mu.Unlock()
		return append([]*events.Alert(nil), emitted...)
	}

	scanRequests := func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), scanBodies...)
	}

	tasksRequests := func() int {
		mu.Lock()
		defer mu.Unlock()
		return tasksCalls
	}

	stop := func() {
		cancel()
		<-done
	}

	BeforeEach(func() {
		tasksStatus = 200
		tasksBody = `[{"state": "processing", "description": "create deployment"}]`
		putStatus = 302
		tasksCalls = 0
		scanBodies = nil
		emitted = nil
		logs = &bytes.Buffer{}
		agentCount = 10
		tracker = resurrection.NewAlertTracker(resurrection.AlertTrackerOptions{MinimumDownJobs: 5, PercentThreshold: 0.2, TimeThreshold: 600})
		rules = resurrection.NewManager(slog.New(slog.NewTextHandler(io.Discard, nil)))

		server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			defer mu.Unlock()
			switch r.URL.Path {
			case "/info":
				json.NewEncoder(w).Encode(map[string]interface{}{"user_authentication": map[string]interface{}{"type": "basic"}})
			case "/tasks":
				tasksCalls++
				w.WriteHeader(tasksStatus)
				w.Write([]byte(tasksBody))
			case "/deployments/d/scan_and_fix":
				body, _ := io.ReadAll(r.Body)
				scanBodies = append(scanBodies, string(body))
				w.WriteHeader(putStatus)
			}
		}))
	})

	JustBeforeEach(func() {
		logger := slog.New(slog.NewTextHandler(logs, nil))
		client := director.NewClient(director.Config{Endpoint: server.URL, User: "user", Password: "password"}, logger)
		resurrector = resurrection.NewResurrector(tracker, rules, client, logger)

		emit := func(e events.Event) error {
			mu.Lock()
			defer mu.Unlock()
			emitted = append(emitted, e.(*events.Alert))
			return nil
		}
		instanceKeys := func(deployment string) []resurrection.JobInstanceKey {
			var keys []resurrection.JobInstanceKey
			for i := 0; i < agentCount; i++ {
				keys = append(keys, resurrection.JobInstanceKey{Deployment: deployment, Job: fmt.Sprintf("j%d", i/2+1), ID: fmt.Sprintf("i%d", i+1)})
			}
			return keys
		}

		var ctx context.Context
		ctx, cancel = context.WithCancel(context.Background())
		done = make(chan struct{})
		go func() {
			defer close(done)
			resurrector.Run(ctx, emit, instanceKeys)
		}()
	})

	AfterEach(func() {
		stop()
		server.Close()
	})

	Context("when the deployment is managed", func() {
		It("notifies the director to scan and fix every instance", func() {
			resurrector.Dispatch("alert", deploymentHealthAlert(2))

			Eventually(scanRequests).Should(ConsistOf(`{"jobs":{"j1":["i1","i2"],"j2":["i3","i4"]}}`))
			Expect(emittedAlerts()).To(HaveLen(1))
			alert := emittedAlerts()[0]
			Expect(alert.Severity).To(Equal(4))
			Expect(alert.Title).To(Equal("Scan unresponsive VMs"))
			Expect(alert.Summary).To(Equal("Notifying Director to scan instances: j1/i1, j1/i2, j2/i3, j2/i4; deployment: 'd'; 4 of 10 agents are unhealthy (40.0%)"))
			Expect(alert.Source).To(Equal("HM plugin resurrector"))
			Expect(alert.Deployment).To(Equal("d"))
		})

		Context("when resurrection is disabled for every instance group", func() {
			BeforeEach(func() {
				rules.UpdateRules([]director.ResurrectionConfig{{Content: "rules:\n  - enabled: false\n"}})
			})

			It("skips the scan and reports why", func() {
				resurrector.Dispatch("alert", deploymentHealthAlert(2))

				Eventually(emittedAlerts).Should(HaveLen(1))
				alert := emittedAlerts()[0]
				Expect(alert.Severity).To(Equal(1))
				Expect(alert.Title).To(Equal("Resurrection is disabled by resurrection config"))
				Expect(alert.Summary).To(Equal("Skipping resurrection for instances: j1/i1, j1/i2, j2/i3, j2/i4; deployment: 'd'; 4 of 10 agents are unhealthy (40.0%) because of resurrection config"))
				Expect(alert.Source).To(Equal("HM plugin resurrector"))
				Expect(tasksRequests()).To(Equal(0))
				Expect(scanRequests()).To(BeEmpty())
			})
		})

		Context("when resurrection is disabled for some instance groups", func() {
			BeforeEach(func() {
				rules.UpdateRules([]director.ResurrectionConfig{{Content: "rules:\n  - enabled: false\n    include:\n      instance_groups: [j1]\n"}})
			})

			It("scans the enabled instances and reports the disabled ones", func() {
				resurrector.Dispatch("alert", deploymentHealthAlert(2))

				Eventually(emittedAlerts).Should(HaveLen(2))
				Expect(scanRequests()).To(ConsistOf(`{"jobs":{"j2":["i3","i4"]}}`))
				Expect(emittedAlerts()[0].Title).To(Equal("Scan unresponsive VMs"))
				Expect(emittedAlerts()[0].Summary).To(Equal("Notifying Director to scan instances: j2/i3, j2/i4; deployment: 'd'; 4 of 10 agents are unhealthy (40.0%)"))
				Expect(emittedAlerts()[1].Title).To(Equal("Resurrection is disabled by resurrection config"))
				Expect(emittedAlerts()[1].Summary).To(Equal("Skipping resurrection for instances: j1/i1, j1/i2; deployment: 'd'; 4 of 10 agents are unhealthy (40.0%) because of resurrection config"))
			})
		})

		Context("when a scan and fix task is already queued", func() {
			BeforeEach(func() {
				tasksBody = `[{"state": "queued", "description": "scan and fix"}]`
			})

			It("does not queue another", func() {
				resurrector.Dispatch("alert", deploymentHealthAlert(2))

				Eventually(tasksRequests).Should(Equal(1))
				stop()
				Expect(scanRequests()).To(BeEmpty())
				Expect(emittedAlerts()).To(BeEmpty())
				Expect(logs.String()).To(ContainSubstring("CCK is already queued"))
			})
		})

		Context("when the director cannot list its tasks", func() {
			BeforeEach(func() {
				tasksStatus = 500
				tasksBody = `{}`
			})

			It("does not queue a scan", func() {
				resurrector.Dispatch("alert", deploymentHealthAlert(2))

				Eventually(tasksRequests).Should(Equal(1))
				stop()
				Expect(scanRequests()).To(BeEmpty())
			})
		})

		Context("when the director rejects the scan", func() {
			BeforeEach(func() {
				putStatus = 500
			})

			It("logs the failure", func() {
				resurrector.Dispatch("alert", deploymentHealthAlert(2))

				Eventually(scanRequests).Should(HaveLen(1))
				stop()
				Expect(logs.String()).To(ContainSubstring("cannot scan and fix deployment 'd'"))
			})
		})
	})

	Context("when the deployment is melting down", func() {
		BeforeEach(func() {
			agentCount = 4
			tracker = resurrection.NewAlertTracker(resurrection.AlertTrackerOptions{MinimumDownJobs: 1, PercentThreshold: 0.2, TimeThreshold: 600})
		})

		It("skips the scan and reports the meltdown", func() {
			resurrector.Dispatch("alert", deploymentHealthAlert(2))

			Eventually(emittedAlerts).Should(HaveLen(1))
			alert := emittedAlerts()[0]
			Expect(alert.Severity).To(Equal(1))
			Expect(alert.Title).To(Equal("We are in meltdown"))
			Expect(alert.Summary).To(Equal("Skipping resurrection for instances: j1/i1, j1/i2, j2/i3, j2/i4; deployment: 'd'; 4 of 4 agents are unhealthy (100.0%)"))
			Expect(alert.Source).To(Equal("HM plugin resurrector"))
			Expect(tasksRequests()).To(Equal(0))
		})
	})

	Context("when the alert is not critical", func() {
		It("does not record the instances as unhealthy", func() {
			resurrector.Dispatch("alert", deploymentHealthAlert(1))
			resurrector.Dispatch("alert", deploymentHealthAlert(2))

			Eventually(scanRequests).Should(HaveLen(1))
			stop()
			Expect(logs.String()).To(ContainSubstring("state is normal"))
			Expect(emittedAlerts()).To(HaveLen(1))
		})
	})

	It("ignores alerts of other categories", func() {
		alert := deploymentHealthAlert(2)
		alert.Category = events.CategoryVMHealth
		resurrector.Dispatch("alert", alert)

		stop()
		Expect(tasksRequests()).To(Equal(0))
		Expect(emittedAlerts()).To(BeEmpty())
	})

	It("ignores deployment_health alerts without instances", func() {
		alert := deploymentHealthAlert(2)
		alert.JobsToInstanceIDs = nil
		resurrector.Dispatch("alert", alert)
		resurrector.Dispatch("alert", deploymentHealthAlert(2))

		Eventually(scanRequests).Should(HaveLen(1))
		stop()
		Expect(logs.String()).To(ContainSubstring("did not have deployment and jobs_to_instance_ids"))
		Expect(emittedAlerts()).To(HaveLen(1))
	})
})
