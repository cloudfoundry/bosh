package pluginlib_test

import (
	"bufio"
	"context"
	"net"
	"time"

	"github.com/cloudfoundry/bosh/src/bosh-monitor/cmd/plugins/pluginlib"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("TCPWriter", func() {
	var (
		ln    net.Listener
		conns chan net.Conn
		cmds  chan *pluginlib.Command
		ctx   context.Context
	)

	BeforeEach(func() {
		var err error
		ln, err = net.Listen("tcp", "127.0.0.1:0")
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(func() { ln.Close() })
		conns = make(chan net.Conn, 10)
		go func() {
			for {
				conn, err := ln.Accept()
				if err != nil {
					return
				}
				conns <- conn
			}
		}()
		cmds = make(chan *pluginlib.Command, 100)
		var cancel context.CancelFunc
		ctx, cancel = context.WithCancel(context.Background())
		DeferCleanup(cancel)
	})

	connected := func(w *pluginlib.TCPWriter, line string) *bufio.Reader {
		var conn net.Conn
		Eventually(conns).Should(Receive(&conn))
		DeferCleanup(func() { conn.Close() })
		reader := bufio.NewReader(conn)
		Eventually(func() string {
			w.Write([]byte(line))
			_ = conn.SetReadDeadline(time.Now().Add(50 * time.Millisecond))
			got, _ := reader.ReadString('\n')
			return got
		}).Should(Equal(line))
		return reader
	}

	It("sends every write over one connection", func() {
		w := pluginlib.NewTCPWriter(ctx, cmds, "test", ln.Addr().String(), 35)
		reader := connected(w, "first\n")

		w.Write([]byte("second\n"))

		Expect(reader.ReadString('\n')).To(Equal("second\n"))
		Consistently(conns).ShouldNot(Receive())
	})

	It("reconnects after the connection is lost", func() {
		w := pluginlib.NewTCPWriter(ctx, cmds, "test", ln.Addr().String(), 35)
		var first net.Conn
		Eventually(conns).Should(Receive(&first))
		first.Close()

		Eventually(func() bool {
			w.Write([]byte("lost\n"))
			return len(conns) > 0
		}).Should(BeTrue())
		connected(w, "after\n")
	})

	It("gives up once max_retries reconnects in a row fail", func() {
		addr := ln.Addr().String()
		ln.Close()

		pluginlib.NewTCPWriter(ctx, cmds, "test", addr, 1)

		Eventually(cmds, "5s").Should(Receive(HaveField("Message", ContainSubstring("test-failed-to-reconnect after 1 retries"))))
	})

	It("closes the connection when the context ends", func() {
		cancelable, cancel := context.WithCancel(ctx)
		pluginlib.NewTCPWriter(cancelable, cmds, "test", ln.Addr().String(), 35)
		var conn net.Conn
		Eventually(conns).Should(Receive(&conn))

		cancel()

		Eventually(func() error {
			_, err := conn.Read(make([]byte, 1))
			return err
		}).Should(HaveOccurred())
	})
})
