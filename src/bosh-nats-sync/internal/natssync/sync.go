package natssync

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

const defaultDirectorConnectionRetryInterval = 1 * time.Second

var errCannotAccess = errors.New("cannot access")

type commandRunner func(executable string, args ...string) ([]byte, error)

func defaultCommandRunner(executable string, args ...string) ([]byte, error) {
	cmd := exec.Command(executable, args...)
	output, err := cmd.CombinedOutput()
	if err != nil {
		return output, fmt.Errorf("cannot execute: %s %s, Error: %s: %w", executable, strings.Join(args, " "), string(output), err)
	}
	return output, nil
}

type usersSync struct {
	natsConfigFilePath   string
	boshConfig           DirectorConfig
	natsServerExecutable string
	natsServerPIDFile    string
	logger               *slog.Logger
	commandRunner        commandRunner

	client *http.Client
	auth   *authProvider

	// reloadPending is set when a NATS reload has been requested but has not
	// yet succeeded. execute only reloads when auth.json content changes, so
	// without this flag a failed reload of content already on disk would never
	// be retried. bootstrap and execute run on the runner's single goroutine,
	// so no locking is needed.
	reloadPending bool
}

func newUsersSync(cfg *Config, logger *slog.Logger, cmdRunner commandRunner) *usersSync {
	return &usersSync{
		natsConfigFilePath:   cfg.NATS.ConfigFilePath,
		boshConfig:           cfg.Director,
		natsServerExecutable: cfg.NATS.NATSServerExecutable,
		natsServerPIDFile:    cfg.NATS.NATSServerPIDFile,
		logger:               logger,
		commandRunner:        cmdRunner,
	}
}

func (u *usersSync) execute(ctx context.Context) error {
	u.logger.Info("Executing NATS Users Synchronization")

	var vms []VM
	overwriteableConfigFile := true

	err := u.withDirectorConnection(ctx)
	if err == nil {
		vms, err = u.queryAllRunningVMs(ctx)
	}

	if err != nil {
		// Context cancellation means graceful shutdown is in progress — skip this
		// sync pass cleanly rather than logging a misleading VM-query error.
		if ctx.Err() != nil {
			return nil
		}
		// An unreachable or rejecting director falls back to a director/HM-only
		// config so health_monitor can authenticate against NATS while the
		// director is still starting. Anything else (malformed responses, CA
		// misconfiguration) needs an operator and is fatal.
		if !isConnectionError(err) && !errors.Is(err, errCannotAccess) && !errors.Is(err, errUAAToken) {
			return err
		}
		u.logger.Error("Could not query all running vms", "error", err)
		overwriteableConfigFile = u.userFileOverwritable()
		if overwriteableConfigFile {
			u.logger.Info("NATS config file is empty, writing basic users config file.")
		} else {
			u.logger.Info("NATS config file is not empty, doing nothing.")
		}
	} else {
		// Count VMs that have a valid agent_id (empty-agent_id VMs are skipped by
		// newAuthorizationConfig; logging both totals helps diagnose transient null-agent_id
		// windows during NATS credential rotation).
		registered := 0
		for _, vm := range vms {
			if vm.AgentID != "" {
				registered++
			}
		}
		u.logger.Info("Queried director for VMs", "total", len(vms), "registered", registered)
	}

	if overwriteableConfigFile {
		directorSubject, hmSubject, err := u.readSubjects()
		if err != nil {
			return err
		}
		changed, err := u.writeNATSConfigFile(newAuthorizationConfig(vms, directorSubject, hmSubject))
		if err != nil {
			return err
		}
		if changed {
			u.logger.Info("NATS config changed, reloading NATS server")
			u.reloadPending = true
		}
	} else if u.reloadPending {
		u.logger.Info("Retrying NATS server reload pending from a previous failure")
	}

	if u.reloadPending {
		if reloadErr := u.reloadNATSServer(); reloadErr != nil {
			return reloadErr
		}
	}

	u.logger.Info("Finishing NATS Users Synchronization")
	return nil
}

// reloadNATSServer signals NATS to reload its config and clears reloadPending
// only on success, so a failed reload is retried on the next execute.
func (u *usersSync) reloadNATSServer() error {
	u.reloadPending = true
	if _, err := u.commandRunner(u.natsServerExecutable, "--signal", "reload="+u.natsServerPIDFile); err != nil {
		return err
	}
	u.reloadPending = false
	return nil
}

// bootstrap writes the director and health-monitor subjects read from disk
// before the director is first queried, so health_monitor and the director
// can authenticate against NATS immediately.
//
// Agent entries already in auth.json are kept: bosh-nats-sync may restart
// while agents are connected, and dropping them would stop rebooting VMs from
// reconnecting until the next successful sync.
//
// bootstrap always reloads the NATS server, even when the file is unchanged:
// a previous run may have written auth.json and then failed to reload. If the
// reload fails here it stays pending and is retried by the next execute.
func (u *usersSync) bootstrap() error {
	directorSubject, hmSubject, err := u.readSubjects()
	if err != nil {
		return err
	}
	if directorSubject == nil && hmSubject == nil {
		u.logger.Info("Bootstrap: no subject files found, skipping initial NATS config write")
	} else {
		u.logger.Info("Bootstrap: writing initial NATS config with director/HM subjects")
		cfg := newAuthorizationConfig(nil, directorSubject, hmSubject)
		cfg.Authorization.Users = append(cfg.Authorization.Users, u.existingAgentUsers()...)
		if _, err := u.writeNATSConfigFile(cfg); err != nil {
			return fmt.Errorf("bootstrap: failed to write NATS config: %w", err)
		}
	}

	if err := u.reloadNATSServer(); err != nil {
		return fmt.Errorf("bootstrap: failed to reload NATS server config: %w", err)
	}
	u.logger.Info("Bootstrap: NATS server reloaded")
	return nil
}

func (u *usersSync) existingAgentUsers() []User {
	data, err := os.ReadFile(u.natsConfigFilePath)
	if err != nil {
		return nil
	}
	var cfg AuthorizationConfig
	if err := json.Unmarshal(data, &cfg); err != nil {
		return nil
	}
	var agents []User
	for _, user := range cfg.Authorization.Users {
		if strings.HasSuffix(user.User, agentSubjectSuffix) {
			agents = append(agents, user)
		}
	}
	return agents
}

// withDirectorConnection polls the director's unauthenticated /info endpoint
// until it responds or the connection_wait_timeout deadline elapses, retrying
// only on connection-class errors. The auth provider, and with it any cached
// UAA token, survives across passes until /info reports a different auth
// configuration.
func (u *usersSync) withDirectorConnection(ctx context.Context) error {
	timeout := u.boshConfig.ConnectionWaitTimeout
	probeCtx := ctx
	if timeout > 0 {
		var cancel context.CancelFunc
		probeCtx, cancel = context.WithTimeout(ctx, time.Duration(timeout)*time.Second)
		defer cancel()
	}
	deadline, _ := probeCtx.Deadline()

	for attempt := 1; ; attempt++ {
		infoBody, err := u.boshAPIResponseBody(probeCtx, "/info", false)
		if err == nil {
			info, parseErr := parseInfoResponse(infoBody)
			if parseErr != nil {
				return parseErr
			}
			if u.auth == nil || u.auth.info != info {
				u.auth = newAuthProvider(info, u.boshConfig)
			}
			return nil
		}

		if timeout <= 0 || !isConnectionError(err) {
			return err
		}

		u.logger.Info("Waiting for director API to become available", "attempt", attempt, "error", err)

		// Stop if the next retry interval would exceed the deadline.
		if !time.Now().Add(defaultDirectorConnectionRetryInterval).Before(deadline) {
			return err
		}
		select {
		case <-probeCtx.Done():
			return probeCtx.Err()
		case <-time.After(defaultDirectorConnectionRetryInterval):
		}
	}
}

// isConnectionError reports whether err is a transient connection-class failure
// worth retrying. It classifies by error type rather than message text, so
// HTTP status errors are never misclassified. TLS failures are deliberately
// excluded even though a server-sent alert arrives as a *net.OpError: a bad
// certificate does not fix itself by retrying.
func isConnectionError(err error) bool {
	if err == nil {
		return false
	}

	// Connect/read timeouts surfaced via the http.Client Timeout or a context
	// deadline.
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	// Server closed the connection mid-response.
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return true
	}
	for _, errno := range []syscall.Errno{
		syscall.ECONNREFUSED, syscall.ECONNRESET, syscall.ETIMEDOUT,
		syscall.EHOSTUNREACH, syscall.ENETUNREACH, syscall.EPIPE,
	} {
		if errors.Is(err, errno) {
			return true
		}
	}
	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) {
		return true
	}
	// Any remaining network timeout (e.g. wrapped url.Error reporting Timeout()).
	var netErr net.Error
	return errors.As(err, &netErr) && netErr.Timeout()
}

// userFileOverwritable returns true (safe to overwrite) only when the file
// cannot be read, cannot be parsed, or contains an empty JSON object ("{}").
func (u *usersSync) userFileOverwritable() bool {
	data, err := os.ReadFile(u.natsConfigFilePath)
	if err != nil {
		return true
	}
	var parsed map[string]interface{}
	if err := json.Unmarshal(data, &parsed); err != nil {
		return true
	}
	return len(parsed) == 0
}

func (u *usersSync) readSubjects() (director, hm *string, err error) {
	director, err = readSubjectFile(u.boshConfig.DirectorSubjectFile)
	if err != nil {
		return nil, nil, err
	}
	hm, err = readSubjectFile(u.boshConfig.HMSubjectFile)
	return director, hm, err
}

func readSubjectFile(filePath string) (*string, error) {
	data, err := os.ReadFile(filePath)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read NATS subject: %w", err)
	}
	s := strings.TrimSpace(string(data))
	if s == "" {
		return nil, nil
	}
	return &s, nil
}

// boshAPIResponseBody issues a GET against the director. When authenticated
// the request carries an Authorization header from u.auth.
func (u *usersSync) boshAPIResponseBody(ctx context.Context, apiPath string, authenticated bool) ([]byte, error) {
	client, err := u.httpClient()
	if err != nil {
		return nil, err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.boshConfig.URL+apiPath, nil)
	if err != nil {
		return nil, err
	}

	if authenticated {
		header, err := u.auth.authHeader(ctx)
		if err != nil {
			return nil, err
		}
		if header != "" {
			req.Header.Set("Authorization", header)
		}
	}

	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%w: %s, Status Code: %d, %s", errCannotAccess, apiPath, resp.StatusCode, string(body))
	}

	return body, nil
}

func (u *usersSync) httpClient() (*http.Client, error) {
	if u.client != nil {
		return u.client, nil
	}
	certPath := u.boshConfig.DirectorCACert
	usable, err := usableCAFile(certPath)
	if err != nil {
		return nil, err
	}
	if !usable {
		certPath = ""
	}
	client, err := newHTTPClient(certPath)
	if err != nil {
		return nil, fmt.Errorf("director_ca_cert: %w", err)
	}
	u.client = client
	return client, nil
}

type deployment struct {
	Name string `json:"name"`
}

func (u *usersSync) queryAllDeployments(ctx context.Context) ([]string, error) {
	body, err := u.boshAPIResponseBody(ctx, "/deployments", true)
	if err != nil {
		return nil, err
	}

	var deployments []deployment
	if err := json.Unmarshal(body, &deployments); err != nil {
		return nil, err
	}

	names := make([]string, len(deployments))
	for i, d := range deployments {
		names[i] = d.Name
	}
	return names, nil
}

func (u *usersSync) getVMsByDeployment(ctx context.Context, deploymentName string) ([]VM, error) {
	body, err := u.boshAPIResponseBody(ctx, "/deployments/"+url.PathEscape(deploymentName)+"/vms", true)
	if err != nil {
		return nil, err
	}

	var vms []VM
	if err := json.Unmarshal(body, &vms); err != nil {
		return nil, err
	}
	return vms, nil
}

func (u *usersSync) queryAllRunningVMs(ctx context.Context) ([]VM, error) {
	deploymentNames, err := u.queryAllDeployments(ctx)
	if err != nil {
		return nil, err
	}

	var allVMs []VM
	for _, name := range deploymentNames {
		vms, err := u.getVMsByDeployment(ctx, name)
		if err != nil {
			return nil, err
		}
		allVMs = append(allVMs, vms...)
	}
	return allVMs, nil
}

func (u *usersSync) writeNATSConfigFile(cfg AuthorizationConfig) (bool, error) {
	// Use SetEscapeHTML(false) so that '>' in NATS subjects (e.g. "director.>")
	// is written literally rather than as the \u003e Unicode escape that
	// json.Marshal emits by default.  NATS's config parser does not support \u
	// escapes and rejects the file with a parse error if they are present.
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(cfg); err != nil {
		return false, err
	}
	// Encode appends a trailing newline; strip it for a consistent on-disk format.
	data := bytes.TrimRight(buf.Bytes(), "\n")
	path := u.natsConfigFilePath
	current, err := os.ReadFile(path)
	mode := os.FileMode(0644)
	switch {
	case err == nil:
		if bytes.Equal(current, data) {
			return false, nil
		}
		info, err := os.Stat(path)
		if err != nil {
			return false, err
		}
		mode = info.Mode().Perm()
	case !errors.Is(err, os.ErrNotExist):
		return false, err
	}

	tmp, err := os.CreateTemp(filepath.Dir(path), ".auth-*.tmp")
	if err != nil {
		return false, err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	_, err = tmp.Write(data)
	if err == nil {
		err = tmp.Chmod(mode)
	}
	closeErr := tmp.Close()
	if err != nil {
		return false, err
	}
	if closeErr != nil {
		return false, closeErr
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return false, err
	}
	return true, nil
}
