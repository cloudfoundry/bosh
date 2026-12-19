package main

import (
	"bytes"
	"encoding/hex"
	"fmt"
	"io"
	"net"
	"testing"
	"time"

	"github.com/cloudfoundry/bosh/src/bosh-monitor/cmd/plugins/pluginlib"
	"github.com/cloudfoundry/bosh/src/bosh-monitor/cmd/plugins/plugintestutil"
	"github.com/cloudfoundry/bosh/src/bosh-monitor/pkg/pluginproto"
)

const cmdTimeout = 3 * time.Second

func init() { hostname = "hm.example" }

func startUDPListener(t *testing.T) (string, <-chan []byte) {
	t.Helper()
	conn, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { conn.Close() })
	ch := make(chan []byte, 10)
	go func() {
		buf := make([]byte, 65536)
		for {
			n, _, err := conn.ReadFrom(buf)
			if err != nil {
				return
			}
			ch <- bytes.Clone(buf[:n])
		}
	}()
	return conn.LocalAddr().String(), ch
}

// Ruby: "validates options" — missing host or port → error
func TestRiemannMissingOptions(t *testing.T) {
	for _, opts := range []map[string]interface{}{
		{"host": "127.0.0.1"},   // missing port
		{"port": float64(5555)}, // missing host
	} {
		stdinR, stdinW := io.Pipe()
		stdoutR, stdoutW := io.Pipe()
		_ = plugintestutil.CmdSink(stdoutR)
		errCh := make(chan error, 1)
		go func() { errCh <- pluginlib.RunWithIO(stdinR, stdoutW, runRiemann) }()
		plugintestutil.SendInit(t, stdinW, opts)
		stdinW.Close()
		select {
		case err := <-errCh:
			if err == nil {
				t.Errorf("expected error for opts %v, got nil", opts)
			}
		case <-time.After(3 * time.Second):
			t.Fatalf("timed out for opts %v", opts)
		}
	}
}

func TestRiemannSendsAlertAsProtobufWithSeverityState(t *testing.T) {
	t.Parallel()

	addr, received := startUDPListener(t)
	host, portStr, _ := net.SplitHostPort(addr)
	var port int
	fmt.Sscan(portStr, &port)

	stdinR, stdinW := io.Pipe()
	stdoutR, stdoutW := io.Pipe()
	cmds := plugintestutil.CmdSink(stdoutR)
	go func() { _ = pluginlib.RunWithIO(stdinR, stdoutW, runRiemann) }()
	plugintestutil.SendInit(t, stdinW, map[string]interface{}{"host": host, "port": float64(port)})
	plugintestutil.SkipReady(t, cmds)
	plugintestutil.NextCmdOfType(t, cmds, pluginproto.CommandLog, cmdTimeout)

	plugintestutil.SendEvent(t, stdinW, &pluginproto.EventData{
		Kind:       "alert",
		ID:         "alert-1",
		Severity:   2, // critical
		Title:      "disk full",
		Summary:    "disk is 95% full",
		Source:     "my-source",
		Deployment: "mycloud",
		CreatedAt:  1700000000,
	})

	select {
	case data := <-received:
		if got := hex.EncodeToString(data); got != "32d7010880e2cfaa061208637269746963616c1a07626f73682e686d220a686d2e6578616d706c654a0c0a0863617465676f727912004a180a0a637265617465645f6174120a313730303030303030304a150a0a6465706c6f796d656e7412076d79636c6f75644a0d0a0269641207616c6572742d314a0d0a046b696e641205616c6572744a0d0a0873657665726974791201324a130a06736f7572636512096d792d736f757263654a1b0a0773756d6d61727912106469736b206973203935252066756c6c4a120a057469746c6512096469736b2066756c6c" {
			t.Errorf("unexpected Riemann message %s", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for Riemann alert data")
	}
	stdinW.Close()
}

func TestRiemannSendsEachHeartbeatMetricAsProtobufWithoutVitals(t *testing.T) {
	t.Parallel()

	addr, received := startUDPListener(t)
	host, portStr, _ := net.SplitHostPort(addr)
	var port int
	fmt.Sscan(portStr, &port)

	stdinR, stdinW := io.Pipe()
	stdoutR, stdoutW := io.Pipe()
	cmds := plugintestutil.CmdSink(stdoutR)
	go func() { _ = pluginlib.RunWithIO(stdinR, stdoutW, runRiemann) }()
	plugintestutil.SendInit(t, stdinW, map[string]interface{}{"host": host, "port": float64(port)})
	plugintestutil.SkipReady(t, cmds)
	plugintestutil.NextCmdOfType(t, cmds, pluginproto.CommandLog, cmdTimeout)

	plugintestutil.SendEvent(t, stdinW, &pluginproto.EventData{
		Kind:       "heartbeat",
		ID:         "hb-1",
		Deployment: "mycloud",
		Job:        "web",
		InstanceID: "inst-1",
		AgentID:    "a1",
		Timestamp:  1700000000,
		Vitals:     map[string]interface{}{"load": []string{"0.2"}},
		Metrics: []pluginproto.MetricData{
			{Name: "system.load.1m", Value: "0.2", Timestamp: 1700000000},
		},
	})

	select {
	case data := <-received:
		if got := hex.EncodeToString(data); got != "32c3020880e2cfaa061a07626f73682e686d220a686d2e6578616d706c654a0e0a086167656e745f6964120261314a150a0a6465706c6f796d656e7412076d79636c6f75644a0a0a026964120468622d314a090a05696e64657812004a150a0b696e7374616e63655f69641206696e73742d314a0a0a036a6f6212037765624a0d0a096a6f625f737461746512004a110a046b696e6412096865617274626561744a570a076d657472696373124c5b7b226e616d65223a2273797374656d2e6c6f61642e316d222c2276616c7565223a22302e32222c2274696d657374616d70223a313730303030303030302c2274616773223a6e756c6c7d5d4a160a046e616d65120e73797374656d2e6c6f61642e316d4a0b0a057465616d7312025b5d4a170a0974696d657374616d70120a31373030303030303030719a9999999999c93f7dcdcc4c3e" {
			t.Errorf("unexpected Riemann message %s", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for Riemann heartbeat data")
	}
	stdinW.Close()
}
