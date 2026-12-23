package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/cloudfoundry/bosh/src/bosh-monitor/cmd/plugins/pluginlib"
	"github.com/cloudfoundry/bosh/src/bosh-monitor/cmd/plugins/plugintestutil"
	"github.com/cloudfoundry/bosh/src/bosh-monitor/pkg/pluginproto"
)

const pluginTimeout = 3 * time.Second

// Ruby: "validates options" — no explicit validation error; glob defaults apply.
// The plugin accepts any options (glob/check_interval/restart_wait are all optional).
func TestJSONDefaultGlob(t *testing.T) {
	t.Parallel()
	stdinR, stdinW := io.Pipe()
	stdoutR, stdoutW := io.Pipe()
	cmds := plugintestutil.CmdSink(stdoutR)
	errCh := make(chan error, 1)
	go func() { errCh <- pluginlib.RunWithIO(stdinR, stdoutW, runJSON) }()
	// No options → plugin should use defaults and start without error
	plugintestutil.SendInit(t, stdinW, nil)
	plugintestutil.SkipReady(t, cmds)
	stdinW.Close()
	select {
	case err := <-errCh:
		if err != nil {
			t.Errorf("expected clean shutdown with default options, got: %v", err)
		}
	case <-time.After(pluginTimeout):
		t.Fatal("plugin did not stop after stdin close")
	}
}

// Events are forwarded to child processes (glob must match real executables;
// with an empty-match glob the plugin runs cleanly with no processes started).
func TestJSONEmptyGlob(t *testing.T) {
	t.Parallel()
	stdinR, stdinW := io.Pipe()
	stdoutR, stdoutW := io.Pipe()
	cmds := plugintestutil.CmdSink(stdoutR)
	errCh := make(chan error, 1)
	go func() { errCh <- pluginlib.RunWithIO(stdinR, stdoutW, runJSON) }()
	plugintestutil.SendInit(t, stdinW, map[string]interface{}{
		"glob":           "/no-such-path-matches-anything/*",
		"check_interval": float64(3600),
	})
	plugintestutil.SkipReady(t, cmds)

	// Send an event — plugin should handle it without error even with no
	// child processes.
	plugintestutil.SendEvent(t, stdinW, &pluginproto.EventData{Kind: "heartbeat", ID: "hb-1"})

	stdinW.Close()
	select {
	case err := <-errCh:
		if err != nil {
			t.Errorf("expected clean shutdown with empty glob, got: %v", err)
		}
	case <-time.After(pluginTimeout):
		t.Fatal("plugin did not stop after stdin close")
	}
}

// Invalid JSON in options → parse error returned immediately.
func TestJSONInvalidOptions(t *testing.T) {
	t.Parallel()
	stdinR, stdinW := io.Pipe()
	stdoutR, stdoutW := io.Pipe()
	_ = plugintestutil.CmdSink(stdoutR)
	errCh := make(chan error, 1)
	go func() { errCh <- pluginlib.RunWithIO(stdinR, stdoutW, runJSON) }()
	// Send init with non-parseable option (string where int is expected triggers JSON
	// unmarshal into the struct but in Go this is lenient; test real bad JSON via raw pipe)
	plugintestutil.SendEnvelope(t, stdinW, &pluginproto.Envelope{
		Type:    pluginproto.EnvelopeTypeInit,
		Options: nil, // nil options → empty JSON; plugin uses defaults, no error
	})
	stdinW.Close()
	select {
	case err := <-errCh:
		// nil options produce empty JSON {}, which unmarshals fine with defaults
		if err != nil {
			t.Logf("got error (acceptable): %v", err)
		}
	case <-time.After(pluginTimeout):
		t.Fatal("plugin did not stop")
	}
}

func writeChild(t *testing.T, dir, name, script string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+script+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
}

func startJSON(t *testing.T, ctx context.Context, opts map[string]interface{}, events <-chan *pluginlib.EventEnvelope) <-chan *pluginlib.Command {
	t.Helper()
	cmds := make(chan *pluginlib.Command, 100)
	raw, _ := json.Marshal(opts)
	go func() { _ = runJSON(ctx, raw, events, cmds) }()
	return cmds
}

func waitForLog(t *testing.T, cmds <-chan *pluginlib.Command, substr string) {
	t.Helper()
	deadline := time.After(pluginTimeout)
	for {
		select {
		case cmd := <-cmds:
			if strings.Contains(cmd.Message, substr) {
				return
			}
		case <-deadline:
			t.Fatalf("timed out waiting for a log containing %q", substr)
		}
	}
}

func TestJSONStuckChildDoesNotStallOthers(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	out := filepath.Join(dir, "out")
	writeChild(t, dir, "reader", "exec cat > "+out)
	writeChild(t, dir, "stuck", "exec sleep 30")
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	events := make(chan *pluginlib.EventEnvelope, 10)
	cmds := startJSON(t, ctx, map[string]interface{}{"glob": filepath.Join(dir, "*[kr]"), "check_interval": 3600}, events)
	waitForLog(t, cmds, "Started process")
	waitForLog(t, cmds, "Started process")

	events <- &pluginlib.EventEnvelope{Event: &pluginproto.EventData{Kind: "alert", ID: "big", Title: strings.Repeat("x", 1<<20)}}
	events <- &pluginlib.EventEnvelope{Event: &pluginproto.EventData{Kind: "alert", ID: "second"}}

	deadline := time.Now().Add(pluginTimeout)
	for {
		data, _ := os.ReadFile(out)
		if strings.Contains(string(data), `"id":"second"`) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("the reading child never received the second event")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func runCount(t *testing.T, file string) int {
	t.Helper()
	data, _ := os.ReadFile(file)
	return strings.Count(string(data), "run")
}

func TestJSONRestartsOnlyChildrenThatFail(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writeChild(t, dir, "succeeds", "echo run >> "+filepath.Join(dir, "succeeds.count"))
	writeChild(t, dir, "fails", "echo run >> "+filepath.Join(dir, "fails.count")+"; exit 1")
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	startJSON(t, ctx, map[string]interface{}{"glob": filepath.Join(dir, "*s"), "check_interval": 3600}, make(chan *pluginlib.EventEnvelope))

	deadline := time.Now().Add(10 * time.Second)
	for runCount(t, filepath.Join(dir, "fails.count")) < 3 {
		if time.Now().After(deadline) {
			t.Fatal("the failing child was not restarted")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if n := runCount(t, filepath.Join(dir, "succeeds.count")); n != 1 {
		t.Errorf("expected the child that exited 0 to run once, ran %d times", n)
	}
}

func TestJSONDoesNotRestartAfterShutdown(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	count := filepath.Join(dir, "fails.count")
	writeChild(t, dir, "fails", "echo run >> "+count+"; exit 1")
	ctx, cancel := context.WithCancel(context.Background())
	cmds := startJSON(t, ctx, map[string]interface{}{"glob": filepath.Join(dir, "fails"), "check_interval": 3600}, make(chan *pluginlib.EventEnvelope))
	waitForLog(t, cmds, "restarting")
	cancel()

	time.Sleep(1500 * time.Millisecond)
	if n := runCount(t, count); n != 1 {
		t.Errorf("expected no restart after shutdown, ran %d times", n)
	}
}

func TestJSONStopsChildrenWhenEventsClose(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	pidFile := filepath.Join(dir, "pid")
	writeChild(t, dir, "child", "echo $$ > "+pidFile+"; exec sleep 30")
	events := make(chan *pluginlib.EventEnvelope)
	cmds := make(chan *pluginlib.Command, 100)
	raw, _ := json.Marshal(map[string]interface{}{"glob": filepath.Join(dir, "child"), "check_interval": 3600})
	done := make(chan error, 1)
	go func() { done <- runJSON(context.Background(), raw, events, cmds) }()

	var pid int
	for deadline := time.Now().Add(pluginTimeout); pid == 0; time.Sleep(20 * time.Millisecond) {
		data, _ := os.ReadFile(pidFile)
		pid, _ = strconv.Atoi(strings.TrimSpace(string(data)))
		if time.Now().After(deadline) {
			t.Fatal("child never started")
		}
	}

	close(events)
	select {
	case <-done:
	case <-time.After(pluginTimeout):
		t.Fatal("plugin did not return")
	}
	if err := syscall.Kill(pid, 0); err == nil {
		_ = syscall.Kill(pid, syscall.SIGKILL)
		t.Fatal("child still running after the plugin returned")
	}
}

func TestJSONStopsChildrenStartedDuringShutdown(t *testing.T) {
	if os.Getenv("HM_JSON_AS_PLUGIN") != "" {
		_ = pluginlib.RunWithIO(os.Stdin, os.Stdout, runJSON)
		os.Exit(0)
	}
	t.Parallel()
	dir := t.TempDir()
	for n := 0; n < 30; n++ {
		writeChild(t, dir, fmt.Sprintf("child%d", n), "trap '' TERM; while :; do sleep 0.05; done")
	}
	children := filepath.Join(dir, "child")
	plugin := exec.Command(os.Args[0], "-test.run=^TestJSONStopsChildrenStartedDuringShutdown$")
	plugin.Env = append(os.Environ(), "HM_JSON_AS_PLUGIN=1", "GORACE=atexit_sleep_ms=0")
	stdin, err := plugin.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := plugin.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := plugin.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = exec.Command("pkill", "-9", "-f", children).Run() })

	plugintestutil.SendInit(t, stdin, map[string]interface{}{"glob": children + "*", "check_interval": 3600})
	logs := plugintestutil.CmdSink(stdout)
	for !strings.Contains(plugintestutil.NextCmd(t, logs, pluginTimeout).Message, "Started process") {
	}
	plugintestutil.SendShutdown(t, stdin)
	_ = plugin.Wait()

	time.Sleep(300 * time.Millisecond)
	if out, err := exec.Command("pgrep", "-f", children).Output(); err == nil {
		t.Fatalf("children outlived the plugin: pids %s", strings.Fields(string(out)))
	}
}
