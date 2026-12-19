package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/cloudfoundry/bosh/src/bosh-monitor/cmd/plugins/pluginlib"
	"github.com/cloudfoundry/bosh/src/bosh-monitor/cmd/plugins/plugintestutil"
	"github.com/cloudfoundry/bosh/src/bosh-monitor/pkg/pluginproto"
)

const pluginTimeout = 3 * time.Second

func TestEmailLogsQueueProcessing(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cmds := make(chan *pluginlib.Command, 10)
	errCh := make(chan error, 1)
	go func() {
		errCh <- runEmail(ctx, json.RawMessage(`{"recipients":["user@example.com"],"smtp":{"host":"localhost"},"interval":0.01}`), make(chan *pluginlib.EventEnvelope), cmds)
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-errCh:
			if err != nil {
				t.Errorf("email plugin failed: %v", err)
			}
		case <-time.After(pluginTimeout):
			t.Error("email plugin did not stop")
		}
	})

	deadline := time.NewTimer(pluginTimeout)
	defer deadline.Stop()
	for {
		select {
		case cmd := <-cmds:
			if cmd.Cmd == "log" && cmd.Message == "Processing queues..." {
				if cmd.Level != "info" {
					t.Errorf("expected info log, got %q", cmd.Level)
				}
				return
			}
		case <-deadline.C:
			t.Fatal("expected queue-processing log")
		}
	}
}

// Ruby: "validates options" — missing recipients → false
func TestEmailMissingRecipients(t *testing.T) {
	t.Parallel()
	stdinR, stdinW := io.Pipe()
	stdoutR, stdoutW := io.Pipe()
	_ = plugintestutil.CmdSink(stdoutR)
	errCh := make(chan error, 1)
	go func() { errCh <- pluginlib.RunWithIO(stdinR, stdoutW, runEmail) }()
	plugintestutil.SendInit(t, stdinW, map[string]interface{}{
		"smtp": map[string]interface{}{"host": "localhost"},
	})
	stdinW.Close()
	select {
	case err := <-errCh:
		if err == nil {
			t.Error("expected startup error for missing recipients, got nil")
		}
	case <-time.After(pluginTimeout):
		t.Fatal("timed out waiting for plugin error")
	}
}

// Ruby: "validates options" — missing smtp options → false
func TestEmailMissingSMTP(t *testing.T) {
	t.Parallel()
	stdinR, stdinW := io.Pipe()
	stdoutR, stdoutW := io.Pipe()
	_ = plugintestutil.CmdSink(stdoutR)
	errCh := make(chan error, 1)
	go func() { errCh <- pluginlib.RunWithIO(stdinR, stdoutW, runEmail) }()
	plugintestutil.SendInit(t, stdinW, map[string]interface{}{
		"recipients": []interface{}{"user@example.com"},
	})
	stdinW.Close()
	select {
	case err := <-errCh:
		if err == nil {
			t.Error("expected startup error for missing smtp options, got nil")
		}
	case <-time.After(pluginTimeout):
		t.Fatal("timed out waiting for plugin error")
	}
}

// Ruby: "does not start if event loop is not running" — in Go this means options
// are validated before the plugin enters its event loop. Valid options should
// start the plugin and stop cleanly on stdin close.
func TestEmailValidOptionsStart(t *testing.T) {
	t.Parallel()
	stdinR, stdinW := io.Pipe()
	stdoutR, stdoutW := io.Pipe()
	cmds := plugintestutil.CmdSink(stdoutR)
	errCh := make(chan error, 1)
	go func() { errCh <- pluginlib.RunWithIO(stdinR, stdoutW, runEmail) }()
	plugintestutil.SendInit(t, stdinW, map[string]interface{}{
		"recipients": []interface{}{"user@example.com"},
		"smtp":       map[string]interface{}{"host": "localhost", "port": float64(587)},
		"interval":   float64(3600), // large interval so no actual send attempt
	})
	plugintestutil.SkipReady(t, cmds)
	// Close stdin to shut down cleanly
	stdinW.Close()
	select {
	case err := <-errCh:
		if err != nil {
			t.Errorf("expected clean shutdown, got error: %v", err)
		}
	case <-time.After(pluginTimeout):
		t.Fatal("plugin did not stop after stdin close")
	}
}

func startSMTPServer(t *testing.T) (string, <-chan string) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { ln.Close() })
	transcripts := make(chan string, 10)
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				var transcript []string
				r := bufio.NewReader(conn)
				reply := func(lines ...string) {
					for _, l := range lines {
						fmt.Fprintf(conn, "%s\r\n", l)
					}
				}
				read := func() string {
					line, _ := r.ReadString('\n')
					line = strings.TrimRight(line, "\r\n")
					transcript = append(transcript, line)
					return line
				}
				reply("220 fake")
				for {
					line := read()
					switch {
					case strings.HasPrefix(line, "EHLO"), strings.HasPrefix(line, "HELO"):
						reply("250-fake", "250 AUTH PLAIN LOGIN")
					case line == "AUTH LOGIN":
						reply("334 VXNlcm5hbWU6")
						read()
						reply("334 UGFzc3dvcmQ6")
						read()
						reply("235 ok")
					case strings.HasPrefix(line, "AUTH PLAIN"):
						reply("235 ok")
					case line == "DATA":
						reply("354 go ahead")
						for read() != "." {
						}
						reply("250 ok")
					case line == "QUIT", line == "":
						reply("221 bye")
						transcripts <- strings.Join(transcript, "\n")
						return
					default:
						reply("250 ok")
					}
				}
			}()
		}
	}()
	return ln.Addr().String(), transcripts
}

func runEmailAgainst(t *testing.T, addr string, smtp map[string]interface{}) chan<- *pluginlib.EventEnvelope {
	t.Helper()
	host, port, _ := net.SplitHostPort(addr)
	smtp["host"] = host
	smtp["port"] = port
	smtp["from"] = "hm@example.com"
	opts, _ := json.Marshal(map[string]interface{}{"recipients": []string{"ops@example.com"}, "smtp": smtp, "interval": 0.5})
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	events := make(chan *pluginlib.EventEnvelope)
	go func() { _ = runEmail(ctx, opts, events, make(chan *pluginlib.Command, 100)) }()
	return events
}

func nextTranscript(t *testing.T, transcripts <-chan string) string {
	t.Helper()
	select {
	case tr := <-transcripts:
		return tr
	case <-time.After(pluginTimeout):
		t.Fatal("timed out waiting for an email")
		return ""
	}
}

// Ruby: "processes queues" — one email per kind, bodies are each event's plain text
func TestEmailSendsOneEmailPerKind(t *testing.T) {
	t.Parallel()
	addr, transcripts := startSMTPServer(t)
	events := runEmailAgainst(t, addr, map[string]interface{}{})

	events <- &pluginlib.EventEnvelope{Event: &pluginproto.EventData{Kind: "alert", ID: "a1", Source: "src", Title: "t1", Severity: 2, Summary: "s1", CreatedAt: 1766052000}}
	events <- &pluginlib.EventEnvelope{Event: &pluginproto.EventData{Kind: "alert", ID: "a2", Severity: 4, CreatedAt: 1766052000}}
	events <- &pluginlib.EventEnvelope{Event: &pluginproto.EventData{Kind: "heartbeat", ID: "h1", Job: "web", InstanceID: "i1", AgentID: "a1", Timestamp: 1766052000}}

	byKind := map[string]string{}
	for range 2 {
		tr := nextTranscript(t, transcripts)
		if strings.Contains(tr, "Subject: 2 alerts from BOSH Health Monitor") {
			byKind["alert"] = tr
		} else if strings.Contains(tr, "Subject: 1 heartbeat from BOSH Health Monitor") {
			byKind["heartbeat"] = tr
		}
	}
	alertBody := "src\nt1\nSeverity: 2\nSummary: s1\nTime: 2025-12-18 10:00:00 UTC\n\n" +
		"Unknown Alert\nSeverity: 4\nTime: 2025-12-18 10:00:00 UTC\n\n.\nQUIT"
	if !strings.HasSuffix(byKind["alert"], alertBody) {
		t.Errorf("expected the alert email to end with\n%s\ngot\n%s", alertBody, byKind["alert"])
	}
	if !strings.Contains(byKind["heartbeat"], "Heartbeat from web/i1 (agent_id=a1) @ 2025-12-18 10:00:00 UTC\n") {
		t.Errorf("expected the heartbeat email body, got\n%s", byKind["heartbeat"])
	}
}

// Ruby: smtp.start(domain) greets the server with the configured domain
func TestEmailGreetsWithTheConfiguredDomain(t *testing.T) {
	t.Parallel()
	addr, transcripts := startSMTPServer(t)
	events := runEmailAgainst(t, addr, map[string]interface{}{"domain": "example.com"})

	events <- &pluginlib.EventEnvelope{Event: &pluginproto.EventData{Kind: "alert", ID: "a1"}}

	if tr := nextTranscript(t, transcripts); !strings.HasPrefix(tr, "EHLO example.com\n") {
		t.Errorf("expected EHLO example.com, got\n%s", tr)
	}
}

// Ruby: smtp.start(domain, user, password, auth) with Net::SMTP's LOGIN and PLAIN
func TestEmailAuthenticates(t *testing.T) {
	t.Parallel()
	for auth, want := range map[string]string{
		"login": "AUTH LOGIN\nb3Bz\nc2VjcmV0\n",
		"plain": "AUTH PLAIN AG9wcwBzZWNyZXQ=\n",
	} {
		addr, transcripts := startSMTPServer(t)
		events := runEmailAgainst(t, addr, map[string]interface{}{"auth": auth, "user": "ops", "password": "secret"})

		events <- &pluginlib.EventEnvelope{Event: &pluginproto.EventData{Kind: "alert", ID: "a1"}}

		if tr := nextTranscript(t, transcripts); !strings.Contains(tr, want) {
			t.Errorf("%s: expected %q in\n%s", auth, want, tr)
		}
	}
}
