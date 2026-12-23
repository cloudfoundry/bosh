package pluginhost_test

import (
	"bytes"
	"log/slog"
	"time"

	"github.com/cloudfoundry/bosh/src/bosh-monitor/pkg/config"
	"github.com/cloudfoundry/bosh/src/bosh-monitor/pkg/events"
	"github.com/cloudfoundry/bosh/src/bosh-monitor/pkg/pluginhost"
	"github.com/cloudfoundry/bosh/src/bosh-monitor/pkg/pluginproto"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Host", func() {
	var (
		host   *pluginhost.Host
		logs   *bytes.Buffer
		logger *slog.Logger
	)

	BeforeEach(func() {
		logs = &bytes.Buffer{}
		logger = slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelWarn}))
		host = pluginhost.NewHost(logger)
	})

	Describe("HandleCommand", func() {
		DescribeTable("rejects commands that ask the monitor to act",
			func(command string) {
				host.HandleCommand("test-plugin", &pluginproto.Command{Cmd: command})
				Expect(logs.String()).To(ContainSubstring(`msg="Unknown command from plugin" plugin=test-plugin command=` + command))
			},
			Entry("emit_alert", "emit_alert"),
			Entry("http_request", "http_request"),
			Entry("http_get", "http_get"),
		)

		It("handles log commands", func() {
			cmd := &pluginproto.Command{
				Cmd:     "log",
				Level:   "info",
				Message: "test message",
			}
			host.HandleCommand("test-plugin", cmd)
		})

		It("handles ready commands", func() {
			cmd := &pluginproto.Command{Cmd: "ready"}
			host.HandleCommand("test-plugin", cmd)
		})

		It("handles error commands", func() {
			cmd := &pluginproto.Command{Cmd: "error", Message: "init failed"}
			host.HandleCommand("test-plugin", cmd)
		})
	})

	Describe("Dispatch", func() {
		It("dispatches events to subscribed plugins", func() {
			alert := events.NewAlert(map[string]interface{}{
				"id":         "alert-1",
				"severity":   2,
				"title":      "Test",
				"created_at": time.Now().Unix(),
			})
			host.Dispatch("alert", alert)
		})
	})

	Describe("StartPlugins", func() {
		It("handles missing executable gracefully", func() {
			err := host.StartPlugins([]config.PluginConfig{
				{Name: "nonexistent", Executable: "/nonexistent/binary", Events: []string{"alert"}},
			})
			Expect(err).NotTo(HaveOccurred())
		})
	})

	Describe("Shutdown", func() {
		It("shuts down cleanly with no plugins", func() {
			host.Shutdown()
		})
	})
})
