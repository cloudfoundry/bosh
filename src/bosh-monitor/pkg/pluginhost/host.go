package pluginhost

import (
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sync"

	"github.com/cloudfoundry/bosh/src/bosh-monitor/pkg/config"
	"github.com/cloudfoundry/bosh/src/bosh-monitor/pkg/events"
	"github.com/cloudfoundry/bosh/src/bosh-monitor/pkg/pluginproto"
)

type Host struct {
	mu        sync.RWMutex
	processes map[string]*PluginProcess
	logger    *slog.Logger
}

func NewHost(logger *slog.Logger) *Host {
	return &Host{
		processes: make(map[string]*PluginProcess),
		logger:    logger,
	}
}

func (h *Host) StartPlugins(plugins []config.PluginConfig) error {
	for _, pluginCfg := range plugins {
		executable := pluginCfg.Executable
		if executable == "" {
			executable = fmt.Sprintf("hm-%s", pluginCfg.Name)
		}
		if !filepath.IsAbs(executable) {
			if self, err := os.Executable(); err == nil {
				executable = filepath.Join(filepath.Dir(self), executable)
			}
		}

		proc := NewPluginProcess(pluginCfg.Name, executable, pluginCfg.Events, pluginCfg.Options, h.logger, h)
		if err := proc.Start(); err != nil {
			h.logger.Error("Failed to start plugin", "name", pluginCfg.Name, "error", err)
			continue
		}

		h.mu.Lock()
		h.processes[pluginCfg.Name] = proc
		h.mu.Unlock()

		h.logger.Info("Plugin started", "name", pluginCfg.Name, "executable", executable)
	}
	return nil
}

func (h *Host) Dispatch(kind string, event events.Event) {
	h.mu.RLock()
	defer h.mu.RUnlock()

	eventData := events.NewEventData(event)
	envelope := pluginproto.NewEventEnvelope(eventData)

	for _, proc := range h.processes {
		if proc.SubscribedTo(kind) {
			proc.SendEnvelope(envelope)
		}
	}
}

func (h *Host) HandleCommand(pluginName string, cmd *pluginproto.Command) {
	switch cmd.Cmd {
	case pluginproto.CommandLog:
		level := cmd.Level
		if level == "" {
			level = "info"
		}
		switch level {
		case "debug":
			h.logger.Debug(fmt.Sprintf("[plugin:%s] %s", pluginName, cmd.Message))
		case "warn":
			h.logger.Warn(fmt.Sprintf("[plugin:%s] %s", pluginName, cmd.Message))
		case "error":
			h.logger.Error(fmt.Sprintf("[plugin:%s] %s", pluginName, cmd.Message))
		default:
			h.logger.Info(fmt.Sprintf("[plugin:%s] %s", pluginName, cmd.Message))
		}
	case pluginproto.CommandReady:
		h.logger.Debug("Plugin ready (late)", "plugin", pluginName)
	case pluginproto.CommandError:
		h.logger.Error("Plugin error", "plugin", pluginName, "message", cmd.Message)
	default:
		h.logger.Warn("Unknown command from plugin", "plugin", pluginName, "command", cmd.Cmd)
	}
}

func (h *Host) Shutdown() {
	h.mu.RLock()
	procs := make(map[string]*PluginProcess, len(h.processes))
	for name, proc := range h.processes {
		procs[name] = proc
	}
	h.mu.RUnlock()

	var stopping sync.WaitGroup
	for name, proc := range procs {
		h.logger.Info("Shutting down plugin", "name", name)
		stopping.Go(proc.Stop)
	}
	stopping.Wait()
}
