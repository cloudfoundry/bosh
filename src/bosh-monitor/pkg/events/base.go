package events

import (
	"github.com/google/uuid"
)

type Event interface {
	ID() string
	Kind() string
	Validate() []string
}

// Monitor-raised alerts have no id and would otherwise fail validation.
func EnsureID(event Event) {
	if event.ID() != "" {
		return
	}
	switch e := event.(type) {
	case *Alert:
		e.AlertID = uuid.New().String()
	case *Heartbeat:
		e.HeartbeatID = uuid.New().String()
	}
}
