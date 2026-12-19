package instance_test

import (
	"fmt"
	"log/slog"
	"os"
	"time"

	"github.com/cloudfoundry/bosh/src/bosh-monitor/pkg/director"
	"github.com/cloudfoundry/bosh/src/bosh-monitor/pkg/events"
	"github.com/cloudfoundry/bosh/src/bosh-monitor/pkg/instance"
	"github.com/cloudfoundry/bosh/src/bosh-monitor/pkg/resurrection"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Agent", func() {
	Describe("Name", func() {
		It("returns a formatted name with deployment info", func() {
			agent := instance.NewAgent("agent-1", "dep-1", 60*time.Second, 120*time.Second)
			agent.Job = "web"
			agent.InstanceID = "inst-1"
			agent.CID = "cid-1"
			name := agent.Name()
			Expect(name).To(ContainSubstring("dep-1"))
			Expect(name).To(ContainSubstring("web"))
			Expect(name).To(ContainSubstring("agent-1"))
		})

		It("returns basic name without deployment", func() {
			agent := instance.NewAgent("agent-1", "", 60*time.Second, 120*time.Second)
			name := agent.Name()
			Expect(name).To(ContainSubstring("agent-1"))
		})
	})

	Describe("TimedOut", func() {
		It("returns false when recently updated", func() {
			agent := instance.NewAgent("agent-1", "", 60*time.Second, 120*time.Second)
			Expect(agent.TimedOut()).To(BeFalse())
		})
	})

	Describe("Rogue", func() {
		It("returns false for managed agents", func() {
			agent := instance.NewAgent("agent-1", "dep-1", 60*time.Second, 120*time.Second)
			Expect(agent.Rogue()).To(BeFalse())
		})

		It("returns false for unmanaged agents within rogue alert threshold", func() {
			agent := instance.NewAgent("agent-1", "", 60*time.Second, 10*time.Second)
			Expect(agent.Rogue()).To(BeFalse())
		})
	})
})

var _ = Describe("Instance", func() {
	Describe("NewInstance", func() {
		It("creates instance from data", func() {
			data := director.Instance{
				ID:        "inst-1",
				AgentID:   "agent-1",
				Job:       "web",
				Index:     "0",
				CID:       "cid-1",
				ExpectsVM: true,
			}
			inst := instance.NewInstance(data)
			Expect(inst.InstanceID).To(Equal("inst-1"))
			Expect(inst.AgentID).To(Equal("agent-1"))
			Expect(inst.Job).To(Equal("web"))
			Expect(inst.Index).To(Equal("0"))
			Expect(inst.CID).To(Equal("cid-1"))
			Expect(inst.ExpectsVM).To(BeTrue())
		})
	})

	Describe("HasVM", func() {
		It("returns true when CID is set", func() {
			inst := instance.NewInstance(director.Instance{ID: "1", CID: "cid-1"})
			Expect(inst.HasVM()).To(BeTrue())
		})

		It("returns false when CID is empty", func() {
			inst := instance.NewInstance(director.Instance{ID: "1"})
			Expect(inst.HasVM()).To(BeFalse())
		})
	})

	Describe("Name", func() {
		It("returns formatted name", func() {
			inst := instance.NewInstance(director.Instance{
				ID: "inst-1", AgentID: "agent-1", Job: "web", Index: "0", CID: "cid-1",
			})
			inst.Deployment = "dep-1"
			Expect(inst.Name()).To(ContainSubstring("dep-1"))
			Expect(inst.Name()).To(ContainSubstring("web"))
		})
	})
})

var _ = Describe("Deployment", func() {
	Describe("NewDeployment", func() {
		It("creates deployment from data", func() {
			data := director.Deployment{
				Name:  "dep-1",
				Teams: []string{"team-1", "team-2"},
			}
			dep := instance.NewDeployment(data, 60*time.Second, 120*time.Second)
			Expect(dep.Name()).To(Equal("dep-1"))
			Expect(dep.Teams).To(ConsistOf("team-1", "team-2"))
		})
	})

	Describe("AddInstance", func() {
		It("adds an instance to the deployment", func() {
			dep := instance.NewDeployment(director.Deployment{Name: "dep-1"}, 60*time.Second, 120*time.Second)
			inst := instance.NewInstance(director.Instance{ID: "inst-1", Job: "web"})
			Expect(dep.AddInstance(inst)).To(BeTrue())
			Expect(dep.Instances()).To(ConsistOf(inst))
			Expect(inst.Deployment).To(Equal("dep-1"))
		})

		It("returns false for nil instance", func() {
			dep := instance.NewDeployment(director.Deployment{Name: "dep-1"}, 60*time.Second, 120*time.Second)
			Expect(dep.AddInstance(nil)).To(BeFalse())
		})
	})

	Describe("UpsertAgent", func() {
		It("creates agent for instance with agent_id", func() {
			dep := instance.NewDeployment(director.Deployment{Name: "dep-1"}, 60*time.Second, 120*time.Second)
			inst := instance.NewInstance(director.Instance{
				ID: "inst-1", AgentID: "agent-1", Job: "web", CID: "cid-1",
			})
			dep.AddInstance(inst)
			Expect(dep.UpsertAgent(inst)).To(BeTrue())
			Expect(dep.GetAgent("agent-1")).NotTo(BeNil())
		})

		It("returns false for instance without agent_id", func() {
			dep := instance.NewDeployment(director.Deployment{Name: "dep-1"}, 60*time.Second, 120*time.Second)
			inst := instance.NewInstance(director.Instance{ID: "inst-1", Job: "web"})
			dep.AddInstance(inst)
			Expect(dep.UpsertAgent(inst)).To(BeFalse())
		})
	})
})

var _ = Describe("Manager", func() {
	var (
		manager   *instance.Manager
		processor *fakeProcessor
		logger    *slog.Logger
	)

	BeforeEach(func() {
		processor = &fakeProcessor{}
		logger = slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelError}))
		manager = instance.NewManager(processor, logger, 60*time.Second, 120*time.Second, nil)
	})

	Describe("SyncDeployments", func() {
		It("adds new deployments", func() {
			manager.SyncDeployments([]director.Deployment{
				{Name: "dep-1"},
				{Name: "dep-2"},
			})
			Expect(manager.DeploymentsCount()).To(Equal(2))
		})

		It("removes stale deployments", func() {
			manager.SyncDeployments([]director.Deployment{
				{Name: "dep-1"},
				{Name: "dep-2"},
			})
			manager.SyncDeployments([]director.Deployment{
				{Name: "dep-1"},
			})
			Expect(manager.DeploymentsCount()).To(Equal(1))
		})

		It("drops the agents and instances of a removed deployment", func() {
			manager.SyncDeployments([]director.Deployment{{Name: "dep-1"}, {Name: "dep-2"}})
			manager.SyncDeploymentState(director.Deployment{Name: "dep-1"}, []director.Instance{{ID: "inst-1", AgentID: "agent-1"}})
			manager.SyncDeploymentState(director.Deployment{Name: "dep-2"}, []director.Instance{{ID: "inst-2", AgentID: "agent-2"}})
			Expect(manager.AgentsCount()).To(Equal(2))

			manager.SyncDeployments([]director.Deployment{{Name: "dep-1"}})
			Expect(manager.AgentsCount()).To(Equal(1))
			Expect(manager.InstancesCount()).To(Equal(1))
		})
	})

	Describe("SyncDeploymentState", func() {
		BeforeEach(func() {
			manager.SyncDeployments([]director.Deployment{{Name: "dep-1"}})
		})

		It("drops the agent of an instance the director stops reporting and re-adds it when reported again", func() {
			inst1 := director.Instance{ID: "inst-1", AgentID: "agent-1"}
			inst2 := director.Instance{ID: "inst-2", AgentID: "agent-2"}
			manager.SyncDeploymentState(director.Deployment{Name: "dep-1"}, []director.Instance{inst1, inst2})
			Expect(manager.AgentsCount()).To(Equal(2))

			manager.SyncDeploymentState(director.Deployment{Name: "dep-1"}, []director.Instance{inst2})
			Expect(manager.AgentsCount()).To(Equal(1))
			Expect(manager.InstancesCount()).To(Equal(1))

			manager.SyncDeploymentState(director.Deployment{Name: "dep-1"}, []director.Instance{inst1, inst2})
			Expect(manager.AgentsCount()).To(Equal(2))
			Expect(manager.InstancesCount()).To(Equal(2))
		})

		It("replaces the agent of an instance whose agent id changes", func() {
			manager.SyncDeploymentState(director.Deployment{Name: "dep-1"}, []director.Instance{{ID: "inst-1", AgentID: "agent-1"}})
			manager.SyncDeploymentState(director.Deployment{Name: "dep-1"}, []director.Instance{{ID: "inst-1", AgentID: "agent-9"}})

			Expect(manager.AgentsCount()).To(Equal(1))
			Expect(instance.DeploymentAgent(manager, "dep-1", "agent-1")).To(BeNil())
			Expect(instance.DeploymentAgent(manager, "dep-1", "agent-9").InstanceID).To(Equal("inst-1"))
		})
	})

	Describe("ProcessEvent", func() {
		BeforeEach(func() {
			manager.SyncDeployments([]director.Deployment{{Name: "dep-1"}})
			manager.SyncDeploymentState(
				director.Deployment{Name: "dep-1"},
				[]director.Instance{
					{ID: "inst-1", AgentID: "agent-1", Job: "web", CID: "cid-1", ExpectsVM: true},
				},
			)
		})

		It("processes heartbeat events", func() {
			manager.ProcessEvent("heartbeat", "hm.agent.heartbeat.agent-1", []byte(`{
				"job": "web",
				"job_state": "running",
				"vitals": {}
			}`))
			Expect(manager.HeartbeatsReceived()).To(Equal(1))
		})

		It("counts an instance whose heartbeat has a null job_state as unknown", func() {
			manager.ProcessEvent("heartbeat", "hm.agent.heartbeat.agent-1", []byte(`{"job_state": null}`))
			Expect(manager.UnknownInstances()).To(HaveKeyWithValue("dep-1", 1))
		})

		It("processes alert events", func() {
			manager.ProcessEvent("alert", "hm.agent.alert.agent-1", []byte(`{
				"id": "alert-1",
				"severity": 2,
				"title": "Test",
				"created_at": 1234567890
			}`))
			Expect(manager.AlertsProcessed()).To(Equal(1))
		})
	})

	Describe("UnresponsiveAgents", func() {
		It("returns counts per deployment", func() {
			manager.SyncDeployments([]director.Deployment{{Name: "dep-1"}})
			result := manager.UnresponsiveAgents()
			Expect(result).To(HaveKey("dep-1"))
		})
	})

	Describe("AnalyzeAgents", func() {
		It("analyzes agents and returns count", func() {
			manager.SyncDeployments([]director.Deployment{{Name: "dep-1"}})
			manager.SyncDeploymentState(
				director.Deployment{Name: "dep-1"},
				[]director.Instance{
					{ID: "inst-1", AgentID: "agent-1", Job: "web", CID: "cid-1", ExpectsVM: true},
				},
			)
			count := manager.AnalyzeAgents()
			Expect(count).To(BeNumerically(">=", 0))
		})

		It("reports every timed-out agent in one deployment_health alert", func() {
			manager.SyncDeployments([]director.Deployment{{Name: "dep-1"}})
			manager.SyncDeploymentState(
				director.Deployment{Name: "dep-1"},
				[]director.Instance{
					{ID: "inst-1", AgentID: "agent-1", Job: "web", CID: "cid-1", ExpectsVM: true},
					{ID: "inst-2", AgentID: "agent-2", Job: "worker", CID: "cid-2", ExpectsVM: true},
				},
			)
			for _, id := range []string{"agent-1", "agent-2"} {
				instance.DeploymentAgent(manager, "dep-1", id).UpdatedAt = time.Now().Add(-61 * time.Second)
			}

			manager.AnalyzeAgents()

			candidates := processor.alertsWithCategory(events.CategoryDeploymentHealth)
			Expect(candidates).To(HaveLen(1))
			Expect(candidates[0].JobsToInstanceIDs).To(Equal(map[string][]string{"web": {"inst-1"}, "worker": {"inst-2"}}))
		})

		It("skips a locked deployment", func() {
			manager.SyncDeployments([]director.Deployment{{Name: "dep-1"}})
			manager.SyncDeploymentState(director.Deployment{Name: "dep-1", Locked: true}, []director.Instance{{ID: "inst-1", AgentID: "agent-1"}})
			instance.DeploymentAgent(manager, "dep-1", "agent-1").UpdatedAt = time.Now().Add(-61 * time.Second)

			Expect(manager.AnalyzeAgents()).To(Equal(0))
			Expect(processor.processedCount).To(Equal(0))
		})

		Context("with an agent that is not part of any deployment", func() {
			BeforeEach(func() {
				manager.ProcessEvent("alert", "hm.agent.alert.rogue-1", []byte(`{"id": "a", "severity": 2, "title": "t", "created_at": 1}`))
				processor.events = nil
			})

			It("alerts once it has been unmanaged past the rogue threshold", func() {
				instance.UnmanagedAgent(manager, "rogue-1").DiscoveredAt = time.Now().Add(-121 * time.Second)

				Expect(manager.AnalyzeAgents()).To(Equal(1))
				Expect(processor.events).To(HaveLen(1))
				Expect(processor.events[0].(*events.Alert).Title).To(Equal("rogue-1 is not a part of any deployment"))
			})

			It("forgets it without alerting once it is both rogue and timed out", func() {
				agent := instance.UnmanagedAgent(manager, "rogue-1")
				agent.DiscoveredAt = time.Now().Add(-121 * time.Second)
				agent.UpdatedAt = time.Now().Add(-61 * time.Second)

				Expect(manager.AnalyzeAgents()).To(Equal(1))
				Expect(processor.events).To(BeEmpty())
				Expect(manager.AgentsCount()).To(Equal(0))
			})
		})
	})

	Describe("AnalyzeInstances", func() {
		It("skips a locked deployment", func() {
			manager.SyncDeployments([]director.Deployment{{Name: "dep-1"}})
			manager.SyncDeploymentState(director.Deployment{Name: "dep-1", Locked: true}, []director.Instance{{ID: "inst-1", Job: "web", ExpectsVM: true}})

			Expect(manager.AnalyzeInstances()).To(Equal(0))
			Expect(processor.processedCount).To(Equal(0))
		})

		It("detects instances without VMs", func() {
			manager.SyncDeployments([]director.Deployment{{Name: "dep-1"}})
			manager.SyncDeploymentState(
				director.Deployment{Name: "dep-1"},
				[]director.Instance{
					{ID: "inst-1", Job: "web", ExpectsVM: true},
				},
			)
			count := manager.AnalyzeInstances()
			Expect(count).To(Equal(1))
			Expect(processor.processedCount).To(BeNumerically(">", 0))
		})

		It("reports every missing VM in one deployment_health alert", func() {
			manager.SyncDeployments([]director.Deployment{{Name: "dep-1"}})
			manager.SyncDeploymentState(
				director.Deployment{Name: "dep-1"},
				[]director.Instance{
					{ID: "inst-1", Job: "web", ExpectsVM: true},
					{ID: "inst-2", Job: "worker", ExpectsVM: true},
				},
			)

			manager.AnalyzeInstances()

			candidates := processor.alertsWithCategory(events.CategoryDeploymentHealth)
			Expect(candidates).To(HaveLen(1))
			Expect(candidates[0].JobsToInstanceIDs).To(Equal(map[string][]string{"web": {"inst-1"}, "worker": {"inst-2"}}))
		})
	})

	Describe("MeltdownState", func() {
		JustBeforeEach(func() {
			manager.SyncDeployments([]director.Deployment{{Name: "dep-1"}, {Name: "dep-2"}})
			manager.SyncDeploymentState(director.Deployment{Name: "dep-1"}, []director.Instance{
				{ID: "inst-1", Job: "web", ExpectsVM: true},
				{ID: "inst-2", Job: "web", ExpectsVM: true},
			})
			manager.SyncDeploymentState(director.Deployment{Name: "dep-2"}, []director.Instance{
				{ID: "inst-3", Job: "web", AgentID: "agent-3", CID: "vm-3", ExpectsVM: true},
			})
		})

		It("lists the instance keys of a deployment, including instances without a VM", func() {
			Expect(manager.InstanceKeys("dep-1")).To(ConsistOf(
				resurrection.JobInstanceKey{Deployment: "dep-1", Job: "web", ID: "inst-1"},
				resurrection.JobInstanceKey{Deployment: "dep-1", Job: "web", ID: "inst-2"},
			))
			Expect(manager.InstanceKeys("dep-2")).To(ConsistOf(
				resurrection.JobInstanceKey{Deployment: "dep-2", Job: "web", ID: "inst-3"},
			))
			Expect(manager.InstanceKeys("unknown")).To(BeEmpty())
		})

		It("returns nil without an alert tracker", func() {
			manager.AnalyzeInstances()
			Expect(manager.MeltdownState()).To(BeNil())
		})

		Context("with an alert tracker", func() {
			var tracker *resurrection.AlertTracker

			BeforeEach(func() {
				tracker = resurrection.NewAlertTracker(resurrection.AlertTrackerOptions{MinimumDownJobs: 1, PercentThreshold: 0.5, TimeThreshold: 600})
				manager = instance.NewManager(processor, logger, 60*time.Second, 120*time.Second, tracker)
			})

			It("reports 0 for every deployment before any deployment_health alert", func() {
				Expect(manager.MeltdownState()).To(Equal(map[string]int{"dep-1": 0, "dep-2": 0}))
			})

			It("does not record the alerts it emits", func() {
				manager.AnalyzeInstances()
				Expect(manager.MeltdownState()).To(Equal(map[string]int{"dep-1": 0, "dep-2": 0}))
			})

			It("reports 1 for deployments whose recorded unhealthy instances exceed the thresholds", func() {
				now := time.Now().Unix()
				tracker.Record(resurrection.JobInstanceKey{Deployment: "dep-1", Job: "web", ID: "inst-1"}, now)
				tracker.Record(resurrection.JobInstanceKey{Deployment: "dep-1", Job: "web", ID: "inst-2"}, now)
				Expect(manager.MeltdownState()).To(Equal(map[string]int{"dep-1": 1, "dep-2": 0}))
			})

			It("ignores alerts older than the time threshold", func() {
				stale := time.Now().Add(-610 * time.Second).Unix()
				tracker.Record(resurrection.JobInstanceKey{Deployment: "dep-1", Job: "web", ID: "inst-1"}, stale)
				tracker.Record(resurrection.JobInstanceKey{Deployment: "dep-1", Job: "web", ID: "inst-2"}, stale)
				Expect(manager.MeltdownState()).To(Equal(map[string]int{"dep-1": 0, "dep-2": 0}))
			})
		})
	})

	Describe("DirectorInitialDeploymentSyncDone", func() {
		It("returns false initially", func() {
			Expect(manager.DirectorInitialDeploymentSyncDone()).To(BeFalse())
		})
	})

	Describe("FetchDeployments", func() {
		It("sets the sync-done flag only after a full successful cycle", func() {
			d := &fakeDirector{
				deployments: []director.Deployment{{Name: "dep-a"}, {Name: "dep-b"}},
				instances:   map[string][]director.Instance{"dep-a": {}, "dep-b": {}},
			}
			Expect(manager.FetchDeployments(d)).To(Succeed())
			Expect(manager.DirectorInitialDeploymentSyncDone()).To(BeTrue())
		})

		It("does not set the sync-done flag when instance fetch fails", func() {
			d := &fakeDirector{
				deployments: []director.Deployment{{Name: "dep-a"}, {Name: "dep-b"}},
				instances:   map[string][]director.Instance{"dep-a": {}},
				// dep-b not in the map → GetDeploymentInstances returns an error
			}
			Expect(manager.FetchDeployments(d)).NotTo(Succeed())
			Expect(manager.DirectorInitialDeploymentSyncDone()).To(BeFalse())
		})

		It("does not set the sync-done flag when listing deployments fails", func() {
			d := &fakeDirector{listErr: fmt.Errorf("director unavailable")}
			Expect(manager.FetchDeployments(d)).NotTo(Succeed())
			Expect(manager.DirectorInitialDeploymentSyncDone()).To(BeFalse())
		})
	})
})

type fakeProcessor struct {
	processedCount int
	events         []events.Event
}

func (fp *fakeProcessor) Process(e events.Event) error {
	fp.processedCount++
	fp.events = append(fp.events, e)
	return nil
}

func (fp *fakeProcessor) alertsWithCategory(category string) []*events.Alert {
	var out []*events.Alert
	for _, e := range fp.events {
		if a, ok := e.(*events.Alert); ok && a.Category == category {
			out = append(out, a)
		}
	}
	return out
}

// fakeDirector is a test double for the Director interface used by FetchDeployments.
type fakeDirector struct {
	listErr     error
	deployments []director.Deployment
	instances   map[string][]director.Instance
}

func (fd *fakeDirector) Deployments() ([]director.Deployment, error) {
	if fd.listErr != nil {
		return nil, fd.listErr
	}
	return fd.deployments, nil
}

func (fd *fakeDirector) GetDeploymentInstances(name string) ([]director.Instance, error) {
	insts, ok := fd.instances[name]
	if !ok {
		return nil, fmt.Errorf("no instances for deployment %q", name)
	}
	return insts, nil
}
