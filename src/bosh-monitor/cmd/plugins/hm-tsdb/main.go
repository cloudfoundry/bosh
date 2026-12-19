package main

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net"
	"slices"
	"strings"

	"github.com/cloudfoundry/bosh/src/bosh-monitor/cmd/plugins/pluginlib"
)

type tsdbOptions struct {
	Host       string `json:"host"`
	Port       int    `json:"port"`
	MaxRetries *int   `json:"max_retries"`
}

func main() { pluginlib.Run(runTSDB) }

func runTSDB(ctx context.Context, rawOpts json.RawMessage, events <-chan *pluginlib.EventEnvelope, cmds chan<- *pluginlib.Command) error {
	var opts tsdbOptions
	if err := json.Unmarshal(rawOpts, &opts); err != nil {
		return fmt.Errorf("invalid options: %w", err)
	}
	if opts.Host == "" || opts.Port == 0 {
		return fmt.Errorf("host and port required")
	}
	maxRetries := 35
	if opts.MaxRetries != nil {
		maxRetries = *opts.MaxRetries
	}
	if maxRetries < -1 {
		return fmt.Errorf("max_retries must be -1 or greater")
	}

	cmds <- pluginlib.LogCommand("info", "TSDB delivery agent is running...")

	conn := pluginlib.NewTCPWriter(ctx, cmds, "connection.tsdb", net.JoinHostPort(opts.Host, fmt.Sprintf("%d", opts.Port)), maxRetries)

	for {
		select {
		case <-ctx.Done():
			return nil
		case env, ok := <-events:
			if !ok {
				return nil
			}
			if env.Event == nil || env.Event.Kind == "alert" {
				continue
			}

			event := env.Event
			if len(event.Metrics) == 0 {
				continue
			}

			var buf strings.Builder
			for _, metric := range event.Metrics {
				tags := maps.Clone(metric.Tags)
				if tags == nil {
					tags = make(map[string]string)
				}
				tags["deployment"] = event.Deployment
				var formatted []string
				for k, v := range tags {
					if strings.TrimSpace(v) != "" {
						formatted = append(formatted, k+"="+v)
					}
				}
				slices.Sort(formatted)
				fmt.Fprintf(&buf, "put %s %d %s %s\n", metric.Name, metric.Timestamp, metric.Value, strings.Join(formatted, " "))
			}

			conn.Write([]byte(buf.String()))
		}
	}
}
