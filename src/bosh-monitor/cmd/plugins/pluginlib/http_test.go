package pluginlib_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"time"

	"github.com/cloudfoundry/bosh/src/bosh-monitor/cmd/plugins/pluginlib"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("SendRequest", func() {
	var (
		cmds   chan *pluginlib.Command
		client *http.Client
	)

	BeforeEach(func() {
		cmds = make(chan *pluginlib.Command, 10)
		client = &http.Client{Timeout: time.Second}
	})

	request := func(url string) *http.Request {
		req, err := http.NewRequest(http.MethodPost, url, strings.NewReader("payload"))
		Expect(err).NotTo(HaveOccurred())
		return req
	}

	It("sends the request and logs nothing on success", func() {
		bodies := make(chan string, 1)
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			b, _ := io.ReadAll(r.Body)
			bodies <- string(b)
			_, _ = w.Write([]byte("ok"))
		}))
		DeferCleanup(server.Close)

		pluginlib.SendRequest(context.Background(), client, cmds, request(server.URL), "Could not send")

		Expect(bodies).To(Receive(Equal("payload")))
		Expect(cmds).NotTo(Receive())
	})

	It("logs a non-2xx response", func() {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, "nope", http.StatusForbidden)
		}))
		DeferCleanup(server.Close)

		pluginlib.SendRequest(context.Background(), client, cmds, request(server.URL), "Could not send")

		var cmd *pluginlib.Command
		Expect(cmds).To(Receive(&cmd))
		Expect(cmd.Level).To(Equal("error"))
		Expect(cmd.Message).To(Equal("Could not send: 403 Forbidden"))
	})

	It("logs a failed request", func() {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
		server.Close()

		pluginlib.SendRequest(context.Background(), client, cmds, request(server.URL), "Could not send")

		var cmd *pluginlib.Command
		Expect(cmds).To(Receive(&cmd))
		Expect(cmd.Level).To(Equal("error"))
		Expect(cmd.Message).To(HavePrefix("Could not send: "))
	})

	It("gives up when the context ends", func() {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			<-r.Context().Done()
		}))
		DeferCleanup(server.Close)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		unbuffered := make(chan *pluginlib.Command)

		done := make(chan struct{})
		go func() {
			pluginlib.SendRequest(ctx, client, unbuffered, request(server.URL), "Could not send")
			close(done)
		}()

		Eventually(done).Should(BeClosed())
	})
})
