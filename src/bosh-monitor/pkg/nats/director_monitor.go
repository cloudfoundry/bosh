package nats

import (
	"encoding/json"
	"log/slog"

	"github.com/cloudfoundry/bosh/src/bosh-monitor/pkg/events"
)

type DirectorAlertProcessor interface {
	Process(event events.Event) error
}

type DirectorAlertSubscriber interface {
	SubscribeDirectorAlerts(handler func(payload string)) error
}

type DirectorMonitor struct {
	client    DirectorAlertSubscriber
	logger    *slog.Logger
	processor DirectorAlertProcessor
}

func NewDirectorMonitor(client DirectorAlertSubscriber, processor DirectorAlertProcessor, logger *slog.Logger) *DirectorMonitor {
	return &DirectorMonitor{
		client:    client,
		logger:    logger,
		processor: processor,
	}
}

func (dm *DirectorMonitor) Subscribe() error {
	return dm.client.SubscribeDirectorAlerts(dm.handleAlert)
}

func (dm *DirectorMonitor) handleAlert(payload string) {
	dm.logger.Debug("Received director alert", "payload", payload)

	var attrs map[string]interface{}
	if err := json.Unmarshal([]byte(payload), &attrs); err != nil {
		dm.logger.Error("Failed to parse director alert", "error", err)
		return
	}

	for _, key := range []string{"id", "severity", "title", "summary", "created_at"} {
		if _, ok := attrs[key]; !ok {
			dm.logger.Error("Invalid payload from director: the key '"+key+"' was missing", "payload", payload)
			return
		}
	}

	if err := dm.processor.Process(events.NewAlert(attrs)); err != nil {
		dm.logger.Error("Failed to process director alert", "error", err)
	}
}
