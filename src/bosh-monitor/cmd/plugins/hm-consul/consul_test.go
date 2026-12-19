package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cloudfoundry/bosh/src/bosh-monitor/cmd/plugins/pluginlib"
	"github.com/cloudfoundry/bosh/src/bosh-monitor/cmd/plugins/plugintestutil"
	"github.com/cloudfoundry/bosh/src/bosh-monitor/pkg/pluginproto"
)

const cmdTimeout = 3 * time.Second

// Ruby: "validates options" — missing host/port/protocol → error
func TestConsulMissingOptions(t *testing.T) {
	for name, opts := range map[string]map[string]interface{}{
		"missing host":     {"port": float64(8500), "protocol": "http"},
		"missing port":     {"host": "localhost", "protocol": "http"},
		"missing protocol": {"host": "localhost", "port": float64(8500)},
	} {
		opts := opts
		stdinR, stdinW := io.Pipe()
		stdoutR, stdoutW := io.Pipe()
		_ = plugintestutil.CmdSink(stdoutR)
		errCh := make(chan error, 1)
		go func() { errCh <- pluginlib.RunWithIO(stdinR, stdoutW, runConsul) }()
		plugintestutil.SendInit(t, stdinW, opts)
		stdinW.Close()
		select {
		case err := <-errCh:
			if err == nil {
				t.Errorf("%s: expected startup error, got nil", name)
			}
		case <-time.After(3 * time.Second):
			t.Fatalf("%s: timed out", name)
		}
	}
}

// Ruby: alert event with events=true → PUT to /v1/event/fire/<label>
func TestConsulForwardsAlertEvent(t *testing.T) {
	t.Parallel()

	received := make(chan string, 10)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		received <- r.URL.Path
		w.WriteHeader(200)
	}))
	defer srv.Close()

	u, _ := url.Parse(srv.URL)
	host := u.Hostname()
	port, _ := strconv.Atoi(u.Port())

	stdinR, stdinW := io.Pipe()
	stdoutR, stdoutW := io.Pipe()
	cmds := plugintestutil.CmdSink(stdoutR)
	go func() { _ = pluginlib.RunWithIO(stdinR, stdoutW, runConsul) }()
	plugintestutil.SendInit(t, stdinW, map[string]interface{}{
		"host":     host,
		"port":     float64(port),
		"protocol": "http",
		"events":   true,
	})
	plugintestutil.SkipReady(t, cmds)
	plugintestutil.NextCmdOfType(t, cmds, pluginproto.CommandLog, cmdTimeout) // startup

	plugintestutil.SendEvent(t, stdinW, &pluginproto.EventData{
		Kind:    "alert",
		ID:      "a1",
		Title:   "something failed",
		Summary: "disk full",
	})

	select {
	case path := <-received:
		if !strings.HasPrefix(path, "/v1/event/fire/") {
			t.Errorf("expected PUT to /v1/event/fire/..., got %q", path)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for Consul HTTP request")
	}

	stdinW.Close()
}

// Heartbeat with TTL config → check register then check update.
func TestConsulTTLHeartbeat(t *testing.T) {
	t.Parallel()

	received := make(chan string, 10)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		received <- r.URL.Path
		w.WriteHeader(200)
	}))
	defer srv.Close()

	u, _ := url.Parse(srv.URL)
	host := u.Hostname()
	port, _ := strconv.Atoi(u.Port())

	stdinR, stdinW := io.Pipe()
	stdoutR, stdoutW := io.Pipe()
	cmds := plugintestutil.CmdSink(stdoutR)
	go func() { _ = pluginlib.RunWithIO(stdinR, stdoutW, runConsul) }()
	plugintestutil.SendInit(t, stdinW, map[string]interface{}{
		"host":     host,
		"port":     float64(port),
		"protocol": "http",
		"ttl":      "30s",
	})
	plugintestutil.SkipReady(t, cmds)
	plugintestutil.NextCmdOfType(t, cmds, pluginproto.CommandLog, cmdTimeout)

	plugintestutil.SendEvent(t, stdinW, &pluginproto.EventData{
		Kind:       "heartbeat",
		ID:         "hb-1",
		Deployment: "dep",
		Job:        "web",
		InstanceID: "i1",
		AgentID:    "a1",
		JobState:   "running",
	})

	// First request should be a check registration
	select {
	case path := <-received:
		if !strings.HasPrefix(path, "/v1/agent/check/") {
			t.Errorf("expected /v1/agent/check/... path, got %q", path)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for Consul TTL request")
	}
	stdinW.Close()
}

func startConsul(t *testing.T, opts map[string]interface{}) (chan string, *io.PipeWriter) {
	t.Helper()
	bodies := make(chan string, 10)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		bodies <- r.URL.Path + " " + string(body)
		w.WriteHeader(200)
	}))
	t.Cleanup(srv.Close)
	u, _ := url.Parse(srv.URL)
	port, _ := strconv.Atoi(u.Port())
	opts["host"] = u.Hostname()
	opts["port"] = float64(port)
	opts["protocol"] = "http"

	stdinR, stdinW := io.Pipe()
	stdoutR, stdoutW := io.Pipe()
	cmds := plugintestutil.CmdSink(stdoutR)
	go func() { _ = pluginlib.RunWithIO(stdinR, stdoutW, runConsul) }()
	plugintestutil.SendInit(t, stdinW, opts)
	plugintestutil.SkipReady(t, cmds)
	plugintestutil.NextCmdOfType(t, cmds, pluginproto.CommandLog, cmdTimeout)
	t.Cleanup(func() { stdinW.Close() })
	return bodies, stdinW
}

func nextRequest(t *testing.T, requests chan string) string {
	t.Helper()
	select {
	case r := <-requests:
		return r
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for Consul HTTP request")
		return ""
	}
}

// Ruby: "sends a simplified heartbeat as an event"
func TestConsulHeartbeatEventBody(t *testing.T) {
	t.Parallel()
	requests, stdinW := startConsul(t, map[string]interface{}{"events": true, "heartbeats_as_alerts": true})

	plugintestutil.SendEvent(t, stdinW, &pluginproto.EventData{
		Kind:       "heartbeat",
		ID:         "hb-1",
		Job:        "mysql_node",
		InstanceID: "instance_id_abc",
		AgentID:    "deadbeef",
		JobState:   "running",
		Vitals: map[string]interface{}{
			"load": []interface{}{0.2, 0.3, 0.6},
			"cpu":  map[string]interface{}{"wait": 33.22, "user": 22.3, "sys": 23.4},
			"mem":  map[string]interface{}{"kb": 512031, "percent": 32.2},
			"swap": map[string]interface{}{"kb": 231312, "percent": 32.6},
			"disk": map[string]interface{}{
				"system":    map[string]interface{}{"inode_percent": 68, "percent": 74},
				"ephemeral": map[string]interface{}{"inode_percent": 74, "percent": 33},
			},
		},
	})

	want := `/v1/event/fire/mysql_node_instance_id_abc {"agent":"deadbeef","data":{"cpu":[22.3,23.4,33.22],"dsk":{"eph":[33,74],"sys":[74,68]},"ld":[0.2,0.3,0.6],"mem":[32.2,512031],"swp":[32.6,231312]},"id":"instance_id_abc","name":"mysql_node/instance_id_abc","state":"running"}`
	if got := nextRequest(t, requests); got != want {
		t.Errorf("expected\n%s\ngot\n%s", want, got)
	}
}

// Ruby: "forwards the alert as an event"
func TestConsulAlertEventBody(t *testing.T) {
	t.Parallel()
	requests, stdinW := startConsul(t, map[string]interface{}{"events": true})

	plugintestutil.SendEvent(t, stdinW, &pluginproto.EventData{Kind: "alert", ID: "a1", Category: "vm_health", Title: "Test Alert"})

	got := nextRequest(t, requests)
	if !strings.HasPrefix(got, "/v1/event/fire/test_alert ") || !strings.Contains(got, `"category":"vm_health"`) {
		t.Errorf("expected the alert with its category, got %s", got)
	}
}

// Ruby sends the registration synchronously before any TTL update.
func TestConsulRegistersBeforeTheFirstTTL(t *testing.T) {
	t.Parallel()
	paths := make(chan string, 10)
	releaseRegister := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths <- r.URL.Path
		if r.URL.Path == "/v1/agent/check/register" {
			<-releaseRegister
		}
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(func() { close(releaseRegister) })
	u, _ := url.Parse(srv.URL)
	port, _ := strconv.Atoi(u.Port())

	stdinR, stdinW := io.Pipe()
	stdoutR, stdoutW := io.Pipe()
	cmds := plugintestutil.CmdSink(stdoutR)
	go func() { _ = pluginlib.RunWithIO(stdinR, stdoutW, runConsul) }()
	plugintestutil.SendInit(t, stdinW, map[string]interface{}{"host": u.Hostname(), "port": float64(port), "protocol": "http", "ttl": "30s"})
	plugintestutil.SkipReady(t, cmds)
	plugintestutil.NextCmdOfType(t, cmds, pluginproto.CommandLog, cmdTimeout)
	defer stdinW.Close()

	heartbeat := &pluginproto.EventData{Kind: "heartbeat", ID: "hb-1", Job: "web", InstanceID: "i1", JobState: "running"}
	plugintestutil.SendEvent(t, stdinW, heartbeat)
	plugintestutil.SendEvent(t, stdinW, heartbeat)

	if got := nextRequest(t, paths); got != "/v1/agent/check/register" {
		t.Fatalf("expected the registration first, got %s", got)
	}
	select {
	case got := <-paths:
		t.Fatalf("expected no TTL update before the registration completes, got %s", got)
	case <-time.After(300 * time.Millisecond):
	}
	releaseRegister <- struct{}{}
	if got := nextRequest(t, paths); got != "/v1/agent/check/pass/web_i1" {
		t.Errorf("expected the TTL update after the registration, got %s", got)
	}
}
