package director

import (
	"context"
	"log/slog"

	"github.com/cloudfoundry/bosh/src/bosh-monitor/pkg/events"
)

type EventLogger struct {
	client *Client
	logger *slog.Logger
	alerts chan *events.Alert
}

func NewEventLogger(client *Client, logger *slog.Logger) *EventLogger {
	return &EventLogger{client: client, logger: logger, alerts: make(chan *events.Alert, 100)}
}

// Dispatch must not wait on the director: callers hold the instance manager's lock.
func (l *EventLogger) Dispatch(_ string, event events.Event) {
	alert, ok := event.(*events.Alert)
	if !ok {
		return
	}
	select {
	case l.alerts <- alert:
	default:
		l.logger.Warn("(Event logger) queue is full, dropping alert", "alert", alert.String())
	}
}

func (l *EventLogger) Run(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case alert := <-l.alerts:
			l.logger.Info("(Event logger) notifying director about event", "alert", alert.String())
			if err := l.client.CreateAlertEvent(alert); err != nil {
				l.logger.Error("(Event logger) cannot create event", "error", err)
			}
		}
	}
}
