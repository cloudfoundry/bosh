package resurrection_test

import (
	"bytes"
	"log/slog"
	"os"

	"github.com/cloudfoundry/bosh/src/bosh-monitor/pkg/director"
	"github.com/cloudfoundry/bosh/src/bosh-monitor/pkg/resurrection"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("ResurrectionManager", func() {
	var (
		manager *resurrection.Manager
		logger  *slog.Logger
	)

	BeforeEach(func() {
		logger = slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelError}))
		manager = resurrection.NewManager(logger)
	})

	Describe("ResurrectionEnabled", func() {
		It("returns true by default", func() {
			Expect(manager.ResurrectionEnabled("dep-1", "web")).To(BeTrue())
		})

		It("returns false when disabled by rule", func() {
			configs := []director.ResurrectionConfig{
				{
					Content: "rules:\n  - enabled: false\n",
				},
			}
			manager.UpdateRules(configs)
			Expect(manager.ResurrectionEnabled("dep-1", "web")).To(BeFalse())
		})

		It("returns true when enabled by rule", func() {
			configs := []director.ResurrectionConfig{
				{
					Content: "rules:\n  - enabled: true\n",
				},
			}
			manager.UpdateRules(configs)
			Expect(manager.ResurrectionEnabled("dep-1", "web")).To(BeTrue())
		})

		It("filters by deployment name", func() {
			configs := []director.ResurrectionConfig{
				{
					Content: "rules:\n  - enabled: false\n    include:\n      deployments:\n        - dep-1\n",
				},
			}
			manager.UpdateRules(configs)
			Expect(manager.ResurrectionEnabled("dep-1", "web")).To(BeFalse())
			Expect(manager.ResurrectionEnabled("dep-2", "web")).To(BeTrue())
		})

		It("filters by instance group", func() {
			configs := []director.ResurrectionConfig{
				{
					Content: "rules:\n  - enabled: false\n    include:\n      instance_groups:\n        - web\n",
				},
			}
			manager.UpdateRules(configs)
			Expect(manager.ResurrectionEnabled("dep-1", "web")).To(BeFalse())
			Expect(manager.ResurrectionEnabled("dep-1", "worker")).To(BeTrue())
		})

		It("handles exclude filters", func() {
			configs := []director.ResurrectionConfig{
				{
					Content: "rules:\n  - enabled: false\n    exclude:\n      deployments:\n        - dep-2\n",
				},
			}
			manager.UpdateRules(configs)
			Expect(manager.ResurrectionEnabled("dep-1", "web")).To(BeFalse())
			Expect(manager.ResurrectionEnabled("dep-2", "web")).To(BeTrue())
		})
	})

	Describe("UpdateRules", func() {
		It("does nothing with nil configs", func() {
			manager.UpdateRules(nil)
			Expect(manager.ResurrectionEnabled("dep-1", "web")).To(BeTrue())
		})

		It("does not re-parse unchanged configs", func() {
			configs := []director.ResurrectionConfig{
				{Content: "rules:\n  - enabled: false\n"},
			}
			manager.UpdateRules(configs)
			manager.UpdateRules(configs)
			Expect(manager.ResurrectionEnabled("dep-1", "web")).To(BeFalse())
		})

		It("re-parses when a config is dropped, even if the count of configs is unchanged", func() {
			disableDep1 := director.ResurrectionConfig{Content: "rules:\n  - enabled: false\n    include:\n      deployments: [dep-1]\n"}
			disableDep2 := director.ResurrectionConfig{Content: "rules:\n  - enabled: false\n    include:\n      deployments: [dep-2]\n"}
			manager.UpdateRules([]director.ResurrectionConfig{disableDep1, disableDep2})
			manager.UpdateRules([]director.ResurrectionConfig{disableDep1, disableDep1})
			Expect(manager.ResurrectionEnabled("dep-2", "web")).To(BeTrue())
		})

		DescribeTable("keeps the previous rules when any config fails to parse",
			func(broken string) {
				disabled := director.ResurrectionConfig{Content: "rules:\n  - enabled: false\n"}
				manager.UpdateRules([]director.ResurrectionConfig{disabled})
				manager.UpdateRules([]director.ResurrectionConfig{{Content: "rules:\n  - enabled: true\n"}, {Content: broken}})
				Expect(manager.ResurrectionEnabled("dep-1", "web")).To(BeFalse())

				var logs bytes.Buffer
				manager = resurrection.NewManager(slog.New(slog.NewTextHandler(&logs, nil)))
				manager.UpdateRules([]director.ResurrectionConfig{disabled})
				manager.UpdateRules([]director.ResurrectionConfig{{Content: broken}})
				manager.UpdateRules([]director.ResurrectionConfig{disabled})
				Expect(logs.String()).To(ContainSubstring("Resurrection config remains the same"))
			},
			Entry("invalid YAML", "rules: ["),
			Entry("empty content", ""),
		)

		It("drops only a rule that is not a map", func() {
			var logs bytes.Buffer
			manager = resurrection.NewManager(slog.New(slog.NewTextHandler(&logs, nil)))
			manager.UpdateRules([]director.ResurrectionConfig{{Content: "rules:\n  - not-a-rule\n  - enabled: false\n"}})
			Expect(manager.ResurrectionEnabled("dep-1", "web")).To(BeFalse())
			Expect(logs.String()).To(ContainSubstring("Failed to parse resurrection config rule"))
		})
	})

	Describe("ParseRule", func() {
		It("returns error when enabled is missing", func() {
			_, err := resurrection.ParseRule(map[string]interface{}{})
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("required property 'enabled'"))
		})

		It("returns error when enabled is not boolean", func() {
			_, err := resurrection.ParseRule(map[string]interface{}{"enabled": "yes"})
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("did not match the required type 'Boolean'"))
		})

		DescribeTable("returns error when a filter is not a map",
			func(key string, value interface{}) {
				_, err := resurrection.ParseRule(map[string]interface{}{"enabled": true, key: value})
				Expect(err).To(MatchError(ContainSubstring(key)))
			},
			Entry("include is a string", "include", "dep-1"),
			Entry("include is null", "include", nil),
			Entry("exclude is a list", "exclude", []interface{}{"dep-1"}),
		)

		DescribeTable("returns error when a filter list is not a list",
			func(key string) {
				_, err := resurrection.ParseRule(map[string]interface{}{
					"enabled": true,
					"include": map[string]interface{}{key: "dep-1"},
				})
				Expect(err).To(MatchError(ContainSubstring(key)))
			},
			Entry("deployments", "deployments"),
			Entry("instance_groups", "instance_groups"),
		)

		It("treats a null filter list as absent", func() {
			rule, err := resurrection.ParseRule(map[string]interface{}{
				"enabled": false,
				"include": map[string]interface{}{"deployments": nil},
			})
			Expect(err).NotTo(HaveOccurred())
			Expect(rule.Applies("dep-1", "web")).To(BeTrue())
		})

		It("parses valid rule", func() {
			rule, err := resurrection.ParseRule(map[string]interface{}{
				"enabled": true,
				"include": map[string]interface{}{
					"deployments": []interface{}{"dep-1"},
				},
			})
			Expect(err).NotTo(HaveOccurred())
			Expect(rule.Enabled).To(BeTrue())
			Expect(rule.Applies("dep-1", "web")).To(BeTrue())
			Expect(rule.Applies("dep-2", "web")).To(BeFalse())
		})
	})
})
