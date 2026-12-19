package director_test

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"time"

	"github.com/cloudfoundry/bosh/src/bosh-monitor/pkg/director"
	"github.com/cloudfoundry/bosh/src/bosh-monitor/pkg/events"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Director Client", func() {
	var (
		server *httptest.Server
		client *director.Client
		logger *slog.Logger
	)

	BeforeEach(func() {
		logger = slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelError}))
	})

	AfterEach(func() {
		if server != nil {
			server.Close()
		}
	})

	Describe("Deployments", func() {
		It("fetches deployments from director", func() {
			server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/info":
					json.NewEncoder(w).Encode(map[string]interface{}{
						"user_authentication": map[string]interface{}{
							"type": "basic",
						},
					})
				case "/deployments":
					json.NewEncoder(w).Encode([]map[string]interface{}{
						{"name": "dep-1"},
						{"name": "dep-2"},
					})
				}
			}))

			client = director.NewClient(director.Config{
				Endpoint: server.URL,
				User:     "admin",
				Password: "admin",
			}, logger)

			deployments, err := client.Deployments()
			Expect(err).NotTo(HaveOccurred())
			Expect(deployments).To(HaveLen(2))
			Expect(deployments[0].Name).To(Equal("dep-1"))
		})

		It("returns error on non-200 response", func() {
			server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/info":
					json.NewEncoder(w).Encode(map[string]interface{}{
						"user_authentication": map[string]interface{}{"type": "basic"},
					})
				default:
					w.WriteHeader(500)
					w.Write([]byte("error"))
				}
			}))

			client = director.NewClient(director.Config{
				Endpoint: server.URL,
				User:     "admin",
				Password: "admin",
			}, logger)

			_, err := client.Deployments()
			Expect(err).To(HaveOccurred())
		})
	})

	Describe("GetDeploymentInstances", func() {
		It("fetches instances for a deployment", func() {
			server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/info":
					json.NewEncoder(w).Encode(map[string]interface{}{
						"user_authentication": map[string]interface{}{"type": "basic"},
					})
				case "/deployments/dep-1/instances":
					json.NewEncoder(w).Encode([]map[string]interface{}{
						{"id": "inst-1", "agent_id": "agent-1", "job": "web"},
					})
				}
			}))

			client = director.NewClient(director.Config{
				Endpoint: server.URL,
				User:     "admin",
				Password: "admin",
			}, logger)

			instances, err := client.GetDeploymentInstances("dep-1")
			Expect(err).NotTo(HaveOccurred())
			Expect(instances).To(HaveLen(1))
			Expect(instances[0].ID).To(Equal("inst-1"))
		})

		It("escapes the deployment name in the path", func() {
			var requested string
			server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/info" {
					json.NewEncoder(w).Encode(map[string]interface{}{"user_authentication": map[string]interface{}{"type": "basic"}})
					return
				}
				requested = r.URL.EscapedPath()
				w.Write([]byte("[]"))
			}))
			client = director.NewClient(director.Config{Endpoint: server.URL, User: "admin", Password: "admin"}, logger)

			_, err := client.GetDeploymentInstances("dep/1?x")
			Expect(err).NotTo(HaveOccurred())
			Expect(requested).To(Equal("/deployments/dep%2F1%3Fx/instances"))
		})
	})

	Describe("ResurrectionConfig", func() {
		It("fetches resurrection config", func() {
			server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/info":
					json.NewEncoder(w).Encode(map[string]interface{}{
						"user_authentication": map[string]interface{}{"type": "basic"},
					})
				case "/configs":
					json.NewEncoder(w).Encode([]map[string]interface{}{
						{"content": "rules:\n  - enabled: true\n"},
					})
				}
			}))

			client = director.NewClient(director.Config{
				Endpoint: server.URL,
				User:     "admin",
				Password: "admin",
			}, logger)

			configs, err := client.ResurrectionConfig()
			Expect(err).NotTo(HaveOccurred())
			Expect(configs).To(HaveLen(1))
		})
	})

	Describe("Info", func() {
		It("fetches director info without auth", func() {
			server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				Expect(r.Header.Get("Authorization")).To(BeEmpty())
				json.NewEncoder(w).Encode(map[string]interface{}{
					"name": "test-director",
					"user_authentication": map[string]interface{}{
						"type": "basic",
					},
				})
			}))

			client = director.NewClient(director.Config{
				Endpoint: server.URL,
			}, logger)

			info, err := client.Info()
			Expect(err).NotTo(HaveOccurred())
			Expect(info["name"]).To(Equal("test-director"))
		})
	})

	Describe("ScanAndFixQueued", func() {
		var tasksStatus int
		var tasksBody string

		BeforeEach(func() {
			tasksStatus = 200
			tasksBody = `[]`
		})

		JustBeforeEach(func() {
			server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/info":
					json.NewEncoder(w).Encode(map[string]interface{}{
						"user_authentication": map[string]interface{}{"type": "basic"},
					})
				case "/tasks":
					Expect(r.Header.Get("Authorization")).NotTo(BeEmpty())
					Expect(r.URL.Query().Get("deployment")).To(Equal("dep-1"))
					Expect(r.URL.Query().Get("state")).To(Equal("queued,processing"))
					Expect(r.URL.Query().Get("verbose")).To(Equal("2"))
					w.WriteHeader(tasksStatus)
					w.Write([]byte(tasksBody))
				}
			}))
			client = director.NewClient(director.Config{Endpoint: server.URL, User: "admin", Password: "admin"}, logger)
		})

		It("is false when no scan and fix task is queued or processing", func() {
			tasksBody = `[{"description": "create deployment"}]`
			Expect(client.ScanAndFixQueued("dep-1")).To(BeFalse())
		})

		It("is true when a scan and fix task is queued or processing", func() {
			tasksBody = `[{"description": "create deployment"}, {"description": "scan and fix"}]`
			Expect(client.ScanAndFixQueued("dep-1")).To(BeTrue())
		})

		It("is true when the director does not list the tasks", func() {
			tasksStatus = 500
			Expect(client.ScanAndFixQueued("dep-1")).To(BeTrue())
		})

		It("returns an error when the tasks cannot be parsed", func() {
			tasksBody = `not json`
			_, err := client.ScanAndFixQueued("dep-1")
			Expect(err).To(HaveOccurred())
		})
	})

	Describe("ScanAndFix", func() {
		var status int

		JustBeforeEach(func() {
			server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/info":
					json.NewEncoder(w).Encode(map[string]interface{}{
						"user_authentication": map[string]interface{}{"type": "basic"},
					})
				case "/deployments/dep-1/scan_and_fix", "/deployments/dep/1/scan_and_fix":
					Expect(r.URL.EscapedPath()).NotTo(ContainSubstring("dep/1"))
					Expect(r.Method).To(Equal("PUT"))
					Expect(r.Header.Get("Authorization")).NotTo(BeEmpty())
					Expect(r.Header.Get("Content-Type")).To(Equal("application/json"))
					var body map[string]interface{}
					Expect(json.NewDecoder(r.Body).Decode(&body)).To(Succeed())
					Expect(body).To(Equal(map[string]interface{}{"jobs": map[string]interface{}{"web": []interface{}{"inst-1"}}}))
					w.WriteHeader(status)
				}
			}))
			client = director.NewClient(director.Config{Endpoint: server.URL, User: "admin", Password: "admin"}, logger)
		})

		It("succeeds when the director redirects to the task", func() {
			status = 302
			Expect(client.ScanAndFix("dep-1", map[string][]string{"web": {"inst-1"}})).To(Succeed())
		})

		It("returns an error when the director rejects the request", func() {
			status = 500
			Expect(client.ScanAndFix("dep-1", map[string][]string{"web": {"inst-1"}})).NotTo(Succeed())
		})

		It("escapes the deployment name in the path", func() {
			status = 302
			Expect(client.ScanAndFix("dep/1", map[string][]string{"web": {"inst-1"}})).To(Succeed())
		})
	})

	Describe("CreateAlertEvent", func() {
		var (
			status int
			body   map[string]interface{}
		)

		JustBeforeEach(func() {
			body = nil
			server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/info":
					json.NewEncoder(w).Encode(map[string]interface{}{
						"user_authentication": map[string]interface{}{"type": "basic"},
					})
				case "/events":
					Expect(r.Method).To(Equal("POST"))
					Expect(r.Header.Get("Authorization")).NotTo(BeEmpty())
					Expect(r.Header.Get("Content-Type")).To(Equal("application/json"))
					Expect(json.NewDecoder(r.Body).Decode(&body)).To(Succeed())
					w.WriteHeader(status)
				}
			}))
			client = director.NewClient(director.Config{Endpoint: server.URL, User: "admin", Password: "admin"}, logger)
		})

		BeforeEach(func() {
			status = 200
		})

		It("posts the alert as a director event", func() {
			alert := events.NewAlertFromData(events.AlertData{
				ID: "alert-1", Severity: 2, Title: "disk full", Summary: "too much", Source: "src",
				Deployment: "mycloud", Job: "web", InstanceID: "inst-1", CreatedAt: time.Unix(1700000000, 0),
			})
			Expect(client.CreateAlertEvent(alert)).To(Succeed())
			Expect(body).To(Equal(map[string]interface{}{
				"timestamp":   "1700000000",
				"action":      "create",
				"object_type": "alert",
				"object_name": "alert-1",
				"deployment":  "mycloud",
				"instance":    "web/inst-1",
				"context":     map[string]interface{}{"message": "disk full. " + alert.String()},
			}))
		})

		It("omits the instance unless both job and instance id are known", func() {
			alert := events.NewAlertFromData(events.AlertData{ID: "a", Severity: 2, Title: "t", Job: "web", CreatedAt: time.Now()})
			Expect(client.CreateAlertEvent(alert)).To(Succeed())
			Expect(body).To(HaveKeyWithValue("instance", BeNil()))
		})

		It("returns an error when the director rejects the event", func() {
			status = 500
			alert := events.NewAlertFromData(events.AlertData{ID: "a", Severity: 2, Title: "t", CreatedAt: time.Now()})
			Expect(client.CreateAlertEvent(alert)).NotTo(Succeed())
		})
	})
})

var _ = Describe("AuthProvider", func() {
	Describe("Basic Auth", func() {
		It("returns basic auth header", func() {
			logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelError}))
			authInfo := map[string]interface{}{
				"user_authentication": map[string]interface{}{
					"type": "basic",
				},
			}
			config := director.Config{
				User:     "admin",
				Password: "secret",
			}
			provider := director.NewAuthProvider(authInfo, config, logger)
			header := provider.AuthHeader()
			Expect(header).To(HavePrefix("Basic "))
		})
	})
})

var _ = Describe("TLS verification when talking to the director", func() {
	var (
		server *httptest.Server
		logger *slog.Logger
		tmpDir string
	)

	BeforeEach(func() {
		logger = slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelError}))

		var err error
		tmpDir, err = os.MkdirTemp("", "hm-director-ca-test")
		Expect(err).NotTo(HaveOccurred())

		server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/info":
				json.NewEncoder(w).Encode(map[string]interface{}{
					"user_authentication": map[string]interface{}{"type": "basic"},
				})
			case "/deployments":
				json.NewEncoder(w).Encode([]map[string]interface{}{{"name": "dep-1"}})
			default:
				w.WriteHeader(404)
			}
		}))
	})

	AfterEach(func() {
		server.Close()
		Expect(os.RemoveAll(tmpDir)).To(Succeed())
	})

	writeServerCAToFile := func(filename string) string {
		path := filepath.Join(tmpDir, filename)
		certPEM := pem.EncodeToMemory(&pem.Block{
			Type:  "CERTIFICATE",
			Bytes: server.Certificate().Raw,
		})
		Expect(os.WriteFile(path, certPEM, 0600)).To(Succeed())
		return path
	}

	Context("when director_ca_cert points to the trusted CA file", func() {
		It("verifies the peer using the configured CA file", func() {
			caFile := writeServerCAToFile("director-ca.pem")

			client := director.NewClient(director.Config{
				Endpoint:       server.URL,
				User:           "admin",
				Password:       "admin",
				DirectorCACert: caFile,
			}, logger)

			deployments, err := client.Deployments()
			Expect(err).NotTo(HaveOccurred())
			Expect(deployments).To(HaveLen(1))
		})
	})

	Context("when director_ca_cert is not configured", func() {
		It("verifies the peer (rejects unknown self-signed certs)", func() {
			client := director.NewClient(director.Config{
				Endpoint:       server.URL,
				User:           "admin",
				Password:       "admin",
				DirectorCACert: "",
			}, logger)

			_, err := client.Deployments()
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(MatchRegexp("certificate|x509|tls"))
		})
	})

	Context("when director_ca_cert points to a non-existent file", func() {
		It("verifies the peer (rejects unknown self-signed certs)", func() {
			client := director.NewClient(director.Config{
				Endpoint:       server.URL,
				User:           "admin",
				Password:       "admin",
				DirectorCACert: filepath.Join(tmpDir, "no-such-file.pem"),
			}, logger)

			_, err := client.Deployments()
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(MatchRegexp("certificate|x509|tls"))
		})
	})

	Context("when director_ca_cert points to an empty file", func() {
		It("verifies the peer (rejects unknown self-signed certs)", func() {
			path := filepath.Join(tmpDir, "empty.pem")
			Expect(os.WriteFile(path, []byte("   \n"), 0600)).To(Succeed())

			client := director.NewClient(director.Config{
				Endpoint:       server.URL,
				User:           "admin",
				Password:       "admin",
				DirectorCACert: path,
			}, logger)

			_, err := client.Deployments()
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(MatchRegexp("certificate|x509|tls"))
		})
	})

	Context("when director_ca_cert points to a file with no usable PEM blocks", func() {
		It("verifies the peer using system default CAs (and rejects untrusted cert)", func() {
			path := filepath.Join(tmpDir, "garbage.pem")
			Expect(os.WriteFile(path, []byte("not-a-pem-block\n"), 0600)).To(Succeed())

			client := director.NewClient(director.Config{
				Endpoint:       server.URL,
				User:           "admin",
				Password:       "admin",
				DirectorCACert: path,
			}, logger)

			_, err := client.Deployments()
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(MatchRegexp("certificate|x509|tls"))
		})
	})

	Context("sanity check: server CA pool actually trusts the test server", func() {
		It("confirms the test fixture roots establish trust", func() {
			caFile := writeServerCAToFile("server-ca.pem")
			pemBytes, err := os.ReadFile(caFile)
			Expect(err).NotTo(HaveOccurred())

			pool := x509.NewCertPool()
			Expect(pool.AppendCertsFromPEM(pemBytes)).To(BeTrue())

			c := &http.Client{
				Transport: &http.Transport{
					TLSClientConfig: &tls.Config{RootCAs: pool},
				},
			}
			resp, err := c.Get(server.URL + "/info")
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.StatusCode).To(Equal(200))
			resp.Body.Close()
		})
	})
})
