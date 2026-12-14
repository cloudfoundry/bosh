package natssync

import (
	"context"
	"crypto"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"golang.org/x/oauth2"
	"golang.org/x/oauth2/clientcredentials"
)

const tokenExpirationDeadline = 60 * time.Second

var errUAAToken = errors.New("failed to obtain token from UAA")

type infoResponse struct {
	UserAuthentication userAuthentication `json:"user_authentication"`
}

type userAuthentication struct {
	Type    string     `json:"type"`
	Options uaaOptions `json:"options"`
}

type uaaOptions struct {
	URL string `json:"url"`
}

type authProvider struct {
	info   infoResponse
	config DirectorConfig

	token      *oauth2.Token
	cfg        *clientcredentials.Config
	httpClient *http.Client
}

func newAuthProvider(info infoResponse, cfg DirectorConfig) *authProvider {
	return &authProvider{
		info:   info,
		config: cfg,
	}
}

func (a *authProvider) authHeader(ctx context.Context) (string, error) {
	if a.info.UserAuthentication.Type == "uaa" {
		return a.uaaTokenHeader(ctx, a.info.UserAuthentication.Options.URL)
	}
	return "Basic " + base64.StdEncoding.EncodeToString(
		[]byte(a.config.User+":"+a.config.Password)), nil
}

func (a *authProvider) uaaTokenHeader(ctx context.Context, uaaURL string) (string, error) {
	if a.token != nil && time.Until(a.token.Expiry) >= tokenExpirationDeadline {
		return formatBearer(a.token), nil
	}
	a.token = nil

	if a.cfg == nil {
		caPath, err := a.caFilePath()
		if err != nil {
			return "", err
		}
		httpClient, err := newHTTPClient(caPath)
		if err != nil {
			return "", fmt.Errorf("failed to build HTTP client for UAA: %w", err)
		}

		a.cfg = &clientcredentials.Config{
			ClientID:     a.config.ClientID,
			ClientSecret: a.config.ClientSecret,
			TokenURL:     strings.TrimSuffix(uaaURL, "/") + "/oauth/token",
		}
		a.httpClient = httpClient
	}

	tokenCtx := context.WithValue(ctx, oauth2.HTTPClient, a.httpClient)
	tok, err := a.cfg.Token(tokenCtx)
	if err != nil {
		return "", fmt.Errorf("%w: %w", errUAAToken, err)
	}

	expiry, err := jwtExpiry(tok.AccessToken)
	if err != nil {
		return "", fmt.Errorf("failed to decode token from UAA: %w", err)
	}

	// Verifying the signature guards against a forged token even when the TLS
	// channel is intact.
	if pubKey := strings.TrimSpace(a.config.UAAPublicKey); pubKey != "" {
		if err := verifyJWTRSASignature(tok.AccessToken, pubKey); err != nil {
			return "", fmt.Errorf("UAA JWT signature verification failed: %w", err)
		}
	}

	tok.Expiry = expiry
	a.token = tok
	return formatBearer(tok), nil
}

func jwtExpiry(token string) (time.Time, error) {
	parts := strings.Split(token, ".")
	if len(parts) < 2 || len(parts) > 3 {
		return time.Time{}, fmt.Errorf("invalid JWT: expected 2 or 3 parts, got %d", len(parts))
	}

	headerBytes, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return time.Time{}, fmt.Errorf("invalid JWT header encoding: %w", err)
	}
	var header map[string]json.RawMessage
	if err := json.Unmarshal(headerBytes, &header); err != nil {
		return time.Time{}, fmt.Errorf("invalid JWT header JSON: %w", err)
	}
	if header == nil {
		return time.Time{}, fmt.Errorf("invalid JWT: header must be a JSON object")
	}

	payloadBytes, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return time.Time{}, fmt.Errorf("invalid JWT payload encoding: %w", err)
	}
	var claims struct {
		Exp *float64 `json:"exp"`
	}
	if err := json.Unmarshal(payloadBytes, &claims); err != nil {
		return time.Time{}, fmt.Errorf("invalid JWT payload JSON: %w", err)
	}
	if claims.Exp == nil {
		return time.Time{}, fmt.Errorf("invalid JWT: exp claim is required")
	}
	return time.Unix(int64(*claims.Exp), 0), nil
}

// caFilePath prefers uaa_ca_cert when it points to a file that exists and has
// non-empty content; otherwise it falls back to director_ca_cert.
func (a *authProvider) caFilePath() (string, error) {
	for _, path := range []string{a.config.UAACACert, a.config.DirectorCACert} {
		usable, err := usableCAFile(path)
		if err != nil {
			return "", err
		}
		if usable {
			return path, nil
		}
	}
	return "", nil
}

// rsaJWTAlgorithms lists the RSASSA-PKCS1-v1.5 algorithms UAA signs with.
var rsaJWTAlgorithms = map[string]crypto.Hash{
	"RS256": crypto.SHA256,
	"RS384": crypto.SHA384,
	"RS512": crypto.SHA512,
}

// verifyJWTRSASignature verifies that the JWT was signed with the RSA private
// key corresponding to pemPublicKey.
func verifyJWTRSASignature(jwtToken, pemPublicKey string) error {
	parts := strings.SplitN(jwtToken, ".", 3)
	if len(parts) != 3 {
		return fmt.Errorf("invalid JWT: expected 3 parts, got %d", len(parts))
	}

	// Decode the header to determine the signing algorithm.
	headerBytes, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return fmt.Errorf("invalid JWT header encoding: %w", err)
	}
	var header struct {
		Alg string `json:"alg"`
	}
	if err := json.Unmarshal(headerBytes, &header); err != nil {
		return fmt.Errorf("invalid JWT header JSON: %w", err)
	}
	hash, ok := rsaJWTAlgorithms[header.Alg]
	if !ok {
		return fmt.Errorf("unsupported JWT algorithm %q: only RS256, RS384, RS512 are supported", header.Alg)
	}

	// Decode the signature.
	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return fmt.Errorf("invalid JWT signature encoding: %w", err)
	}

	// Hash the signing input (header + "." + payload).
	hasher := hash.New()
	hasher.Write([]byte(parts[0] + "." + parts[1]))
	digest := hasher.Sum(nil)

	// Parse the RSA public key from PEM.
	block, _ := pem.Decode([]byte(pemPublicKey))
	if block == nil {
		return fmt.Errorf("failed to decode PEM block from uaa_public_key")
	}
	rsaPub, err := parseRSAPublicKey(block)
	if err != nil {
		return err
	}

	return rsa.VerifyPKCS1v15(rsaPub, hash, digest, sig)
}

// parseRSAPublicKey accepts PKCS#1 ("RSA PUBLIC KEY") and PKIX ("PUBLIC KEY")
// encodings.
func parseRSAPublicKey(block *pem.Block) (*rsa.PublicKey, error) {
	if block.Type == "RSA PUBLIC KEY" {
		rsaPub, err := x509.ParsePKCS1PublicKey(block.Bytes)
		if err != nil {
			return nil, fmt.Errorf("failed to parse RSA public key: %w", err)
		}
		return rsaPub, nil
	}

	pub, err := x509.ParsePKIXPublicKey(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("failed to parse RSA public key: %w", err)
	}
	rsaPub, ok := pub.(*rsa.PublicKey)
	if !ok {
		return nil, fmt.Errorf("uaa_public_key is not an RSA public key")
	}
	return rsaPub, nil
}

func formatBearer(tok *oauth2.Token) string {
	return "Bearer " + tok.AccessToken
}

func parseInfoResponse(body []byte) (infoResponse, error) {
	var info infoResponse
	if err := json.Unmarshal(body, &info); err != nil {
		return infoResponse{}, err
	}
	return info, nil
}
