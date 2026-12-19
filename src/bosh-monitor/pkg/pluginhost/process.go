package pluginhost

import (
	"bufio"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"os/exec"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cloudfoundry/bosh/src/bosh-monitor/pkg/pluginproto"
)

const (
	shutdownTimeout = 5 * time.Second

	// Envelopes are dispatched under the instance manager lock, so a plugin
	// that stops reading stdin has envelopes dropped rather than blocking it.
	sendBuffer = 1024

	restartBackoffBase = 1 * time.Second
	restartBackoffMax  = 60 * time.Second

	dropLogInterval = 10 * time.Second
)

type CommandHandler interface {
	HandleCommand(pluginName string, cmd *pluginproto.Command)
}

type PluginProcess struct {
	name       string
	executable string
	events     []string
	options    map[string]interface{}
	logger     *slog.Logger
	handler    CommandHandler

	mu              sync.Mutex
	cmd             *exec.Cmd
	running         bool
	stopping        bool
	sendCh          chan *pluginproto.Envelope
	exited          chan struct{}
	startedAt       time.Time
	restartAttempts int
	dropped         atomic.Uint64
	lastDropLog     time.Time
}

func NewPluginProcess(name, executable string, events []string, options map[string]interface{}, logger *slog.Logger, handler CommandHandler) *PluginProcess {
	return &PluginProcess{
		name:       name,
		executable: executable,
		events:     events,
		options:    options,
		logger:     logger,
		handler:    handler,
	}
}

func (p *PluginProcess) Start() error {
	cmd := exec.Command(p.executable)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return err
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		_ = stdin.Close()
		_ = stdout.Close()
		return err
	}

	if err := cmd.Start(); err != nil {
		return err
	}

	sendCh := make(chan *pluginproto.Envelope, sendBuffer)
	exited := make(chan struct{})

	p.mu.Lock()
	stopping := p.stopping
	p.cmd = cmd
	p.sendCh = sendCh
	p.exited = exited
	p.running = !stopping
	p.startedAt = time.Now()
	p.mu.Unlock()

	go p.writeLoop(stdin, sendCh, exited)
	go p.readStderr(stderr)
	go p.readStdout(stdout)
	go p.waitForExit(cmd, exited)

	if stopping {
		_ = cmd.Process.Kill()
		return nil
	}

	p.SendEnvelope(pluginproto.NewInitEnvelope(p.options))

	return nil
}

func (p *PluginProcess) Stop() {
	p.mu.Lock()
	p.stopping = true
	if !p.running {
		p.mu.Unlock()
		return
	}
	p.running = false
	sendCh := p.sendCh
	cmd := p.cmd
	exited := p.exited
	p.mu.Unlock()

	select {
	case sendCh <- pluginproto.NewShutdownEnvelope():
	default:
	}

	timer := time.NewTimer(shutdownTimeout)
	defer timer.Stop()
	select {
	case <-exited:
	case <-timer.C:
		if cmd != nil && cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
		<-exited
	}
}

func (p *PluginProcess) SendEnvelope(env *pluginproto.Envelope) {
	p.mu.Lock()
	ch := p.sendCh
	running := p.running
	p.mu.Unlock()

	if !running || ch == nil {
		return
	}

	select {
	case ch <- env:
	default:
		dropped := p.dropped.Add(1)
		p.mu.Lock()
		logNow := time.Since(p.lastDropLog) >= dropLogInterval
		if logNow {
			p.lastDropLog = time.Now()
		}
		p.mu.Unlock()
		if logNow {
			p.logger.Warn("Plugin send buffer full, dropping envelope", "name", p.name, "type", env.Type, "dropped_total", dropped)
		}
	}
}

func (p *PluginProcess) SubscribedTo(kind string) bool {
	for _, e := range p.events {
		if e == kind {
			return true
		}
	}
	return false
}

func (p *PluginProcess) writeLoop(stdin io.WriteCloser, ch chan *pluginproto.Envelope, exited chan struct{}) {
	defer func() { _ = stdin.Close() }()
	for {
		select {
		case env := <-ch:
			if err := pluginproto.WriteEnvelope(stdin, env); err != nil {
				p.logger.Error("Failed to send envelope to plugin", "name", p.name, "error", err)
				return
			}
		case <-exited:
			return
		}
	}
}

func (p *PluginProcess) readStdout(reader io.Reader) {
	decoder := json.NewDecoder(reader)
	for {
		var cmd pluginproto.Command
		if err := decoder.Decode(&cmd); err != nil {
			if !errors.Is(err, io.EOF) {
				p.logger.Error("Failed to parse command from plugin", "name", p.name, "error", err)
				_, _ = io.Copy(io.Discard, reader)
			}
			return
		}
		p.handler.HandleCommand(p.name, &cmd)
	}
}

func (p *PluginProcess) readStderr(reader io.Reader) {
	scanner := bufio.NewScanner(reader)
	for scanner.Scan() {
		p.logger.Warn("Plugin stderr", "name", p.name, "line", scanner.Text())
	}
}

func (p *PluginProcess) waitForExit(cmd *exec.Cmd, exited chan struct{}) {
	err := cmd.Wait()
	close(exited)

	p.mu.Lock()
	stopping := p.stopping
	uptime := time.Since(p.startedAt)
	p.running = false
	if uptime >= restartBackoffMax {
		p.restartAttempts = 0
	}
	p.mu.Unlock()

	if !stopping {
		p.logger.Warn("Plugin process exited unexpectedly", "name", p.name, "error", err)
		go p.restartWithBackoff()
	}
}

func (p *PluginProcess) restartWithBackoff() {
	p.mu.Lock()
	if p.stopping {
		p.mu.Unlock()
		return
	}
	p.restartAttempts++
	attempt := p.restartAttempts
	p.mu.Unlock()

	delay := backoffDelay(attempt)
	time.Sleep(delay)

	p.mu.Lock()
	stopping := p.stopping
	p.mu.Unlock()
	if stopping {
		return
	}

	p.logger.Info("Restarting plugin", "name", p.name, "attempt", attempt, "delay", delay)
	if err := p.Start(); err != nil {
		p.logger.Error("Failed to restart plugin", "name", p.name, "error", err)
		go p.restartWithBackoff()
	}
}

func backoffDelay(attempt int) time.Duration {
	d := restartBackoffBase
	for i := 1; i < attempt; i++ {
		d *= 2
		if d >= restartBackoffMax {
			return restartBackoffMax
		}
	}
	return d
}
