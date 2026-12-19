package director

import (
	"bytes"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/cloudfoundry/bosh/src/bosh-monitor/pkg/events"
)

type Config struct {
	Endpoint       string
	User           string
	Password       string
	ClientID       string
	ClientSecret   string
	DirectorCACert string
	UAACACert      string
	UAAPublicKey   string
}

type Client struct {
	endpoint string
	cfg      Config
	logger   *slog.Logger
	client   *http.Client

	authMu       sync.Mutex
	authProvider *AuthProvider
}

func NewClient(cfg Config, logger *slog.Logger) *Client {
	return &Client{
		endpoint: cfg.Endpoint,
		cfg:      cfg,
		logger:   logger,
		client: &http.Client{
			Transport: &http.Transport{
				TLSClientConfig: tlsConfigForCAFile(cfg.DirectorCACert, logger),
			},
			Timeout: 30 * time.Second,
		},
	}
}

func tlsConfigForCAFile(caCertPath string, logger *slog.Logger) *tls.Config {
	cfg := &tls.Config{}
	if caCertPath == "" {
		return cfg
	}

	pem, err := os.ReadFile(caCertPath)
	if err != nil {
		if logger != nil {
			logger.Warn("Failed to read director CA cert; falling back to system trust store",
				"path", caCertPath, "error", err)
		}
		return cfg
	}
	if len(strings.TrimSpace(string(pem))) == 0 {
		return cfg
	}

	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(pem) {
		if logger != nil {
			logger.Warn("Director CA cert did not contain any usable PEM blocks; falling back to system trust store",
				"path", caCertPath)
		}
		return cfg
	}

	cfg.RootCAs = pool
	return cfg
}

func usableCACertFile(path string) bool {
	if path == "" {
		return false
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	return len(strings.TrimSpace(string(data))) > 0
}

func (c *Client) Deployments() ([]Deployment, error) {
	body, status, err := c.do("GET", "/deployments?exclude_configs=true&exclude_releases=true&exclude_stemcells=true", nil, true)
	if err != nil {
		return nil, fmt.Errorf("unable to send get /deployments to director: %w", err)
	}
	if status != 200 {
		return nil, fmt.Errorf("cannot get deployments from director at %s/deployments?exclude_configs=true&exclude_releases=true&exclude_stemcells=true: %d %s", c.endpoint, status, body)
	}
	var deployments []Deployment
	if err := json.Unmarshal([]byte(body), &deployments); err != nil {
		return nil, fmt.Errorf("cannot parse director response: %w", err)
	}
	return deployments, nil
}

func (c *Client) ResurrectionConfig() ([]ResurrectionConfig, error) {
	body, status, err := c.do("GET", "/configs?type=resurrection&latest=true", nil, true)
	if err != nil {
		return nil, fmt.Errorf("unable to send get /configs to director: %w", err)
	}
	if status != 200 {
		return nil, fmt.Errorf("cannot get resurrection config from director at %s/configs?type=resurrection&latest=true: %d %s", c.endpoint, status, body)
	}
	var configs []ResurrectionConfig
	if err := json.Unmarshal([]byte(body), &configs); err != nil {
		return nil, fmt.Errorf("cannot parse director response: %w", err)
	}
	return configs, nil
}

func (c *Client) GetDeploymentInstances(name string) ([]Instance, error) {
	path := fmt.Sprintf("/deployments/%s/instances", url.PathEscape(name))
	body, status, err := c.do("GET", path, nil, true)
	if err != nil {
		return nil, fmt.Errorf("unable to send get %s to director: %w", path, err)
	}
	if status != 200 {
		return nil, fmt.Errorf("cannot get deployment '%s' from director at %s%s: %d %s", name, c.endpoint, path, status, body)
	}
	var instances []Instance
	if err := json.Unmarshal([]byte(body), &instances); err != nil {
		return nil, fmt.Errorf("cannot parse director response: %w", err)
	}
	return instances, nil
}

func (c *Client) ScanAndFixQueued(deployment string) (bool, error) {
	query := url.Values{"deployment": {deployment}, "state": {"queued,processing"}, "verbose": {"2"}}
	body, status, err := c.do("GET", "/tasks?"+query.Encode(), nil, true)
	if err != nil {
		return false, err
	}
	if status != 200 {
		return true, nil
	}
	var tasks []struct {
		Description string `json:"description"`
	}
	if err := json.Unmarshal([]byte(body), &tasks); err != nil {
		return false, fmt.Errorf("cannot parse director response: %w", err)
	}
	for _, task := range tasks {
		if task.Description == "scan and fix" {
			return true, nil
		}
	}
	return false, nil
}

func (c *Client) ScanAndFix(deployment string, jobsToInstanceIDs map[string][]string) error {
	payload, err := json.Marshal(map[string]interface{}{"jobs": jobsToInstanceIDs})
	if err != nil {
		return err
	}
	path := fmt.Sprintf("/deployments/%s/scan_and_fix", url.PathEscape(deployment))
	body, status, err := c.do("PUT", path, bytes.NewReader(payload), true)
	if err != nil {
		return err
	}
	if status >= 400 {
		return fmt.Errorf("cannot scan and fix deployment '%s' at %s%s: %d %s", deployment, c.endpoint, path, status, body)
	}
	return nil
}

func (c *Client) CreateAlertEvent(alert *events.Alert) error {
	var instance interface{}
	if alert.Job != "" && alert.InstanceID != "" {
		instance = alert.Job + "/" + alert.InstanceID
	}
	createdAt := alert.CreatedAt
	if createdAt.IsZero() {
		createdAt = time.Now()
	}
	payload, err := json.Marshal(map[string]interface{}{
		"timestamp":   strconv.FormatInt(createdAt.Unix(), 10),
		"action":      "create",
		"object_type": "alert",
		"object_name": alert.ID(),
		"deployment":  alert.Deployment,
		"instance":    instance,
		"context":     map[string]string{"message": alert.Title + ". " + alert.String()},
	})
	if err != nil {
		return err
	}
	body, status, err := c.do("POST", "/events", bytes.NewReader(payload), true)
	if err != nil {
		return err
	}
	if status >= 400 {
		return fmt.Errorf("cannot create event at %s/events: %d %s", c.endpoint, status, body)
	}
	return nil
}

func (c *Client) Info() (map[string]interface{}, error) {
	body, status, err := c.do("GET", "/info", nil, false)
	if err != nil {
		return nil, fmt.Errorf("unable to send get /info to director: %w", err)
	}
	if status != 200 {
		return nil, fmt.Errorf("cannot get status from director: %d %s", status, body)
	}
	var result map[string]interface{}
	if err := json.Unmarshal([]byte(body), &result); err != nil {
		return nil, fmt.Errorf("cannot parse director response: %w", err)
	}
	return result, nil
}

func (c *Client) do(method, path string, body io.Reader, auth bool) (string, int, error) {
	fullURL := c.endpoint + path

	req, err := http.NewRequest(method, fullURL, body)
	if err != nil {
		return "", 0, fmt.Errorf("invalid URI: %s", fullURL)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if auth {
		if authHeader := c.getAuthHeader(); authHeader != "" {
			req.Header.Set("Authorization", authHeader)
		}
	}

	resp, err := c.client.Do(req)
	if err != nil {
		return "", 0, fmt.Errorf("unable to send %s %s to director: %w", method, path, err)
	}
	defer resp.Body.Close()

	respBody, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", resp.StatusCode, fmt.Errorf("failed to read response: %w", err)
	}

	return string(respBody), resp.StatusCode, nil
}

func (c *Client) getAuthHeader() string {
	c.authMu.Lock()
	provider := c.authProvider
	if provider == nil {
		info, err := c.Info()
		if err != nil {
			c.authMu.Unlock()
			c.logger.Error("Failed to get director info for auth", "error", err)
			return ""
		}
		provider = NewAuthProvider(info, c.cfg, c.logger)
		c.authProvider = provider
	}
	c.authMu.Unlock()
	return provider.AuthHeader()
}
