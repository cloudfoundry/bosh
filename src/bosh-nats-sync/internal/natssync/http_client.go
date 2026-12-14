package natssync

import (
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"

	"code.cloudfoundry.org/tlsconfig"
)

const httpClientTimeout = 30 * time.Second

func usableCAFile(path string) (bool, error) {
	if path == "" {
		return false, nil
	}
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("cannot read CA certificate %q: %w", path, err)
	}
	return len(strings.TrimSpace(string(data))) > 0, nil
}

// newHTTPClient trusts caPath when non-empty and the system store otherwise.
func newHTTPClient(caPath string) (*http.Client, error) {
	var clientOpts []tlsconfig.ClientOption
	if caPath != "" {
		clientOpts = append(clientOpts, tlsconfig.WithAuthorityFromFile(caPath))
	}

	tlsCfg, err := tlsconfig.Build(tlsconfig.WithExternalServiceDefaults()).Client(clientOpts...)
	if err != nil {
		return nil, fmt.Errorf("failed to build TLS config for CA cert %q: %w", caPath, err)
	}

	return &http.Client{
		Timeout:   httpClientTimeout,
		Transport: &http.Transport{TLSClientConfig: tlsCfg},
	}, nil
}
