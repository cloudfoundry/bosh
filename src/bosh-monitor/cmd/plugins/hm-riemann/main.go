package main

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"net"
	"os"
	"slices"
	"strconv"

	"github.com/cloudfoundry/bosh/src/bosh-monitor/cmd/plugins/pluginlib"
)

type riemannOptions struct {
	Host string `json:"host"`
	Port int    `json:"port"`
}

var hostname, _ = os.Hostname()

func main() { pluginlib.Run(runRiemann) }

func runRiemann(ctx context.Context, rawOpts json.RawMessage, events <-chan *pluginlib.EventEnvelope, cmds chan<- *pluginlib.Command) error {
	var opts riemannOptions
	if err := json.Unmarshal(rawOpts, &opts); err != nil {
		return fmt.Errorf("invalid options: %w", err)
	}
	if opts.Host == "" || opts.Port == 0 {
		return fmt.Errorf("host and port required")
	}

	pluginlib.SendCommand(ctx, cmds, pluginlib.LogCommand("info", "Riemann delivery agent is running..."))

	conn, err := net.Dial("udp", net.JoinHostPort(opts.Host, strconv.Itoa(opts.Port)))
	if err != nil {
		return fmt.Errorf("connecting to riemann: %w", err)
	}
	defer func() { _ = conn.Close() }()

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

			event := env.Event
			attrs, err := riemannAttributes(event)
			if err != nil {
				return err
			}
			switch event.Kind {
			case "heartbeat":
				if event.InstanceID == "" {
					continue
				}
				for _, metric := range event.Metrics {
					attrs["name"] = metric.Name
					send(ctx, conn, riemannMessage(event.Timestamp, "", attrs, metric.Value), cmds)
				}
			case "alert":
				state := severityName[event.Severity]
				if state == "" {
					state = strconv.Itoa(event.Severity)
				}
				send(ctx, conn, riemannMessage(event.CreatedAt, state, attrs, ""), cmds)
			}
		}
	}
}

var severityName = map[int]string{
	1:  "alert",
	2:  "critical",
	3:  "error",
	4:  "warning",
	-1: "ignored",
}

// riemannAttributes mirrors riemann-client turning every non-reserved key of
// the event's hash into a string attribute.
func riemannAttributes(event *pluginlib.EventData) (map[string]string, error) {
	data, err := json.Marshal(event)
	if err != nil {
		return nil, err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return nil, err
	}
	delete(fields, "vitals")
	delete(fields, "jobs_to_instance_ids")
	attrs := make(map[string]string, len(fields))
	for key, raw := range fields {
		var s string
		if json.Unmarshal(raw, &s) != nil {
			s = string(raw)
		}
		attrs[key] = s
	}
	return attrs, nil
}

func riemannMessage(time int64, state string, attrs map[string]string, metric string) []byte {
	event := binary.AppendUvarint(protoKey(nil, 1, 0), uint64(time))
	if state != "" {
		event = protoBytes(event, 2, []byte(state))
	}
	event = protoBytes(event, 3, []byte("bosh.hm"))
	event = protoBytes(event, 4, []byte(hostname))
	for _, key := range slices.Sorted(maps.Keys(attrs)) {
		event = protoBytes(event, 9, protoBytes(protoBytes(nil, 1, []byte(key)), 2, []byte(attrs[key])))
	}
	if metric != "" {
		value, _ := strconv.ParseFloat(metric, 64)
		event = binary.LittleEndian.AppendUint64(protoKey(event, 14, 1), math.Float64bits(value))
		event = binary.LittleEndian.AppendUint32(protoKey(event, 15, 5), math.Float32bits(float32(value)))
	}
	return protoBytes(nil, 6, event)
}

func protoKey(b []byte, field, wireType uint64) []byte {
	return binary.AppendUvarint(b, field<<3|wireType)
}

func protoBytes(b []byte, field uint64, data []byte) []byte {
	b = binary.AppendUvarint(protoKey(b, field, 2), uint64(len(data)))
	return append(b, data...)
}

func send(ctx context.Context, conn net.Conn, msg []byte, cmds chan<- *pluginlib.Command) {
	if _, err := conn.Write(msg); err != nil {
		pluginlib.SendCommand(ctx, cmds, pluginlib.LogCommand("error", fmt.Sprintf("Error sending riemann event: %v", err)))
	}
}
