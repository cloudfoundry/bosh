package pluginlib

import (
	"context"
	"fmt"
	"net"
	"sync"
	"time"
)

const (
	tcpBackoffCeiling = 9
	tcpWriteTimeout   = 10 * time.Second
)

// TCPWriter keeps one connection to a metrics endpoint, reconnecting in the
// background with Ruby's TcpConnection backoff. Writes made while it is
// disconnected are dropped, as Ruby does.
type TCPWriter struct {
	ctx        context.Context
	cmds       chan<- *Command
	name       string
	addr       string
	maxRetries int

	mu   sync.Mutex
	conn net.Conn
}

// NewTCPWriter starts connecting to addr. maxRetries bounds consecutive
// failed reconnects (-1 for unlimited); once exceeded the writer stops
// trying for the life of the plugin.
func NewTCPWriter(ctx context.Context, cmds chan<- *Command, name, addr string, maxRetries int) *TCPWriter {
	w := &TCPWriter{ctx: ctx, cmds: cmds, name: name, addr: addr, maxRetries: maxRetries}
	go w.connect()
	context.AfterFunc(ctx, func() {
		w.mu.Lock()
		defer w.mu.Unlock()
		if w.conn != nil {
			w.conn.Close()
		}
	})
	return w
}

func (w *TCPWriter) Write(data []byte) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.conn == nil {
		return
	}
	_ = w.conn.SetWriteDeadline(time.Now().Add(tcpWriteTimeout))
	if _, err := w.conn.Write(data); err != nil {
		w.conn.Close()
		w.conn = nil
		w.log("warn", fmt.Sprintf("%s-connection-lost: %v", w.name, err))
		go w.connect()
	}
}

func (w *TCPWriter) connect() {
	var dialer net.Dialer
	for retries := 0; ; {
		conn, err := dialer.DialContext(w.ctx, "tcp", w.addr)
		if err == nil {
			w.mu.Lock()
			if w.ctx.Err() != nil {
				conn.Close()
			} else {
				w.conn = conn
			}
			w.mu.Unlock()
			w.log("info", w.name+"-connected")
			return
		}
		if w.ctx.Err() != nil {
			return
		}
		retryIn := time.Duration(1<<min(retries, tcpBackoffCeiling)-1) * time.Second
		retries++
		if w.maxRetries > -1 && retries > w.maxRetries {
			w.log("error", fmt.Sprintf("%s-failed-to-reconnect after %d retries: %v", w.name, w.maxRetries, err))
			return
		}
		if retries > 1 {
			w.log("info", fmt.Sprintf("%s-failed-to-reconnect, will try again in %s...", w.name, retryIn))
		}
		select {
		case <-time.After(retryIn):
		case <-w.ctx.Done():
			return
		}
	}
}

func (w *TCPWriter) log(level, message string) {
	SendCommand(w.ctx, w.cmds, LogCommand(level, message))
}
