package pluginlib

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/cloudfoundry/bosh/src/bosh-monitor/pkg/pluginproto"
)

type EventEnvelope = pluginproto.Envelope
type Command = pluginproto.Command
type EventData = pluginproto.EventData

type PluginFunc func(ctx context.Context, options json.RawMessage, events <-chan *EventEnvelope, cmds chan<- *Command) error

func Run(fn PluginFunc) {
	if err := run(os.Stdin, os.Stdout, fn); err != nil {
		fmt.Fprintf(os.Stderr, "plugin error: %v\n", err)
		os.Exit(1)
	}
}

func RunWithIO(stdin io.Reader, stdout io.Writer, fn PluginFunc) error {
	return run(stdin, stdout, fn)
}

const eventChanSize = 100

const cmdChanSize = 100

func run(stdin io.Reader, stdout io.Writer, fn PluginFunc) error {
	decoder := json.NewDecoder(stdin)

	var env pluginproto.Envelope
	if err := decoder.Decode(&env); err != nil {
		return fmt.Errorf("failed to read init envelope: %w", err)
	}
	if env.Type != pluginproto.EnvelopeTypeInit {
		return fmt.Errorf("expected init envelope, got %s", env.Type)
	}

	optionsJSON, err := json.Marshal(env.Options)
	if err != nil {
		return fmt.Errorf("failed to marshal options: %w", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	eventsCh := make(chan *EventEnvelope, eventChanSize)
	cmdsCh := make(chan *Command, cmdChanSize)

	// Written before the writer goroutine starts so stdout has one writer.
	if err := pluginproto.WriteCommand(stdout, pluginproto.NewReadyCommand()); err != nil {
		return fmt.Errorf("failed to write ready command: %w", err)
	}

	// cmdsCh is never closed: goroutines fn spawned may still send on it after
	// fn returns. stopWriter is closed after fn returns and the writer drains
	// what fn buffered before exiting.
	stopWriter := make(chan struct{})
	cmdsDone := make(chan struct{})
	go func() {
		defer close(cmdsDone)
		for {
			select {
			case cmd := <-cmdsCh:
				if err := pluginproto.WriteCommand(stdout, cmd); err != nil {
					fmt.Fprintf(os.Stderr, "failed to write command: %v\n", err)
				}
			case <-stopWriter:
				for {
					select {
					case cmd := <-cmdsCh:
						_ = pluginproto.WriteCommand(stdout, cmd)
					default:
						return
					}
				}
			}
		}
	}()

	errCh := make(chan error, 1)
	go func() {
		errCh <- fn(ctx, optionsJSON, eventsCh, cmdsCh)
	}()

	finish := func(fnErr error) error {
		cancel()
		close(stopWriter)
		<-cmdsDone
		return fnErr
	}
	shutdown := func() error {
		close(eventsCh)
		return finish(<-errCh)
	}
	returnedEarly := func(fnErr error) error {
		if fnErr == nil {
			fnErr = errors.New("plugin function returned before shutdown")
		}
		return finish(fnErr)
	}

	envelopes := make(chan *pluginproto.Envelope)
	readErr := make(chan error, 1)
	go func() {
		for {
			var env pluginproto.Envelope
			if err := decoder.Decode(&env); err != nil {
				readErr <- err
				return
			}
			select {
			case envelopes <- &env:
			case <-ctx.Done():
				return
			}
		}
	}()

	for {
		select {
		case env := <-envelopes:
			switch env.Type {
			case pluginproto.EnvelopeTypeEvent:
				select {
				case eventsCh <- env:
				case fnErr := <-errCh:
					return returnedEarly(fnErr)
				}
			case pluginproto.EnvelopeTypeShutdown:
				return shutdown()
			}
		case err := <-readErr:
			if errors.Is(err, io.EOF) {
				return shutdown()
			}
			close(eventsCh)
			_ = finish(<-errCh)
			return fmt.Errorf("failed to read envelope: %w", err)
		case fnErr := <-errCh:
			return returnedEarly(fnErr)
		}
	}
}

// SendCommand is for goroutines that may outlive the event loop; it gives up
// when ctx is cancelled instead of blocking on a full channel.
func SendCommand(ctx context.Context, cmds chan<- *Command, cmd *Command) {
	select {
	case cmds <- cmd:
	case <-ctx.Done():
	}
}

func LogCommand(level, message string) *Command {
	return pluginproto.NewLogCommand(level, message)
}
