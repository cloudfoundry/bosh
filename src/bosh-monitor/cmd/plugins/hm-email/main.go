package main

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"net"
	"net/smtp"
	"strings"
	"sync"
	"time"

	"github.com/cloudfoundry/bosh/src/bosh-monitor/cmd/plugins/pluginlib"
)

type emailOptions struct {
	Recipients []string               `json:"recipients"`
	SMTP       map[string]interface{} `json:"smtp"`
	Interval   float64                `json:"interval"`
}

func main() { pluginlib.Run(runEmail) }

func runEmail(ctx context.Context, rawOpts json.RawMessage, events <-chan *pluginlib.EventEnvelope, cmds chan<- *pluginlib.Command) error {
	var opts emailOptions
	if err := json.Unmarshal(rawOpts, &opts); err != nil {
		return fmt.Errorf("invalid options: %w", err)
	}

	if len(opts.Recipients) == 0 {
		return fmt.Errorf("recipients required")
	}
	if opts.SMTP == nil {
		return fmt.Errorf("smtp options required")
	}

	interval := 10.0
	if opts.Interval > 0 {
		interval = opts.Interval
	}

	var mu sync.Mutex
	queues := make(map[string][]string)

	go func() {
		ticker := time.NewTicker(time.Duration(interval * float64(time.Second)))
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				pluginlib.SendCommand(ctx, cmds, pluginlib.LogCommand("info", "Processing queues..."))
				mu.Lock()
				for kind, queue := range queues {
					if len(queue) == 0 {
						continue
					}
					noun := kind + "s"
					if len(queue) == 1 {
						noun = kind
					}
					subject := fmt.Sprintf("%d %s from BOSH Health Monitor", len(queue), noun)
					body := strings.Join(queue, "\n") + "\n"
					queues[kind] = nil

					go func(subj, bod string) {
						if err := sendEmail(opts, subj, bod); err != nil {
							pluginlib.SendCommand(ctx, cmds, pluginlib.LogCommand("error", fmt.Sprintf("Failed to send email: %v", err)))
						} else {
							pluginlib.SendCommand(ctx, cmds, pluginlib.LogCommand("debug", "Email sent"))
						}
					}(subject, body)
				}
				mu.Unlock()
			}
		}
	}()

	cmds <- pluginlib.LogCommand("info", "Email plugin is running...")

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
			text := env.Event.PlainText()
			mu.Lock()
			queues[env.Event.Kind] = append(queues[env.Event.Kind], text)
			mu.Unlock()
		}
	}
}

// tls means STARTTLS, not implicit TLS, so submission port 587 works.
func sendEmail(opts emailOptions, subject, body string) error {
	host, _ := opts.SMTP["host"].(string)
	port := fmt.Sprintf("%v", opts.SMTP["port"])
	from, _ := opts.SMTP["from"].(string)
	useTLS, _ := opts.SMTP["tls"].(bool)

	headers := fmt.Sprintf("From: %s\r\nTo: %s\r\nSubject: %s\r\nDate: %s\r\nContent-Type: text/plain; charset=\"iso-8859-1\"\r\n\r\n",
		from, strings.Join(opts.Recipients, ", "), subject, time.Now().Format("Mon, 2 Jan 2006 15:04:05 -0700"))
	msg := headers + body

	conn, err := net.DialTimeout("tcp", net.JoinHostPort(host, port), 30*time.Second)
	if err != nil {
		return err
	}
	_ = conn.SetDeadline(time.Now().Add(60 * time.Second))
	c, err := smtp.NewClient(conn, host)
	if err != nil {
		_ = conn.Close()
		return err
	}
	defer func() { _ = c.Close() }()

	if domain, _ := opts.SMTP["domain"].(string); domain != "" {
		if err := c.Hello(domain); err != nil {
			return err
		}
	}

	if useTLS {
		if err := c.StartTLS(&tls.Config{ServerName: host}); err != nil {
			return err
		}
	}

	if auth := smtpAuth(opts); auth != nil {
		if err := c.Auth(auth); err != nil {
			return err
		}
	}

	if err := c.Mail(from); err != nil {
		return err
	}
	for _, r := range opts.Recipients {
		if err := c.Rcpt(r); err != nil {
			return err
		}
	}
	w, err := c.Data()
	if err != nil {
		return err
	}
	if _, err := w.Write([]byte(msg)); err != nil {
		return err
	}
	if err := w.Close(); err != nil {
		return err
	}
	return c.Quit()
}

func smtpAuth(opts emailOptions) smtp.Auth {
	authType, _ := opts.SMTP["auth"].(string)
	user, _ := opts.SMTP["user"].(string)
	password, _ := opts.SMTP["password"].(string)
	if authType == "" || user == "" {
		return nil
	}
	switch strings.ToLower(authType) {
	case "cram_md5", "cram-md5":
		return smtp.CRAMMD5Auth(user, password)
	case "login":
		return credentials{mechanism: "LOGIN", user: user, password: password}
	default:
		return credentials{mechanism: "PLAIN", user: user, password: password}
	}
}

// credentials implements PLAIN and LOGIN without smtp.PlainAuth's refusal
// to authenticate over plaintext, which Ruby's Net::SMTP allows.
type credentials struct{ mechanism, user, password string }

func (c credentials) Start(*smtp.ServerInfo) (string, []byte, error) {
	if c.mechanism == "LOGIN" {
		return "LOGIN", nil, nil
	}
	return "PLAIN", []byte("\x00" + c.user + "\x00" + c.password), nil
}

func (c credentials) Next(fromServer []byte, more bool) ([]byte, error) {
	if !more {
		return nil, nil
	}
	if strings.HasPrefix(strings.ToLower(string(fromServer)), "user") {
		return []byte(c.user), nil
	}
	return []byte(c.password), nil
}
