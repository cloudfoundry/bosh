package pluginlib_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/cloudfoundry/bosh/src/bosh-monitor/cmd/plugins/pluginlib"
	"github.com/cloudfoundry/bosh/src/bosh-monitor/pkg/pluginproto"
)

// TestShutdownWithOrphanGoroutineDoesNotPanic is the regression test for the
// "send on closed channel" panic: several plugins (resurrector, email, datadog,
// ...) spawn goroutines that send on cmds after the main loop has returned.
// The framework must never close cmdsCh out from under them.
func TestShutdownWithOrphanGoroutineDoesNotPanic(t *testing.T) {
	var stdin bytes.Buffer
	if err := pluginproto.WriteEnvelope(&stdin, pluginproto.NewInitEnvelope(nil)); err != nil {
		t.Fatal(err)
	}
	if err := pluginproto.WriteEnvelope(&stdin, pluginproto.NewShutdownEnvelope()); err != nil {
		t.Fatal(err)
	}

	done := make(chan error, 1)
	go func() {
		done <- pluginlib.RunWithIO(&stdin, &bytes.Buffer{}, func(ctx context.Context, _ json.RawMessage, events <-chan *pluginlib.EventEnvelope, cmds chan<- *pluginlib.Command) error {
			// Orphan goroutine that keeps trying to emit after shutdown.
			go func() {
				for {
					select {
					case <-ctx.Done():
						// Even after cancellation, a late bare send must not panic.
						pluginlib.SendCommand(ctx, cmds, pluginlib.LogCommand("info", "late"))
						return
					case <-time.After(time.Millisecond):
						pluginlib.SendCommand(ctx, cmds, pluginlib.LogCommand("info", "tick"))
					}
				}
			}()
			for range events {
			}
			return nil
		})
	}()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("RunWithIO returned error: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("RunWithIO did not return after shutdown")
	}
}

func runAsync(stdin io.Reader, fn pluginlib.PluginFunc) <-chan error {
	done := make(chan error, 1)
	go func() { done <- pluginlib.RunWithIO(stdin, io.Discard, fn) }()
	return done
}

func waitFor(t *testing.T, done <-chan error) error {
	select {
	case err := <-done:
		return err
	case <-time.After(3 * time.Second):
		t.Fatal("RunWithIO did not return")
		return nil
	}
}

func TestRunFailsWhenPluginFuncReturnsBeforeShutdown(t *testing.T) {
	stdinR, stdinW := io.Pipe()
	defer stdinW.Close()
	go pluginproto.WriteEnvelope(stdinW, pluginproto.NewInitEnvelope(nil))

	err := waitFor(t, runAsync(stdinR, func(context.Context, json.RawMessage, <-chan *pluginlib.EventEnvelope, chan<- *pluginlib.Command) error {
		return nil
	}))
	if err == nil {
		t.Fatal("want an error when the plugin function returns while stdin is still open")
	}
}

func TestShutdownDeliversBufferedEventsBeforeCancelling(t *testing.T) {
	var stdin bytes.Buffer
	pluginproto.WriteEnvelope(&stdin, pluginproto.NewInitEnvelope(nil))
	for i := 0; i < 20; i++ {
		pluginproto.WriteEnvelope(&stdin, pluginproto.NewEventEnvelope(&pluginproto.EventData{Kind: "alert"}))
	}
	pluginproto.WriteEnvelope(&stdin, pluginproto.NewShutdownEnvelope())

	received := 0
	err := waitFor(t, runAsync(&stdin, func(ctx context.Context, _ json.RawMessage, events <-chan *pluginlib.EventEnvelope, _ chan<- *pluginlib.Command) error {
		for {
			select {
			case <-ctx.Done():
				return nil
			case _, ok := <-events:
				if !ok {
					return nil
				}
				time.Sleep(5 * time.Millisecond)
				received++
			}
		}
	}))
	if err != nil {
		t.Fatal(err)
	}
	if received != 20 {
		t.Errorf("want all 20 buffered events delivered, got %d", received)
	}
}

func TestRunAcceptsEnvelopesLargerThanOneMegabyte(t *testing.T) {
	var stdin bytes.Buffer
	pluginproto.WriteEnvelope(&stdin, pluginproto.NewInitEnvelope(nil))
	pluginproto.WriteEnvelope(&stdin, pluginproto.NewEventEnvelope(&pluginproto.EventData{Kind: "alert", Summary: strings.Repeat("x", 2<<20)}))
	pluginproto.WriteEnvelope(&stdin, pluginproto.NewShutdownEnvelope())

	var summary string
	err := waitFor(t, runAsync(&stdin, func(_ context.Context, _ json.RawMessage, events <-chan *pluginlib.EventEnvelope, _ chan<- *pluginlib.Command) error {
		for env := range events {
			summary = env.Event.Summary
		}
		return nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	if len(summary) != 2<<20 {
		t.Errorf("want the 2MiB summary delivered, got %d bytes", len(summary))
	}
}

func TestRunDeliversOnlyEventEnvelopes(t *testing.T) {
	stdin := bytes.NewBufferString(`{"type":"init"}
{"type":"http_response","id":"req","status":200}
{"type":"event","event":{"kind":"alert","id":"a1"}}
{"type":"shutdown"}
`)

	var kinds []string
	err := waitFor(t, runAsync(stdin, func(_ context.Context, _ json.RawMessage, events <-chan *pluginlib.EventEnvelope, _ chan<- *pluginlib.Command) error {
		for env := range events {
			kinds = append(kinds, env.Type)
		}
		return nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(kinds, ",") != "event" {
		t.Errorf("want only the event envelope delivered, got %v", kinds)
	}
}

func TestRunFailsOnUnreadableInput(t *testing.T) {
	var stdin bytes.Buffer
	pluginproto.WriteEnvelope(&stdin, pluginproto.NewInitEnvelope(nil))
	stdin.WriteString("{not json\n")

	err := waitFor(t, runAsync(&stdin, func(_ context.Context, _ json.RawMessage, events <-chan *pluginlib.EventEnvelope, _ chan<- *pluginlib.Command) error {
		for range events {
		}
		return nil
	}))
	if err == nil {
		t.Fatal("want an error for input that cannot be decoded")
	}
}
