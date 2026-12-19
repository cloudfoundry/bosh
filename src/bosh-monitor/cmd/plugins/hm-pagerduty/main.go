package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"time"

	"github.com/cloudfoundry/bosh/src/bosh-monitor/cmd/plugins/pluginlib"
)

var apiURI = "https://events.pagerduty.com/generic/2010-04-15/create_event.json"

type pagerdutyOptions struct {
	ServiceKey string `json:"service_key"`
	HTTPProxy  string `json:"http_proxy"`
	CACert     string `json:"ca_cert"`
}

func main() { pluginlib.Run(runPagerduty) }

func runPagerduty(ctx context.Context, rawOpts json.RawMessage, events <-chan *pluginlib.EventEnvelope, cmds chan<- *pluginlib.Command) error {
	var opts pagerdutyOptions
	if err := json.Unmarshal(rawOpts, &opts); err != nil {
		return fmt.Errorf("invalid options: %w", err)
	}
	if opts.ServiceKey == "" {
		return fmt.Errorf("service_key required")
	}

	cmds <- pluginlib.LogCommand("info", "Pagerduty delivery agent is running...")

	tlsCfg := &tls.Config{}
	if opts.CACert != "" {
		if pem, err := os.ReadFile(opts.CACert); err == nil {
			pool := x509.NewCertPool()
			if pool.AppendCertsFromPEM(pem) {
				tlsCfg.RootCAs = pool
			} else {
				cmds <- pluginlib.LogCommand("warn", fmt.Sprintf("ca_cert at %q contained no usable PEM blocks; falling back to system trust store", opts.CACert))
			}
		} else {
			cmds <- pluginlib.LogCommand("warn", fmt.Sprintf("Failed to read ca_cert from %q: %v; falling back to system trust store", opts.CACert, err))
		}
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.TLSClientConfig = tlsCfg
	if opts.HTTPProxy != "" {
		if proxyURL, err := url.Parse(opts.HTTPProxy); err == nil {
			transport.Proxy = http.ProxyURL(proxyURL)
		} else {
			cmds <- pluginlib.LogCommand("warn", fmt.Sprintf("Invalid http_proxy URL: %v", err))
		}
	}
	client := &http.Client{
		Timeout:   30 * time.Second,
		Transport: transport,
	}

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
			payload, _ := json.Marshal(map[string]interface{}{
				"service_key":  opts.ServiceKey,
				"event_type":   "trigger",
				"incident_key": event.ID,
				"description":  event.ShortDescription(),
				"details":      event,
			})

			req, err := http.NewRequest(http.MethodPost, apiURI, bytes.NewReader(payload))
			if err != nil {
				return fmt.Errorf("building pagerduty request: %w", err)
			}
			req.Header.Set("Content-Type", "application/json")
			go pluginlib.SendRequest(ctx, client, cmds, req, "Error sending pagerduty event")
		}
	}
}
