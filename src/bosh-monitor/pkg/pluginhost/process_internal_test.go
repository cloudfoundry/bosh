package pluginhost

import (
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cloudfoundry/bosh/src/bosh-monitor/pkg/config"
	"github.com/cloudfoundry/bosh/src/bosh-monitor/pkg/pluginproto"
)

// TestSendEnvelopeNeverBlocksWhenBufferFull verifies the core back-pressure
// guarantee: dispatch runs while the instance-manager lock is held, so sending
// to a plugin that has stopped reading its stdin must never block — it must
// drop and return promptly. A regression here would let one wedged plugin stall
// the entire monitor.
func TestSendEnvelopeNeverBlocksWhenBufferFull(t *testing.T) {
	p := &PluginProcess{
		name:    "stuck",
		logger:  slog.New(slog.NewTextHandler(io.Discard, nil)),
		running: true,
		sendCh:  make(chan *pluginproto.Envelope, 1),
	}

	// Fill the buffer; nothing is consuming it (simulating a wedged plugin).
	p.sendCh <- pluginproto.NewShutdownEnvelope()

	done := make(chan struct{})
	go func() {
		// These would block forever with a synchronous writer.
		for i := 0; i < 100; i++ {
			p.SendEnvelope(pluginproto.NewEventEnvelope(&pluginproto.EventData{Kind: "alert"}))
		}
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("SendEnvelope blocked when the plugin send buffer was full")
	}
	if got := p.dropped.Load(); got != 100 {
		t.Errorf("want 100 dropped envelopes counted, got %d", got)
	}
}

type nopHandler struct{}

func (nopHandler) HandleCommand(string, *pluginproto.Command) {}

type recordingHandler struct{ commands []*pluginproto.Command }

func (h *recordingHandler) HandleCommand(_ string, cmd *pluginproto.Command) {
	h.commands = append(h.commands, cmd)
}

func TestReadStdoutAcceptsCommandsLargerThanOneMegabyte(t *testing.T) {
	var out strings.Builder
	pluginproto.WriteCommand(&out, pluginproto.NewLogCommand("info", strings.Repeat("x", 2<<20)))
	pluginproto.WriteCommand(&out, pluginproto.NewLogCommand("info", "after"))
	handler := &recordingHandler{}
	p := NewPluginProcess("big", "", nil, nil, slog.New(slog.NewTextHandler(io.Discard, nil)), handler)

	p.readStdout(strings.NewReader(out.String()))

	if len(handler.commands) != 2 || len(handler.commands[0].Message) != 2<<20 || handler.commands[1].Message != "after" {
		t.Errorf("want both commands handled intact, got %d", len(handler.commands))
	}
}

func writePlugin(t *testing.T, script string) string {
	path := filepath.Join(t.TempDir(), "plugin")
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+script), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestStopDuringRestartBackoffPreventsRestart(t *testing.T) {
	p := NewPluginProcess("crashy", "false", nil, nil, slog.New(slog.NewTextHandler(io.Discard, nil)), nopHandler{})
	if err := p.Start(); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		p.mu.Lock()
		attempts := p.restartAttempts
		p.mu.Unlock()
		if attempts == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("plugin never entered restart backoff")
		}
		time.Sleep(10 * time.Millisecond)
	}

	p.Stop()
	time.Sleep(restartBackoffBase + 500*time.Millisecond)

	p.mu.Lock()
	defer p.mu.Unlock()
	if p.restartAttempts != 1 || p.running {
		t.Errorf("plugin restarted after Stop: attempts=%d running=%v", p.restartAttempts, p.running)
	}
}

func TestSendEnvelopeConcurrentWithStop(t *testing.T) {
	for i := 0; i < 5; i++ {
		p := NewPluginProcess("p", writePlugin(t, "while read l; do case \"$l\" in *shutdown*) exit 0;; esac; done\n"), nil, nil, slog.New(slog.NewTextHandler(io.Discard, nil)), nopHandler{})
		if err := p.Start(); err != nil {
			t.Fatal(err)
		}
		var wg sync.WaitGroup
		for j := 0; j < 4; j++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for k := 0; k < 50; k++ {
					p.SendEnvelope(pluginproto.NewEventEnvelope(&pluginproto.EventData{Kind: "alert"}))
				}
			}()
		}
		p.Stop()
		wg.Wait()
	}
}

// TestSendEnvelopeNoopWhenNotRunning verifies sending to a stopped process is a
// safe no-op rather than a panic or block.
func TestSendEnvelopeNoopWhenNotRunning(t *testing.T) {
	p := &PluginProcess{
		name:    "stopped",
		logger:  slog.New(slog.NewTextHandler(io.Discard, nil)),
		running: false,
	}
	p.SendEnvelope(pluginproto.NewShutdownEnvelope()) // must not panic
}

func TestBackoffDelayIsCapped(t *testing.T) {
	if got := backoffDelay(1); got != restartBackoffBase {
		t.Errorf("attempt 1: want %v, got %v", restartBackoffBase, got)
	}
	if got := backoffDelay(2); got != 2*restartBackoffBase {
		t.Errorf("attempt 2: want %v, got %v", 2*restartBackoffBase, got)
	}
	if got := backoffDelay(100); got != restartBackoffMax {
		t.Errorf("attempt 100: want cap %v, got %v", restartBackoffMax, got)
	}
}

func TestStartPluginsFindsPluginsNextToTheMonitorBinary(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(filepath.Dir(self), "hm-sibling")
	if err := os.WriteFile(path, []byte("#!/bin/sh\nwhile read l; do case \"$l\" in *shutdown*) exit 0;; esac; done\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	defer os.Remove(path)
	h := NewHost(slog.New(slog.NewTextHandler(io.Discard, nil)))
	defer h.Shutdown()

	if err := h.StartPlugins([]config.PluginConfig{{Name: "sibling"}}); err != nil {
		t.Fatal(err)
	}

	h.mu.RLock()
	defer h.mu.RUnlock()
	if _, ok := h.processes["sibling"]; !ok {
		t.Error("want hm-sibling started from the monitor binary's directory")
	}
}

func TestInitIsFirstEnvelopeEvenWithConcurrentSends(t *testing.T) {
	for i := 0; i < 20; i++ {
		first := filepath.Join(t.TempDir(), "first")
		p := NewPluginProcess("p", writePlugin(t, "read l; echo \"$l\" > "+first+"\n"), nil, nil, slog.New(slog.NewTextHandler(io.Discard, nil)), nopHandler{})
		done := make(chan struct{})
		go func() {
			for {
				select {
				case <-done:
					return
				default:
					p.SendEnvelope(pluginproto.NewEventEnvelope(&pluginproto.EventData{Kind: "alert"}))
				}
			}
		}()
		if err := p.Start(); err != nil {
			t.Fatal(err)
		}
		var line []byte
		for deadline := time.Now().Add(2 * time.Second); len(line) == 0 && time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
			line, _ = os.ReadFile(first)
		}
		close(done)
		p.Stop()
		if !strings.Contains(string(line), `"init"`) {
			t.Fatalf("attempt %d: first envelope was not init: %s", i, line)
		}
	}
}
