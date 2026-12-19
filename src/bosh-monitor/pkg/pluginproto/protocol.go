package pluginproto

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"

	"github.com/cloudfoundry/bosh/src/bosh-monitor/pkg/events"
)

const (
	EnvelopeTypeInit     = "init"
	EnvelopeTypeEvent    = "event"
	EnvelopeTypeShutdown = "shutdown"
)

const (
	CommandReady = "ready"
	CommandError = "error"
	CommandLog   = "log"
)

// Envelope is a message sent from the server to a plugin process via STDIN.
type Envelope struct {
	Type    string                 `json:"type"`
	Options map[string]interface{} `json:"options,omitempty"`
	Event   *EventData             `json:"event,omitempty"`
}

type EventData = events.EventData
type MetricData = events.Metric

// Command is a message sent from a plugin process to the server via STDOUT.
type Command struct {
	Cmd     string `json:"command"`
	Message string `json:"message,omitempty"`
	Level   string `json:"level,omitempty"`
}

func WriteEnvelope(w io.Writer, env *Envelope) error {
	data, err := json.Marshal(env)
	if err != nil {
		return fmt.Errorf("failed to marshal envelope: %w", err)
	}
	data = append(data, '\n')
	_, err = w.Write(data)
	return err
}

func ReadCommand(scanner *bufio.Scanner) (*Command, error) {
	if !scanner.Scan() {
		if err := scanner.Err(); err != nil {
			return nil, err
		}
		return nil, io.EOF
	}
	var cmd Command
	if err := json.Unmarshal(scanner.Bytes(), &cmd); err != nil {
		return nil, fmt.Errorf("failed to parse command: %w", err)
	}
	return &cmd, nil
}

func ReadEnvelope(scanner *bufio.Scanner) (*Envelope, error) {
	if !scanner.Scan() {
		if err := scanner.Err(); err != nil {
			return nil, err
		}
		return nil, io.EOF
	}
	var env Envelope
	if err := json.Unmarshal(scanner.Bytes(), &env); err != nil {
		return nil, fmt.Errorf("failed to parse envelope: %w", err)
	}
	return &env, nil
}

func WriteCommand(w io.Writer, cmd *Command) error {
	data, err := json.Marshal(cmd)
	if err != nil {
		return fmt.Errorf("failed to marshal command: %w", err)
	}
	data = append(data, '\n')
	_, err = w.Write(data)
	return err
}

func NewInitEnvelope(options map[string]interface{}) *Envelope {
	return &Envelope{Type: EnvelopeTypeInit, Options: options}
}

func NewEventEnvelope(event *EventData) *Envelope {
	return &Envelope{Type: EnvelopeTypeEvent, Event: event}
}

func NewShutdownEnvelope() *Envelope {
	return &Envelope{Type: EnvelopeTypeShutdown}
}

func NewReadyCommand() *Command {
	return &Command{Cmd: CommandReady}
}

func NewErrorCommand(message string) *Command {
	return &Command{Cmd: CommandError, Message: message}
}

func NewLogCommand(level, message string) *Command {
	return &Command{Cmd: CommandLog, Level: level, Message: message}
}
