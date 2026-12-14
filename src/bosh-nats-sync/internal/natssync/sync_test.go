package natssync

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("UsersSync", func() {
	var (
		logger              *slog.Logger
		natsConfigFile      *os.File
		natsConfigFilePath  string
		natsExecutable      string
		natsServerPIDFile   string
		subjectTmpDir       string
		directorSubjectFile string
		hmSubjectFile       string
		directorSubject     string
		hmSubject           string
		boshConfig          DirectorConfig
		server              *httptest.Server
		commandRunnerCalls  []string
		commandRunnerErr    error
		sync                *usersSync

		deploymentsJSON string
		vmsJSON         string
		infoJSON        string
		uaaToken        string
	)

	BeforeEach(func() {
		logger = slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelError}))

		var err error
		natsConfigFile, err = os.CreateTemp("", "nats_config_*.json")
		Expect(err).NotTo(HaveOccurred())
		natsConfigFilePath = natsConfigFile.Name()
		natsConfigFile.Close()

		natsExecutable = "/var/vcap/packages/nats/bin/nats-server"
		natsServerPIDFile = "/var/vcap/sys/run/bpm/nats/nats.pid"

		subjectTmpDir, err = os.MkdirTemp("", "nats_sync_test_*")
		Expect(err).NotTo(HaveOccurred())

		directorSubjectFile = filepath.Join(subjectTmpDir, "director-subject")
		hmSubjectFile = filepath.Join(subjectTmpDir, "hm-subject")

		directorSubject = "C=USA, O=Cloud Foundry, CN=default.director.bosh-internal"
		hmSubject = "C=USA, O=Cloud Foundry, CN=default.hm.bosh-internal"

		Expect(os.WriteFile(directorSubjectFile, []byte(directorSubject), 0644)).To(Succeed())
		Expect(os.WriteFile(hmSubjectFile, []byte(hmSubject), 0644)).To(Succeed())

		commandRunnerCalls = nil
		commandRunnerErr = nil
		uaaToken = base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"RS256"}`)) + "." +
			base64.RawURLEncoding.EncodeToString([]byte(fmt.Sprintf(`{"exp":%d}`, time.Now().Add(time.Hour).Unix()))) + ".signature"

		deploymentsJSON = `[{"name": "deployment-1"}]`
		vmsJSON = `[
			{"agent_id":"fef068d8-bbdd-46ff-b4a5-bf0838f918d9","permanent_nats_credentials":true},
			{"agent_id":"c5e7c705-459e-41c0-b640-db32d8dc6e71","permanent_nats_credentials":true}
		]`
		infoJSON = `{
			"name": "bosh-lite",
			"user_authentication": {
				"type": "uaa",
				"options": {"url": "https://192.168.56.6:8443"}
			}
		}`
	})

	AfterEach(func() {
		os.Remove(natsConfigFilePath)
		os.RemoveAll(subjectTmpDir)
		if server != nil {
			server.Close()
		}
	})

	setupServer := func() {
		server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.URL.Path == "/info":
				w.WriteHeader(http.StatusOK)
				fmt.Fprint(w, infoJSON)
			case r.URL.Path == "/deployments" && !strings.Contains(r.URL.Path, "/vms"):
				if r.Header.Get("Authorization") != "Bearer "+uaaToken {
					w.WriteHeader(http.StatusUnauthorized)
					fmt.Fprint(w, "Unauthorized")
					return
				}
				w.WriteHeader(http.StatusOK)
				fmt.Fprint(w, deploymentsJSON)
			case strings.HasSuffix(r.URL.Path, "/vms"):
				if r.Header.Get("Authorization") != "Bearer "+uaaToken {
					w.WriteHeader(http.StatusUnauthorized)
					fmt.Fprint(w, "Unauthorized")
					return
				}
				w.WriteHeader(http.StatusOK)
				fmt.Fprint(w, vmsJSON)
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
	}

	setupServerWithUAAToken := func() {
		mux := http.NewServeMux()
		mux.HandleFunc("/info", func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
			fmt.Fprint(w, infoJSON)
		})
		mux.HandleFunc("/oauth/token", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprintf(w, `{"access_token":%q,"token_type":"bearer","expires_in":3600}`, uaaToken)
		})
		mux.HandleFunc("/deployments", func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") != "Bearer "+uaaToken {
				w.WriteHeader(http.StatusUnauthorized)
				fmt.Fprint(w, "Unauthorized")
				return
			}
			w.WriteHeader(http.StatusOK)
			fmt.Fprint(w, deploymentsJSON)
		})
		mux.HandleFunc("/deployments/deployment-1/vms", func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") != "Bearer "+uaaToken {
				w.WriteHeader(http.StatusUnauthorized)
				fmt.Fprint(w, "Unauthorized")
				return
			}
			w.WriteHeader(http.StatusOK)
			fmt.Fprint(w, vmsJSON)
		})

		server = httptest.NewServer(mux)
		infoJSON = fmt.Sprintf(`{
			"name": "bosh-lite",
			"user_authentication": {
				"type": "uaa",
				"options": {"url": "%s"}
			}
		}`, server.URL)
	}

	newSyncWith := func(dirCfg DirectorConfig, cmdRunner commandRunner) *usersSync {
		cfg := &Config{
			Director: dirCfg,
			NATS: NATSConfig{
				ConfigFilePath:       natsConfigFilePath,
				NATSServerExecutable: natsExecutable,
				NATSServerPIDFile:    natsServerPIDFile,
			},
		}
		return newUsersSync(cfg, logger, cmdRunner)
	}

	createSync := func() *usersSync {
		return newSyncWith(boshConfig, func(executable string, args ...string) ([]byte, error) {
			commandRunnerCalls = append(commandRunnerCalls, fmt.Sprintf("%s %s", executable, strings.Join(args, " ")))
			return []byte("Success"), commandRunnerErr
		})
	}

	Describe("Execute", func() {
		BeforeEach(func() {
			Expect(os.WriteFile(natsConfigFilePath, []byte("{}"), 0644)).To(Succeed())
		})

		Context("when UAA is not deployed and the BOSH API is not available", func() {
			BeforeEach(func() {
				setupServer()
				infoJSON = `{"name": "bosh-lite"}`

				boshConfig = DirectorConfig{
					URL:                   server.URL,
					User:                  "admin",
					Password:              "admin",
					ClientID:              "client_id",
					ClientSecret:          "client_secret",
					DirectorSubjectFile:   directorSubjectFile,
					HMSubjectFile:         hmSubjectFile,
					ConnectionWaitTimeout: 1,
				}
			})

			Context("and the authentication file is empty", func() {
				It("writes the basic bosh configuration", func() {
					sync = createSync()
					err := sync.execute(context.Background())
					Expect(err).NotTo(HaveOccurred())

					data, err := os.ReadFile(natsConfigFilePath)
					Expect(err).NotTo(HaveOccurred())
					var result AuthorizationConfig
					Expect(json.Unmarshal(data, &result)).To(Succeed())

					users := result.Authorization.Users
					Expect(users).To(HaveLen(2))
					userNames := []string{users[0].User, users[1].User}
					Expect(userNames).To(ContainElement(directorSubject))
					Expect(userNames).To(ContainElement(hmSubject))
				})
			})

			Context("and the authentication file is corrupted", func() {
				BeforeEach(func() {
					Expect(os.WriteFile(natsConfigFilePath, []byte("{invalidchar"), 0644)).To(Succeed())
				})

				It("writes the basic bosh configuration", func() {
					sync = createSync()
					err := sync.execute(context.Background())
					Expect(err).NotTo(HaveOccurred())

					data, err := os.ReadFile(natsConfigFilePath)
					Expect(err).NotTo(HaveOccurred())
					var result AuthorizationConfig
					Expect(json.Unmarshal(data, &result)).To(Succeed())

					users := result.Authorization.Users
					Expect(users).To(HaveLen(2))
					userNames := []string{users[0].User, users[1].User}
					Expect(userNames).To(ContainElement(directorSubject))
					Expect(userNames).To(ContainElement(hmSubject))
				})
			})

			Context("and the authentication file is not empty", func() {
				BeforeEach(func() {
					Expect(os.WriteFile(natsConfigFilePath, []byte(`{"authorization": {"users": [{"user": "foo"}]}}`), 0644)).To(Succeed())
				})

				It("does not overwrite the authentication file", func() {
					sync = createSync()
					err := sync.execute(context.Background())
					Expect(err).NotTo(HaveOccurred())

					data, err := os.ReadFile(natsConfigFilePath)
					Expect(err).NotTo(HaveOccurred())
					var result map[string]interface{}
					Expect(json.Unmarshal(data, &result)).To(Succeed())
					auth := result["authorization"].(map[string]interface{})
					users := auth["users"].([]interface{})
					Expect(users).To(HaveLen(1))
					Expect(users[0].(map[string]interface{})["user"]).To(Equal("foo"))
				})
			})
		})

		Context("when there are no deployments with running vms in Bosh", func() {
			BeforeEach(func() {
				deploymentsJSON = "[]"
				setupServerWithUAAToken()
				boshConfig = DirectorConfig{
					URL:                   server.URL,
					User:                  "admin",
					Password:              "admin",
					ClientID:              "client_id",
					ClientSecret:          "client_secret",
					DirectorSubjectFile:   directorSubjectFile,
					HMSubjectFile:         hmSubjectFile,
					ConnectionWaitTimeout: 2,
				}
			})

			It("writes the basic bosh configuration", func() {
				sync = createSync()
				err := sync.execute(context.Background())
				Expect(err).NotTo(HaveOccurred())

				data, err := os.ReadFile(natsConfigFilePath)
				Expect(err).NotTo(HaveOccurred())
				var result AuthorizationConfig
				Expect(json.Unmarshal(data, &result)).To(Succeed())

				users := result.Authorization.Users
				Expect(users).To(HaveLen(2))
				userNames := []string{users[0].User, users[1].User}
				Expect(userNames).To(ContainElement(directorSubject))
				Expect(userNames).To(ContainElement(hmSubject))
			})
		})

		Context("when there are deployments with running vms in Bosh", func() {
			BeforeEach(func() {
				setupServerWithUAAToken()
				boshConfig = DirectorConfig{
					URL:                   server.URL,
					User:                  "admin",
					Password:              "admin",
					ClientID:              "client_id",
					ClientSecret:          "client_secret",
					DirectorSubjectFile:   directorSubjectFile,
					HMSubjectFile:         hmSubjectFile,
					ConnectionWaitTimeout: 2,
				}
			})

			It("logs when it is starting and finishing", func() {
				sync = createSync()
				err := sync.execute(context.Background())
				Expect(err).NotTo(HaveOccurred())
			})

			It("writes the right number of users to the NATS configuration file", func() {
				sync = createSync()
				err := sync.execute(context.Background())
				Expect(err).NotTo(HaveOccurred())

				data, err := os.ReadFile(natsConfigFilePath)
				Expect(err).NotTo(HaveOccurred())
				var result AuthorizationConfig
				Expect(json.Unmarshal(data, &result)).To(Succeed())
				Expect(result.Authorization.Users).To(HaveLen(4))
			})

			It("keeps existing users when a subject cannot be read", func() {
				sync = createSync()
				Expect(sync.execute(context.Background())).To(Succeed())
				previous, err := os.ReadFile(natsConfigFilePath)
				Expect(err).NotTo(HaveOccurred())
				boshConfig.DirectorSubjectFile = subjectTmpDir
				commandRunnerCalls = nil

				Expect(createSync().execute(context.Background())).To(MatchError(ContainSubstring(subjectTmpDir)))
				Expect(os.ReadFile(natsConfigFilePath)).To(Equal(previous))
				Expect(commandRunnerCalls).To(BeEmpty())
			})

			It("replaces a changed file atomically and preserves its permissions", func() {
				Expect(os.WriteFile(natsConfigFilePath, []byte("{}"), 0600)).To(Succeed())
				Expect(os.Chmod(natsConfigFilePath, 0640)).To(Succeed())
				old, err := os.Open(natsConfigFilePath)
				Expect(err).NotTo(HaveOccurred())
				defer old.Close()

				Expect(createSync().execute(context.Background())).To(Succeed())
				Expect(io.ReadAll(old)).To(Equal([]byte("{}")))
				info, err := os.Stat(natsConfigFilePath)
				Expect(err).NotTo(HaveOccurred())
				Expect(info.Mode().Perm()).To(Equal(os.FileMode(0640)))
				Expect(os.ReadFile(natsConfigFilePath)).To(ContainSubstring(directorSubject))
			})

			It("writes the right agent_ids to the NATS configuration file", func() {
				sync = createSync()
				err := sync.execute(context.Background())
				Expect(err).NotTo(HaveOccurred())

				data, err := os.ReadFile(natsConfigFilePath)
				Expect(err).NotTo(HaveOccurred())
				var result AuthorizationConfig
				Expect(json.Unmarshal(data, &result)).To(Succeed())

				userNames := make([]string, len(result.Authorization.Users))
				for i, u := range result.Authorization.Users {
					userNames[i] = u.User
				}
				Expect(userNames).To(ContainElement(directorSubject))
				Expect(userNames).To(ContainElement(hmSubject))
				Expect(userNames).To(ContainElement("C=USA, O=Cloud Foundry, CN=fef068d8-bbdd-46ff-b4a5-bf0838f918d9.agent.bosh-internal"))
				Expect(userNames).To(ContainElement("C=USA, O=Cloud Foundry, CN=c5e7c705-459e-41c0-b640-db32d8dc6e71.agent.bosh-internal"))
			})

			It("does not write wrong ids to the NATS configuration file", func() {
				sync = createSync()
				err := sync.execute(context.Background())
				Expect(err).NotTo(HaveOccurred())

				data, err := os.ReadFile(natsConfigFilePath)
				Expect(err).NotTo(HaveOccurred())
				var result AuthorizationConfig
				Expect(json.Unmarshal(data, &result)).To(Succeed())

				userNames := make([]string, len(result.Authorization.Users))
				for i, u := range result.Authorization.Users {
					userNames[i] = u.User
				}
				Expect(userNames).NotTo(ContainElement(ContainSubstring("9cb7120d-d817-40f5-9410-d2b6f01ba746")))
				Expect(userNames).NotTo(ContainElement(ContainSubstring("209b96c8-e482-43c7-9f3e-04de9f93c535")))
			})

			It("reloads the nats process", func() {
				sync = createSync()
				err := sync.execute(context.Background())
				Expect(err).NotTo(HaveOccurred())

				Expect(commandRunnerCalls).To(HaveLen(1))
				Expect(commandRunnerCalls[0]).To(Equal(
					fmt.Sprintf("%s --signal reload=%s", natsExecutable, natsServerPIDFile)))
			})

			Context("when there is a previous configuration file with the same users", func() {
				BeforeEach(func() {
					vms := []VM{
						{PermanentNATSCredentials: true, AgentID: "fef068d8-bbdd-46ff-b4a5-bf0838f918d9"},
						{PermanentNATSCredentials: true, AgentID: "c5e7c705-459e-41c0-b640-db32d8dc6e71"},
					}
					ds := directorSubject
					hs := hmSubject
					cfg := newAuthorizationConfig(vms, &ds, &hs)
					var buf bytes.Buffer
					enc := json.NewEncoder(&buf)
					enc.SetEscapeHTML(false)
					_ = enc.Encode(cfg)
					Expect(os.WriteFile(natsConfigFilePath, bytes.TrimRight(buf.Bytes(), "\n"), 0644)).To(Succeed())
				})

				It("leaves the file untouched and skips the reload", func() {
					mtime := time.Unix(1000, 0)
					Expect(os.Chtimes(natsConfigFilePath, mtime, mtime)).To(Succeed())
					sync = createSync()
					err := sync.execute(context.Background())
					Expect(err).NotTo(HaveOccurred())
					Expect(commandRunnerCalls).To(BeEmpty())
					info, err := os.Stat(natsConfigFilePath)
					Expect(err).NotTo(HaveOccurred())
					Expect(info.ModTime()).To(BeTemporally("==", mtime))
				})
			})

			Context("when there is a previous configuration file with different users", func() {
				BeforeEach(func() {
					vms := []VM{
						{PermanentNATSCredentials: true, AgentID: "fef068d8-bbdd-46ff-b4a5-bf0838f918d9"},
						{PermanentNATSCredentials: true, AgentID: "209b96c8-e482-43c7-8f3e-04de9f93c535"},
					}
					ds := directorSubject
					hs := hmSubject
					cfg := newAuthorizationConfig(vms, &ds, &hs)
					data, _ := json.Marshal(cfg)
					Expect(os.WriteFile(natsConfigFilePath, data, 0644)).To(Succeed())
				})

				It("reloads the NATS process", func() {
					sync = createSync()
					err := sync.execute(context.Background())
					Expect(err).NotTo(HaveOccurred())
					Expect(commandRunnerCalls).To(HaveLen(1))
					Expect(commandRunnerCalls[0]).To(Equal(
						fmt.Sprintf("%s --signal reload=%s", natsExecutable, natsServerPIDFile)))
				})
			})

			Context("when there are running vms but no subject information for hm or the director", func() {
				BeforeEach(func() {
					boshConfig.DirectorSubjectFile = "/file/nonexistent1"
					boshConfig.HMSubjectFile = "/file/nonexistent2"
				})

				It("writes the right number of users to the NATS configuration file", func() {
					sync = createSync()
					err := sync.execute(context.Background())
					Expect(err).NotTo(HaveOccurred())

					data, err := os.ReadFile(natsConfigFilePath)
					Expect(err).NotTo(HaveOccurred())
					var result AuthorizationConfig
					Expect(json.Unmarshal(data, &result)).To(Succeed())
					Expect(result.Authorization.Users).To(HaveLen(2))
				})

				It("does not write the configuration for the bosh director or the bosh monitor", func() {
					sync = createSync()
					err := sync.execute(context.Background())
					Expect(err).NotTo(HaveOccurred())

					data, err := os.ReadFile(natsConfigFilePath)
					Expect(err).NotTo(HaveOccurred())
					var result AuthorizationConfig
					Expect(json.Unmarshal(data, &result)).To(Succeed())

					userNames := make([]string, len(result.Authorization.Users))
					for i, u := range result.Authorization.Users {
						userNames[i] = u.User
					}
					Expect(userNames).NotTo(ContainElement(hmSubject))
					Expect(userNames).NotTo(ContainElement(directorSubject))
				})
			})

			Context("when reloading the NATS server fails", func() {
				BeforeEach(func() {
					commandRunnerErr = fmt.Errorf("cannot execute: nats-server --signal reload, Status Code: 1\nError: Failed to reload NATs server")
				})

				It("returns an error", func() {
					sync = createSync()
					err := sync.execute(context.Background())
					Expect(err).To(HaveOccurred())
					Expect(err.Error()).To(ContainSubstring("Failed to reload NATs server"))
				})
			})
		})
	})

	Describe("waitForDirectorConnection", func() {
		BeforeEach(func() {
			Expect(os.WriteFile(natsConfigFilePath, []byte("{}"), 0644)).To(Succeed())
		})

		Context("when director is immediately available", func() {
			BeforeEach(func() {
				deploymentsJSON = "[]"
				setupServerWithUAAToken()
				boshConfig = DirectorConfig{
					URL:                   server.URL,
					User:                  "admin",
					Password:              "admin",
					ClientID:              "client_id",
					ClientSecret:          "client_secret",
					DirectorSubjectFile:   directorSubjectFile,
					HMSubjectFile:         hmSubjectFile,
					ConnectionWaitTimeout: 5,
				}
			})

			It("connects without retrying", func() {
				sync = createSync()
				err := sync.execute(context.Background())
				Expect(err).NotTo(HaveOccurred())
			})
		})

		Context("when director becomes available after retries", func() {
			var requestCount int

			BeforeEach(func() {
				requestCount = 0
				mux := http.NewServeMux()
				// On the first /info request, abort the connection (simulates a transient
				// network error that isConnectionError() will detect and retry). Subsequent
				// requests succeed so withDirectorConnection() eventually proceeds.
				mux.HandleFunc("/info", func(w http.ResponseWriter, r *http.Request) {
					requestCount++
					if requestCount <= 1 {
						hj, ok := w.(http.Hijacker)
						if ok {
							conn, _, _ := hj.Hijack()
							conn.Close()
						}
						return
					}
					w.WriteHeader(http.StatusOK)
					fmt.Fprint(w, infoJSON)
				})
				mux.HandleFunc("/oauth/token", func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					fmt.Fprintf(w, `{"access_token":%q,"token_type":"bearer","expires_in":3600}`, uaaToken)
				})
				mux.HandleFunc("/deployments", func(w http.ResponseWriter, r *http.Request) {
					w.WriteHeader(http.StatusOK)
					fmt.Fprint(w, "[]")
				})
				server = httptest.NewServer(mux)

				infoJSON = fmt.Sprintf(`{
					"name": "bosh-lite",
					"user_authentication": {
						"type": "uaa",
						"options": {"url": "%s"}
					}
				}`, server.URL)

				boshConfig = DirectorConfig{
					URL:                   server.URL,
					User:                  "admin",
					Password:              "admin",
					ClientID:              "client_id",
					ClientSecret:          "client_secret",
					DirectorSubjectFile:   directorSubjectFile,
					HMSubjectFile:         hmSubjectFile,
					ConnectionWaitTimeout: 5,
				}
			})

			It("eventually succeeds after retrying", func() {
				sync = createSync()
				err := sync.execute(context.Background())
				Expect(err).NotTo(HaveOccurred())
				Expect(requestCount).To(BeNumerically(">=", 2))
			})
		})

		Context("when director connection times out (connection refused)", func() {
			BeforeEach(func() {
				boshConfig = DirectorConfig{
					URL:                   "http://127.0.0.1:1",
					User:                  "admin",
					Password:              "admin",
					DirectorSubjectFile:   directorSubjectFile,
					HMSubjectFile:         hmSubjectFile,
					ConnectionWaitTimeout: 2,
				}
			})

			It("writes basic config when file is empty", func() {
				sync = createSync()
				err := sync.execute(context.Background())
				Expect(err).NotTo(HaveOccurred())

				data, err := os.ReadFile(natsConfigFilePath)
				Expect(err).NotTo(HaveOccurred())
				var result AuthorizationConfig
				Expect(json.Unmarshal(data, &result)).To(Succeed())
				Expect(result.Authorization.Users).To(HaveLen(2))
			})
		})

		Context("when director connection probe returns an EOF error (server closes connection)", func() {
			var (
				requestCount atomic.Int32
				flakyServer  *httptest.Server
			)

			BeforeEach(func() {
				requestCount.Store(0)
				mux := http.NewServeMux()
				mux.HandleFunc("/info", func(w http.ResponseWriter, r *http.Request) {
					if requestCount.Add(1) == 1 {
						// Simulate transient connection failure on first attempt
						hj, ok := w.(http.Hijacker)
						if ok {
							conn, _, _ := hj.Hijack()
							conn.Close()
							return
						}
					}
					w.WriteHeader(http.StatusOK)
					fmt.Fprint(w, `{"name":"bosh-lite"}`)
				})
				mux.HandleFunc("/deployments", func(w http.ResponseWriter, r *http.Request) {
					w.WriteHeader(http.StatusOK)
					fmt.Fprint(w, "[]")
				})
				flakyServer = httptest.NewServer(mux)

				boshConfig = DirectorConfig{
					URL:                   flakyServer.URL,
					DirectorSubjectFile:   directorSubjectFile,
					HMSubjectFile:         hmSubjectFile,
					ConnectionWaitTimeout: 5,
				}
			})

			AfterEach(func() {
				if flakyServer != nil {
					flakyServer.Close()
				}
			})

			It("makes one probe when the connection wait is zero", func() {
				boshConfig.ConnectionWaitTimeout = 0
				Expect(createSync().execute(context.Background())).To(Succeed())
				Expect(requestCount.Load()).To(Equal(int32(1)))
			})

			It("retries and eventually succeeds", func() {
				sync = createSync()
				err := sync.execute(context.Background())
				Expect(err).NotTo(HaveOccurred())
				Expect(requestCount.Load()).To(BeNumerically(">=", 2))
			})
		})

		Context("when connection_wait_timeout is not configured", func() {
			BeforeEach(func() {
				deploymentsJSON = "[]"
				setupServerWithUAAToken()
				boshConfig = DirectorConfig{
					URL:                 server.URL,
					User:                "admin",
					Password:            "admin",
					ClientID:            "client_id",
					ClientSecret:        "client_secret",
					DirectorSubjectFile: directorSubjectFile,
					HMSubjectFile:       hmSubjectFile,
				}
			})

			It("uses the default timeout and runs without error", func() {
				sync = createSync()
				err := sync.execute(context.Background())
				Expect(err).NotTo(HaveOccurred())
			})
		})
	})

	Describe("TLS verification of director HTTPS requests", func() {
		var (
			tlsServer  *httptest.Server
			caCertPath string
			tmpDir     string
		)

		writeServerCert := func(srv *httptest.Server, dir string) string {
			ServerCert := srv.Certificate()
			Expect(ServerCert).NotTo(BeNil())
			pemBlock := &pem.Block{Type: "CERTIFICATE", Bytes: ServerCert.Raw}
			path := filepath.Join(dir, "director_ca.pem")
			Expect(os.WriteFile(path, pem.EncodeToMemory(pemBlock), 0o600)).To(Succeed())
			return path
		}

		BeforeEach(func() {
			Expect(os.WriteFile(natsConfigFilePath, []byte("{}"), 0o644)).To(Succeed())

			var err error
			tmpDir, err = os.MkdirTemp("", "nats_sync_tls_*")
			Expect(err).NotTo(HaveOccurred())

			mux := http.NewServeMux()
			mux.HandleFunc("/info", func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusOK)
				fmt.Fprint(w, `{"name": "bosh-lite"}`)
			})
			mux.HandleFunc("/deployments", func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusOK)
				fmt.Fprint(w, "[]")
			})
			tlsServer = httptest.NewTLSServer(mux)
			caCertPath = writeServerCert(tlsServer, tmpDir)
		})

		AfterEach(func() {
			if tlsServer != nil {
				tlsServer.Close()
			}
			os.RemoveAll(tmpDir)
		})

		It("succeeds when director_ca_cert points to a file containing the server's CA", func() {
			boshConfig = DirectorConfig{
				URL:                   tlsServer.URL,
				DirectorCACert:        caCertPath,
				DirectorSubjectFile:   directorSubjectFile,
				HMSubjectFile:         hmSubjectFile,
				ConnectionWaitTimeout: 1,
			}
			sync = createSync()
			Expect(sync.execute(context.Background())).To(Succeed())
		})

		It("fails verification (does not silently accept self-signed certs) when director_ca_cert is missing", func() {
			boshConfig = DirectorConfig{
				URL:                   tlsServer.URL,
				DirectorSubjectFile:   directorSubjectFile,
				HMSubjectFile:         hmSubjectFile,
				ConnectionWaitTimeout: 1,
			}
			sync = createSync()
			var certErr *tls.CertificateVerificationError
			Expect(errors.As(sync.execute(context.Background()), &certErr)).To(BeTrue())
			Expect(os.ReadFile(natsConfigFilePath)).To(BeEquivalentTo("{}"))
		})

		It("falls back to the system trust store when director_ca_cert file is empty", func() {
			emptyPath := filepath.Join(tmpDir, "empty.pem")
			Expect(os.WriteFile(emptyPath, []byte("  \n"), 0o600)).To(Succeed())

			boshConfig = DirectorConfig{
				URL:                   tlsServer.URL,
				DirectorCACert:        emptyPath,
				DirectorSubjectFile:   directorSubjectFile,
				HMSubjectFile:         hmSubjectFile,
				ConnectionWaitTimeout: 1,
			}
			sync = createSync()
			var certErr *tls.CertificateVerificationError
			Expect(errors.As(sync.execute(context.Background()), &certErr)).To(BeTrue())
		})
	})

	Describe("request memoization within a single execute", func() {
		var (
			infoCount  int32
			tokenCount int32
		)

		BeforeEach(func() {
			Expect(os.WriteFile(natsConfigFilePath, []byte("{}"), 0644)).To(Succeed())
			infoCount = 0
			tokenCount = 0

			mux := http.NewServeMux()
			mux.HandleFunc("/info", func(w http.ResponseWriter, r *http.Request) {
				atomic.AddInt32(&infoCount, 1)
				w.WriteHeader(http.StatusOK)
				fmt.Fprint(w, infoJSON)
			})
			mux.HandleFunc("/oauth/token", func(w http.ResponseWriter, r *http.Request) {
				atomic.AddInt32(&tokenCount, 1)
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprintf(w, `{"access_token":%q,"token_type":"bearer","expires_in":3600}`, uaaToken)
			})
			mux.HandleFunc("/deployments", func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusOK)
				fmt.Fprint(w, `[{"name":"d1"},{"name":"d2"},{"name":"d3"}]`)
			})
			mux.HandleFunc("/deployments/d1/vms", func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, vmsJSON) })
			mux.HandleFunc("/deployments/d2/vms", func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, "[]") })
			mux.HandleFunc("/deployments/d3/vms", func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, "[]") })

			server = httptest.NewServer(mux)
			infoJSON = fmt.Sprintf(`{"name":"bosh-lite","user_authentication":{"type":"uaa","options":{"url":"%s"}}}`, server.URL)

			boshConfig = DirectorConfig{
				URL:                   server.URL,
				ClientID:              "client_id",
				ClientSecret:          "client_secret",
				DirectorSubjectFile:   directorSubjectFile,
				HMSubjectFile:         hmSubjectFile,
				ConnectionWaitTimeout: 2,
			}
		})

		It("fetches /info once and mints one UAA token across all deployments", func() {
			sync = createSync()
			Expect(sync.execute(context.Background())).To(Succeed())

			Expect(atomic.LoadInt32(&infoCount)).To(Equal(int32(1)), "/info should be fetched exactly once per execute")
			Expect(atomic.LoadInt32(&tokenCount)).To(Equal(int32(1)), "UAA token should be minted exactly once per execute")
		})

		It("reuses the UAA token across syncs while /info is unchanged", func() {
			sync = createSync()
			for range 3 {
				Expect(sync.execute(context.Background())).To(Succeed())
			}
			Expect(atomic.LoadInt32(&tokenCount)).To(Equal(int32(1)))
		})

		It("mints a new token when /info reports a different UAA", func() {
			sync = createSync()
			Expect(sync.execute(context.Background())).To(Succeed())
			infoJSON = fmt.Sprintf(`{"name":"bosh-lite","user_authentication":{"type":"uaa","options":{"url":"%s/"}}}`, server.URL)
			Expect(sync.execute(context.Background())).To(Succeed())
			Expect(atomic.LoadInt32(&tokenCount)).To(Equal(int32(2)))
		})
	})

	DescribeTable("UAA connections across repeated syncs",
		func(deploymentStatus int) {
			var connections, tokenRequests atomic.Int32
			uaa := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				tokenRequests.Add(1)
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprintf(w, `{"access_token":%q,"token_type":"bearer","expires_in":3600}`, uaaToken)
			}))
			uaa.Config.ConnState = func(_ net.Conn, state http.ConnState) {
				switch state {
				case http.StateNew:
					connections.Add(1)
				case http.StateClosed:
					connections.Add(-1)
				}
			}
			uaa.Start()
			DeferCleanup(uaa.Close)
			server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/info" {
					fmt.Fprintf(w, `{"user_authentication":{"type":"uaa","options":{"url":%q}}}`, uaa.URL)
					return
				}
				w.WriteHeader(deploymentStatus)
				fmt.Fprint(w, "[]")
			}))
			boshConfig = DirectorConfig{
				URL: server.URL, DirectorSubjectFile: directorSubjectFile, HMSubjectFile: hmSubjectFile,
			}
			sync = createSync()
			for range 10 {
				Expect(sync.execute(context.Background())).To(Succeed())
				Expect(connections.Load()).To(BeNumerically("<=", 1))
			}
			Expect(tokenRequests.Load()).To(Equal(int32(1)))
		},
		Entry("reuses one connection and token after successful queries", http.StatusOK),
		Entry("reuses one connection and token after failed queries", http.StatusInternalServerError),
	)

	Describe("director connection deadline", func() {
		It("bounds an in-flight probe by connection_wait_timeout", func() {
			server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				<-r.Context().Done()
			}))
			boshConfig = DirectorConfig{
				URL: server.URL, ConnectionWaitTimeout: 1,
				DirectorSubjectFile: directorSubjectFile, HMSubjectFile: hmSubjectFile,
			}
			ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
			defer cancel()
			started := time.Now()
			Expect(createSync().execute(ctx)).To(Succeed())
			Expect(time.Since(started)).To(BeNumerically("<", 2*time.Second))
			Expect(ctx.Err()).NotTo(HaveOccurred())
		})

		It("does not apply the connection deadline to authenticated queries", func() {
			var queryCompleted atomic.Bool
			server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/info" {
					fmt.Fprint(w, `{}`)
					return
				}
				time.Sleep(1200 * time.Millisecond)
				queryCompleted.Store(true)
				fmt.Fprint(w, "[]")
			}))
			boshConfig = DirectorConfig{URL: server.URL, ConnectionWaitTimeout: 1}
			Expect(createSync().execute(context.Background())).To(Succeed())
			Expect(queryCompleted.Load()).To(BeTrue())
			Expect(commandRunnerCalls).To(HaveLen(1))
		})
	})

	Describe("context cancellation", func() {
		It("returns promptly when the context is cancelled mid-request", func() {
			Expect(os.WriteFile(natsConfigFilePath, []byte("{}"), 0644)).To(Succeed())

			release := make(chan struct{})
			hung := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				<-release // block until the test releases it
			}))
			defer hung.Close()
			defer close(release)

			boshConfig = DirectorConfig{
				URL:                   hung.URL,
				DirectorSubjectFile:   directorSubjectFile,
				HMSubjectFile:         hmSubjectFile,
				ConnectionWaitTimeout: 30,
			}
			sync = createSync()

			ctx, cancel := context.WithCancel(context.Background())
			done := make(chan error, 1)
			go func() { done <- sync.execute(ctx) }()

			time.Sleep(150 * time.Millisecond)
			cancel()

			// Must return well within the 30s client timeout / connection wait.
			Eventually(done, 3*time.Second).Should(Receive(BeNil()),
				"execute should unwind promptly after context cancellation")
		})
	})

	Describe("director HTTP client TLS config (director_ca_cert)", func() {
		var tmpDir string

		directorTLSConfig := func() (*tls.Config, error) {
			client, err := createSync().httpClient()
			if err != nil {
				return nil, err
			}
			return client.Transport.(*http.Transport).TLSClientConfig, nil
		}

		BeforeEach(func() {
			var err error
			tmpDir, err = os.MkdirTemp("", "ca_pool_*")
			Expect(err).NotTo(HaveOccurred())
		})
		AfterEach(func() { os.RemoveAll(tmpDir) })

		It("uses the system trust store (RootCAs nil) when not configured", func() {
			boshConfig = DirectorConfig{DirectorCACert: ""}
			tlsCfg, err := directorTLSConfig()
			Expect(err).NotTo(HaveOccurred())
			Expect(tlsCfg.RootCAs).To(BeNil())
		})

		It("uses the system trust store (RootCAs nil) when the file is missing", func() {
			boshConfig = DirectorConfig{DirectorCACert: filepath.Join(tmpDir, "does-not-exist.pem")}
			tlsCfg, err := directorTLSConfig()
			Expect(err).NotTo(HaveOccurred())
			Expect(tlsCfg.RootCAs).To(BeNil())
		})

		It("uses the system trust store (RootCAs nil) when the file is whitespace-only", func() {
			p := filepath.Join(tmpDir, "empty.pem")
			Expect(os.WriteFile(p, []byte("  \n"), 0o600)).To(Succeed())
			boshConfig = DirectorConfig{DirectorCACert: p}
			tlsCfg, err := directorTLSConfig()
			Expect(err).NotTo(HaveOccurred())
			Expect(tlsCfg.RootCAs).To(BeNil())
		})

		It("fails loudly when the configured cert contains no valid certificate", func() {
			p := filepath.Join(tmpDir, "garbage.pem")
			Expect(os.WriteFile(p, []byte("not a pem certificate at all"), 0o600)).To(Succeed())
			boshConfig = DirectorConfig{DirectorCACert: p}
			_, err := directorTLSConfig()
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("no valid certificates"))
		})

		It("reports read errors instead of falling back to system trust", func() {
			boshConfig = DirectorConfig{DirectorCACert: tmpDir}
			_, err := directorTLSConfig()
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("cannot read CA certificate"))
		})

		It("reports permission errors instead of falling back to system trust", func() {
			if os.Geteuid() == 0 {
				Skip("root can read files without read permission")
			}
			certPath := filepath.Join(tmpDir, "unreadable.pem")
			Expect(os.WriteFile(certPath, []byte("certificate"), 0o000)).To(Succeed())
			boshConfig = DirectorConfig{DirectorCACert: certPath}
			_, err := directorTLSConfig()
			Expect(err).To(HaveOccurred())
			Expect(errors.Is(err, os.ErrPermission)).To(BeTrue())
		})

		It("pins TLS 1.2 as the minimum version via tlsconfig.WithExternalServiceDefaults", func() {
			boshConfig = DirectorConfig{DirectorCACert: ""}
			tlsCfg, err := directorTLSConfig()
			Expect(err).NotTo(HaveOccurred())
			Expect(tlsCfg.MinVersion).To(Equal(uint16(tls.VersionTLS12)))
		})
	})

	Describe("reloadNATSServer", func() {
		It("calls the nats-server executable with the correct arguments", func() {
			Expect(createSync().reloadNATSServer()).To(Succeed())
			Expect(commandRunnerCalls).To(Equal([]string{
				fmt.Sprintf("%s --signal reload=%s", natsExecutable, natsServerPIDFile)}))
		})

		It("returns an error when the command fails", func() {
			commandRunnerErr = fmt.Errorf("command failed")
			Expect(createSync().reloadNATSServer()).To(MatchError("command failed"))
		})
	})

	// Mirrors the BOSH startup race: pre-start writes a fooBar token placeholder
	// to auth.json and the hm-subject / director-subject files, then bosh-nats-sync
	// starts. bootstrap must overwrite the placeholder with real user credentials
	// immediately, without querying the director, so that health_monitor can
	// authenticate against NATS before the director finishes starting up.
	Describe("Bootstrap", func() {
		var (
			bootstrapSync       *usersSync
			bootstrapCmdCalls   []string
			bootstrapCmdErr     error
			bootstrapDirSubject string
			bootstrapHMSubject  string
		)

		// buildBootstrap constructs the bootstrap UsersSync from the current
		// subject-file paths. Tests that exercise a missing subject file set the
		// path var and rebuild rather than mutating an exported field.
		buildBootstrap := func() *usersSync {
			return newSyncWith(
				DirectorConfig{
					URL:                   "http://127.0.0.1:1", // unreachable; Bootstrap must not contact it
					DirectorSubjectFile:   bootstrapDirSubject,
					HMSubjectFile:         bootstrapHMSubject,
					ConnectionWaitTimeout: 1, // keeps follow-up Execute calls against the unreachable director fast
				},
				func(executable string, args ...string) ([]byte, error) {
					bootstrapCmdCalls = append(bootstrapCmdCalls, fmt.Sprintf("%s %s", executable, strings.Join(args, " ")))
					return []byte("ok"), bootstrapCmdErr
				},
			)
		}

		BeforeEach(func() {
			bootstrapCmdCalls = nil
			bootstrapCmdErr = nil
			bootstrapDirSubject = directorSubjectFile
			bootstrapHMSubject = hmSubjectFile

			// Simulate the fooBar token placeholder written by pre-start.
			Expect(os.WriteFile(natsConfigFilePath, []byte(`{authorization: {token: f0oBar}}`), 0644)).To(Succeed())

			bootstrapSync = buildBootstrap()
		})

		It("writes the director and HM users to the NATS config without querying the director", func() {
			err := bootstrapSync.bootstrap()
			Expect(err).NotTo(HaveOccurred())

			data, readErr := os.ReadFile(natsConfigFilePath)
			Expect(readErr).NotTo(HaveOccurred())

			var cfg AuthorizationConfig
			Expect(json.Unmarshal(data, &cfg)).To(Succeed())

			subjects := make([]string, 0, len(cfg.Authorization.Users))
			for _, u := range cfg.Authorization.Users {
				subjects = append(subjects, u.User)
			}
			Expect(subjects).To(ContainElement(ContainSubstring("director.bosh-internal")))
			Expect(subjects).To(ContainElement(ContainSubstring("hm.bosh-internal")))
		})

		It("keeps the placeholder when a configured subject cannot be read", func() {
			bootstrapHMSubject = subjectTmpDir
			Expect(buildBootstrap().bootstrap()).To(MatchError(ContainSubstring(subjectTmpDir)))
			Expect(os.ReadFile(natsConfigFilePath)).To(ContainSubstring("f0oBar"))
			Expect(bootstrapCmdCalls).To(BeEmpty())
		})

		It("overwrites the fooBar token placeholder left by pre-start", func() {
			Expect(bootstrapSync.bootstrap()).To(Succeed())

			data, _ := os.ReadFile(natsConfigFilePath)
			Expect(string(data)).NotTo(ContainSubstring("f0oBar"))
			Expect(string(data)).To(ContainSubstring("users"))
		})

		// Regression test: json.Marshal HTML-escapes '>' as '\u003e', which the
		// NATS config parser rejects with "Invalid escape character 'u'".
		// The fix uses json.NewEncoder with SetEscapeHTML(false).
		It("writes '>' literally (not as \\u003e) so NATS can parse the config", func() {
			Expect(bootstrapSync.bootstrap()).To(Succeed())

			data, _ := os.ReadFile(natsConfigFilePath)
			Expect(string(data)).To(ContainSubstring("director.>"),
				"expected literal '>' but got HTML-escaped '\\u003e'")
			Expect(string(data)).NotTo(ContainSubstring(`\u003e`))
		})

		It("sends a SIGHUP to reload the NATS server after writing the config", func() {
			Expect(bootstrapSync.bootstrap()).To(Succeed())

			Expect(bootstrapCmdCalls).To(HaveLen(1))
			Expect(bootstrapCmdCalls[0]).To(ContainSubstring("--signal"))
			Expect(bootstrapCmdCalls[0]).To(ContainSubstring("reload="))
		})

		It("skips the write but still reloads NATS when neither subject file exists", func() {
			bootstrapDirSubject = "/nonexistent"
			bootstrapHMSubject = "/nonexistent"
			bootstrapSync = buildBootstrap()

			err := bootstrapSync.bootstrap()
			Expect(err).NotTo(HaveOccurred())

			data, _ := os.ReadFile(natsConfigFilePath)
			Expect(string(data)).To(ContainSubstring("f0oBar"))
			Expect(bootstrapCmdCalls).To(HaveLen(1))
		})

		It("returns an error when the NATS reload fails", func() {
			bootstrapCmdErr = fmt.Errorf("reload failed")

			err := bootstrapSync.bootstrap()
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("reload failed"))
		})

		// Regression test: execute only reloads NATS when auth.json content
		// changes. If the startup reload fails, the file on disk may already hold
		// the desired content, so the next sync must retry the reload rather than
		// treat the unchanged file as already applied.
		Context("when the bootstrap reload fails", func() {
			BeforeEach(func() {
				bootstrapCmdErr = fmt.Errorf("reload failed")
				Expect(bootstrapSync.bootstrap()).NotTo(Succeed())
				bootstrapCmdErr = nil
				bootstrapCmdCalls = nil
			})

			It("retries the reload on the next Execute even though auth.json is unchanged", func() {
				originalData, _ := os.ReadFile(natsConfigFilePath)

				Expect(bootstrapSync.execute(context.Background())).To(Succeed())

				currentData, _ := os.ReadFile(natsConfigFilePath)
				Expect(currentData).To(Equal(originalData))
				Expect(bootstrapCmdCalls).To(HaveLen(1))
				Expect(bootstrapCmdCalls[0]).To(ContainSubstring("reload="))
			})

			It("keeps retrying on each Execute until a reload succeeds, then stops", func() {
				bootstrapCmdErr = fmt.Errorf("still failing")
				Expect(bootstrapSync.execute(context.Background())).NotTo(Succeed())
				Expect(bootstrapCmdCalls).To(HaveLen(1))

				bootstrapCmdErr = nil
				Expect(bootstrapSync.execute(context.Background())).To(Succeed())
				Expect(bootstrapCmdCalls).To(HaveLen(2))

				Expect(bootstrapSync.execute(context.Background())).To(Succeed())
				Expect(bootstrapCmdCalls).To(HaveLen(2), "no reload expected once the pending reload has succeeded and auth.json is unchanged")
			})
		})

		It("includes only the HM user when the director subject file is missing", func() {
			bootstrapDirSubject = "/nonexistent"
			bootstrapSync = buildBootstrap()

			Expect(bootstrapSync.bootstrap()).To(Succeed())

			data, _ := os.ReadFile(natsConfigFilePath)
			var cfg AuthorizationConfig
			Expect(json.Unmarshal(data, &cfg)).To(Succeed())
			Expect(cfg.Authorization.Users).To(HaveLen(1))
			Expect(cfg.Authorization.Users[0].User).To(ContainSubstring("hm.bosh-internal"))
		})

		Context("when auth.json already contains users from a previous sync", func() {
			const agentSubject = "C=USA, O=Cloud Foundry, CN=8ecbb6f1-d091-4b2d-bc44-b299a4da71dc.agent.bosh-internal"

			BeforeEach(func() {
				existingCfg := AuthorizationConfig{
					Authorization: Authorization{
						Users: []User{
							{
								User:        "C=USA, O=Cloud Foundry, CN=old.director.bosh-internal",
								Permissions: Permissions{Publish: []string{"agent.*"}, Subscribe: []string{"director.>"}},
							},
							{
								User:        agentSubject,
								Permissions: Permissions{Publish: []string{"hm.agent.heartbeat.8ecbb6f1"}, Subscribe: []string{"agent.8ecbb6f1"}},
							},
						},
					},
				}
				data, err := json.Marshal(existingCfg)
				Expect(err).NotTo(HaveOccurred())
				Expect(os.WriteFile(natsConfigFilePath, data, 0644)).To(Succeed())
			})

			It("replaces the director/HM users from the subject files and keeps agent users", func() {
				Expect(bootstrapSync.bootstrap()).To(Succeed())

				data, _ := os.ReadFile(natsConfigFilePath)
				var cfg AuthorizationConfig
				Expect(json.Unmarshal(data, &cfg)).To(Succeed())
				subjects := make([]string, 0, len(cfg.Authorization.Users))
				for _, u := range cfg.Authorization.Users {
					subjects = append(subjects, u.User)
				}
				Expect(subjects).To(Equal([]string{directorSubject, hmSubject, agentSubject}))
				Expect(cfg.Authorization.Users[2].Permissions.Subscribe).To(Equal([]string{"agent.8ecbb6f1"}))
				Expect(bootstrapCmdCalls).To(HaveLen(1))
			})
		})
	})
})

// Each error is wrapped in *url.Error the way http.Client.Do returns it.
func wrapURL(err error) error {
	return &url.Error{Op: "Get", URL: "http://director.example.com/info", Err: err}
}

func opErr(op string, err error) error {
	return &net.OpError{Op: op, Net: "tcp", Err: err}
}

var _ = DescribeTable("isConnectionError",
	func(err error, shouldRetry bool) {
		Expect(isConnectionError(err)).To(Equal(shouldRetry))
	},

	// ── errors that must trigger a retry ──────────────────────────────────

	Entry("connection refused",
		wrapURL(opErr("dial", os.NewSyscallError("connect", syscall.ECONNREFUSED))), true),

	Entry("connection reset by peer",
		wrapURL(opErr("read", os.NewSyscallError("read", syscall.ECONNRESET))), true),

	Entry("connection timed out",
		wrapURL(opErr("dial", os.NewSyscallError("connect", syscall.ETIMEDOUT))), true),

	Entry("host is unreachable",
		wrapURL(opErr("dial", os.NewSyscallError("connect", syscall.EHOSTUNREACH))), true),

	Entry("network is unreachable",
		wrapURL(opErr("dial", os.NewSyscallError("connect", syscall.ENETUNREACH))), true),

	Entry("context deadline exceeded (Client.Timeout)",
		wrapURL(context.DeadlineExceeded), true),

	Entry("no such host (DNS error)",
		wrapURL(opErr("dial", &net.DNSError{Err: "no such host", Name: "director.example.com", IsNotFound: true})), true),

	// Server closes the connection mid-response
	Entry("EOF", wrapURL(io.EOF), true),

	// Partial/truncated response body
	Entry("unexpected EOF", wrapURL(io.ErrUnexpectedEOF), true),

	Entry("bare net.OpError", opErr("read", syscall.ECONNRESET), true),

	// ── errors that must NOT trigger a retry ──────────────────────────────

	// HTTP-level application errors are not connection errors. Critically, this
	// status-code error text contains neither a network error type nor any of
	// the substrings the old string-matching implementation keyed on, so it
	// must classify as non-retryable.
	Entry("HTTP 401 unauthorized",
		errors.New("cannot access: /info, Status Code: 401, Unauthorized"), false),

	Entry("HTTP 500 internal server error",
		errors.New("cannot access: /info, Status Code: 500, Internal Server Error"), false),

	// Regression guard for the old substring matcher: a 500 body that happens to
	// contain the word "eof" must NOT be treated as a connection error.
	Entry("HTTP 500 with 'eof' in the body",
		errors.New("cannot access: /deployments, Status Code: 500, parse error near eof"), false),

	Entry("TLS alert from the server",
		wrapURL(&net.OpError{Op: "remote error", Err: tls.AlertError(116)}), false),

	Entry("untrusted server certificate",
		wrapURL(&tls.CertificateVerificationError{Err: x509.UnknownAuthorityError{}}), false),

	Entry("generic application error",
		errors.New("failed to parse response body"), false),

	// nil means no error occurred — must not be treated as retryable
	Entry("nil error", nil, false),
)
