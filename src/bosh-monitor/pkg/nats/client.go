package nats

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"log/slog"
	"os"
	"time"

	"github.com/nats-io/nats.go"
)

type MessageHandler func(kind, subject string, payload []byte)

type Client struct {
	conn   *nats.Conn
	logger *slog.Logger
}

type Config struct {
	Endpoint              string
	ServerCAPath          string
	ClientCertificatePath string
	ClientPrivateKeyPath  string
	ConnectionWaitTimeout int
}

const (
	DefaultConnectionWaitTimeout = 60
	DefaultRetryInterval         = 1
)

var connectFunc = nats.Connect

var retryWait = time.Duration(DefaultRetryInterval) * time.Second

func NewClient(logger *slog.Logger) *Client {
	return &Client{logger: logger}
}

func (c *Client) Connect(ctx context.Context, cfg Config) error {
	tlsConfig, err := buildTLSConfig(cfg)
	if err != nil {
		return fmt.Errorf("failed to build TLS config: %w", err)
	}

	timeout := cfg.ConnectionWaitTimeout
	if timeout == 0 {
		timeout = DefaultConnectionWaitTimeout
	}
	deadline := time.Now().Add(time.Duration(timeout) * time.Second)

	for attempt := 1; ; attempt++ {
		opts := []nats.Option{
			nats.Secure(tlsConfig),
			// Any cap would stop heartbeats for good after a longer outage.
			nats.MaxReconnects(-1),
			nats.ReconnectWait(2 * time.Second),
			nats.DontRandomize(),
			nats.ErrorHandler(func(_ *nats.Conn, _ *nats.Subscription, err error) {
				c.logger.Error("NATS client error", "error", err)
			}),
			nats.DisconnectErrHandler(func(_ *nats.Conn, err error) {
				c.logger.Warn("NATS disconnected", "error", err)
			}),
			nats.ReconnectHandler(func(nc *nats.Conn) {
				c.logger.Info("NATS reconnected", "url", nc.ConnectedUrl())
			}),
			nats.ClosedHandler(func(_ *nats.Conn) {
				c.logger.Error("NATS connection closed permanently")
			}),
		}

		conn, err := connectFunc(cfg.Endpoint, opts...)
		if err != nil {
			if time.Now().Add(retryWait).After(deadline) {
				return fmt.Errorf("failed to connect to NATS within %ds after %d attempts: %w", timeout, attempt, err)
			}
			c.logger.Info("Waiting for NATS to become available",
				"attempt", attempt+1, "remaining", time.Until(deadline).Round(time.Second), "error", err)
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(retryWait):
			}
			continue
		}

		c.conn = conn
		c.logger.Info("Connected to NATS", "endpoint", cfg.Endpoint)
		return nil
	}
}

type agentSubscription struct {
	subject string
	kind    string
}

var agentSubjects = []agentSubscription{
	{"hm.agent.heartbeat.*", "heartbeat"},
	{"hm.agent.alert.*", "alert"},
	{"hm.agent.shutdown.*", "shutdown"},
}

func (c *Client) Subscribe(handler MessageHandler) error {
	var subs []*nats.Subscription
	for _, s := range agentSubjects {
		kind := s.kind
		sub, err := c.conn.Subscribe(s.subject, func(msg *nats.Msg) {
			handler(kind, msg.Subject, msg.Data)
		})
		if err != nil {
			for _, prev := range subs {
				_ = prev.Unsubscribe()
			}
			return fmt.Errorf("failed to subscribe to %s: %w", s.subject, err)
		}
		subs = append(subs, sub)
	}

	return nil
}

func (c *Client) SubscribeDirectorAlerts(handler func(payload string)) error {
	_, err := c.conn.Subscribe("hm.director.alert", func(msg *nats.Msg) {
		handler(string(msg.Data))
	})
	return err
}

func (c *Client) Close() {
	if c.conn != nil {
		c.conn.Close()
	}
}

func buildTLSConfig(cfg Config) (*tls.Config, error) {
	cert, err := tls.LoadX509KeyPair(cfg.ClientCertificatePath, cfg.ClientPrivateKeyPath)
	if err != nil {
		return nil, fmt.Errorf("failed to load client certificate: %w", err)
	}

	caCert, err := os.ReadFile(cfg.ServerCAPath)
	if err != nil {
		return nil, fmt.Errorf("failed to read CA certificate: %w", err)
	}

	caCertPool := x509.NewCertPool()
	if !caCertPool.AppendCertsFromPEM(caCert) {
		return nil, fmt.Errorf("failed to parse CA certificate")
	}

	return &tls.Config{
		Certificates: []tls.Certificate{cert},
		RootCAs:      caCertPool,
		MinVersion:   tls.VersionTLS12,
	}, nil
}
