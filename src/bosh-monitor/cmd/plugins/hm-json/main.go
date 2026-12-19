package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"path/filepath"
	"sync"
	"time"

	"github.com/cloudfoundry/bosh/src/bosh-monitor/cmd/plugins/pluginlib"
)

type jsonOptions struct {
	Glob          string `json:"glob"`
	CheckInterval int    `json:"check_interval"`
	RestartWait   int    `json:"restart_wait"`
}

type managedProcess struct {
	cmd    *exec.Cmd
	events chan []byte
}

func main() { pluginlib.Run(runJSON) }

func runJSON(ctx context.Context, rawOpts json.RawMessage, events <-chan *pluginlib.EventEnvelope, cmds chan<- *pluginlib.Command) error {
	var opts jsonOptions
	if err := json.Unmarshal(rawOpts, &opts); err != nil {
		return fmt.Errorf("failed to parse options: %w", err)
	}

	if opts.Glob == "" {
		opts.Glob = "/var/vcap/jobs/*/bin/bosh-monitor/*"
	}
	if opts.CheckInterval == 0 {
		opts.CheckInterval = 60
	}
	if opts.RestartWait == 0 {
		opts.RestartWait = 1
	}

	ctx, cancel := context.WithCancel(ctx)
	var mu sync.Mutex
	var children sync.WaitGroup
	stopping := false
	processes := make(map[string]*managedProcess)
	defer func() {
		cancel()
		mu.Lock()
		stopping = true
		for _, proc := range processes {
			if proc != nil {
				_ = proc.cmd.Process.Kill()
			}
		}
		mu.Unlock()
		children.Wait()
	}()

	var startProcess func(bin string)
	startProcess = func(bin string) {
		cmd := exec.Command(bin)
		stdin, err := cmd.StdinPipe()
		if err != nil {
			pluginlib.SendCommand(ctx, cmds, pluginlib.LogCommand("error", fmt.Sprintf("JSON Plugin: Failed to get stdin for %s: %v", bin, err)))
			children.Done()
			return
		}
		stderr, _ := cmd.StderrPipe() //nolint:errcheck

		if err := cmd.Start(); err != nil {
			pluginlib.SendCommand(ctx, cmds, pluginlib.LogCommand("error", fmt.Sprintf("JSON Plugin: Failed to start %s: %v", bin, err)))
			children.Done()
			return
		}

		proc := &managedProcess{cmd: cmd, events: make(chan []byte, 100)}
		mu.Lock()
		if stopping {
			mu.Unlock()
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
			children.Done()
			return
		}
		processes[bin] = proc
		mu.Unlock()
		go func() {
			defer stdin.Close()
			for data := range proc.events {
				_, _ = stdin.Write(data)
			}
		}()

		pluginlib.SendCommand(ctx, cmds, pluginlib.LogCommand("info", fmt.Sprintf("JSON Plugin: Started process %s", bin)))

		if stderr != nil {
			go func() {
				scanner := bufio.NewScanner(stderr)
				for scanner.Scan() {
					pluginlib.SendCommand(ctx, cmds, pluginlib.LogCommand("warn", fmt.Sprintf("JSON Plugin [%s stderr]: %s", bin, scanner.Text())))
				}
			}()
		}

		go func() {
			defer children.Done()
			err := cmd.Wait()
			mu.Lock()
			processes[bin] = nil
			close(proc.events)
			mu.Unlock()
			if err == nil {
				return
			}
			pluginlib.SendCommand(ctx, cmds, pluginlib.LogCommand("warn", fmt.Sprintf("JSON Plugin: Process %s exited (%v), restarting...", bin, err)))
			select {
			case <-time.After(time.Duration(opts.RestartWait) * time.Second):
				mu.Lock()
				if stopping {
					mu.Unlock()
					return
				}
				children.Add(1)
				mu.Unlock()
				startProcess(bin)
			case <-ctx.Done():
			}
		}()
	}

	discoverAndStart := func() {
		matches, _ := filepath.Glob(opts.Glob) //nolint:errcheck
		mu.Lock()
		for _, bin := range matches {
			if _, exists := processes[bin]; !exists && !stopping {
				children.Add(1)
				go startProcess(bin)
			}
		}
		mu.Unlock()
	}

	discoverAndStart()
	go func() {
		ticker := time.NewTicker(time.Duration(opts.CheckInterval) * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				discoverAndStart()
			}
		}
	}()

	for {
		select {
		case <-ctx.Done():
			return nil
		case env, ok := <-events:
			if !ok {
				return nil
			}
			if env.Event == nil {
				continue
			}
			data, _ := json.Marshal(env.Event) //nolint:errcheck
			data = append(data, '\n')

			mu.Lock()
			for bin, proc := range processes {
				if proc == nil {
					continue
				}
				select {
				case proc.events <- data:
				default:
					pluginlib.SendCommand(ctx, cmds, pluginlib.LogCommand("warn", fmt.Sprintf("JSON Plugin: %s is not keeping up, dropping event", bin)))
				}
			}
			mu.Unlock()
		}
	}
}
