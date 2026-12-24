package wekahome

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/google/uuid"
)

const defaultBaseURL = "https://api.home.weka.io"

var (
	ErrEmptySnapshot     = errors.New("snapshot has no instances: WEKA Home rejects it and it would mark every stored instance deleted")
	errUnauthorized      = errors.New("WEKA Home rejected the deployment credentials")
	errAlreadyRegistered = errors.New("deployment is already registered")
)

type Credentials struct {
	DeploymentId  string `json:"deployment_id"`
	PrivateKeyPem string `json:"private_key_pem"`
}

func newCredentials() (Credentials, error) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return Credentials{}, fmt.Errorf("generating RSA key: %w", err)
	}
	keyPem := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})
	return Credentials{DeploymentId: uuid.NewString(), PrivateKeyPem: string(keyPem)}, nil
}

type CredentialStore interface {
	// Load returns found=false (and err=nil) when nothing has been stored yet.
	Load(ctx context.Context) (creds Credentials, found bool, err error)
	Save(ctx context.Context, creds Credentials) error
}

type client struct {
	baseURL      string
	httpClient   *http.Client
	deploymentId string
	key          *rsa.PrivateKey
}

func newClient(baseURL, proxyURL string, creds Credentials) (*client, error) {
	if creds.DeploymentId == "" {
		return nil, errors.New("empty deployment id")
	}
	key, err := parsePrivateKey(creds.PrivateKeyPem)
	if err != nil {
		return nil, err
	}
	if baseURL == "" {
		baseURL = defaultBaseURL
	}
	httpClient := &http.Client{Timeout: 10 * time.Second}
	if proxyURL != "" {
		u, err := url.Parse(proxyURL)
		if err != nil {
			return nil, fmt.Errorf("invalid proxy url: %w", err)
		}
		transport := http.DefaultTransport.(*http.Transport).Clone()
		transport.Proxy = http.ProxyURL(u)
		httpClient.Transport = transport
	}
	return &client{
		baseURL:      strings.TrimRight(baseURL, "/"),
		httpClient:   httpClient,
		deploymentId: creds.DeploymentId,
		key:          key,
	}, nil
}

func parsePrivateKey(pemStr string) (*rsa.PrivateKey, error) {
	block, _ := pem.Decode([]byte(pemStr))
	if block == nil {
		return nil, errors.New("private key is not PEM encoded")
	}
	if block.Type != "RSA PRIVATE KEY" {
		return nil, fmt.Errorf("unsupported PEM block type %q", block.Type)
	}
	key, err := x509.ParsePKCS1PrivateKey(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("parsing PKCS#1 private key: %w", err)
	}
	return key, nil
}

func (c *client) register(ctx context.Context) error {
	pubDer, err := x509.MarshalPKIXPublicKey(&c.key.PublicKey)
	if err != nil {
		return fmt.Errorf("encoding public key: %w", err)
	}
	body, err := json.Marshal(map[string]string{
		"deployment_id":   c.deploymentId,
		"deployment_type": "cloud",
		"public_key":      string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: pubDer})),
	})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/api/v4/deployments/register", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	status, respBody, err := c.do(req)
	if err != nil {
		return fmt.Errorf("registering deployment: %w", err)
	}
	switch status {
	case http.StatusOK, http.StatusCreated:
		return nil
	case http.StatusConflict:
		return fmt.Errorf("%w: %s", errAlreadyRegistered, respBody)
	}
	return fmt.Errorf("registering deployment: status %d: %s", status, respBody)
}

func (c *client) sendSnapshot(ctx context.Context, s Snapshot) error {
	if s.Len() == 0 {
		return ErrEmptySnapshot
	}
	raw, err := json.Marshal(s)
	if err != nil {
		return err
	}
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	if _, err := zw.Write(raw); err != nil {
		return err
	}
	if err := zw.Close(); err != nil {
		return err
	}
	srt, err := c.srt(time.Now())
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/api/v4/deployments/"+c.deploymentId+"/snapshot", &buf)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Content-Encoding", "gzip")
	req.Header.Set("Authorization", "SRT "+srt)
	status, respBody, err := c.do(req)
	if err != nil {
		return fmt.Errorf("sending snapshot: %w", err)
	}
	switch status {
	case http.StatusOK:
		return nil
	case http.StatusUnauthorized:
		return fmt.Errorf("%w: %s", errUnauthorized, respBody)
	}
	return fmt.Errorf("sending snapshot: status %d: %s", status, respBody)
}

func (c *client) do(req *http.Request) (int, string, error) {
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return 0, "", err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1024))
	if err != nil {
		return resp.StatusCode, "", err
	}
	return resp.StatusCode, string(body), nil
}

func (c *client) srt(now time.Time) (string, error) {
	header, err := json.Marshal(map[string]string{"alg": "RS256", "typ": "JWT"})
	if err != nil {
		return "", err
	}
	claims, err := json.Marshal(map[string]any{
		"iss": c.deploymentId,
		"iat": now.Unix(),
		"exp": now.Add(5 * time.Minute).Unix(),
	})
	if err != nil {
		return "", err
	}
	enc := base64.RawURLEncoding
	signingInput := enc.EncodeToString(header) + "." + enc.EncodeToString(claims)
	digest := sha256.Sum256([]byte(signingInput))
	sig, err := rsa.SignPKCS1v15(rand.Reader, c.key, crypto.SHA256, digest[:])
	if err != nil {
		return "", fmt.Errorf("signing SRT: %w", err)
	}
	return signingInput + "." + enc.EncodeToString(sig), nil
}

// Report registers the deployment on first run, or again after a 401, and
// sends the snapshot. It makes at most one register and two sendSnapshot calls.
// Callers must serialize runs while the store is still empty, or overlapping
// first runs each register a deployment.
func Report(ctx context.Context, baseURL, proxyURL string, store CredentialStore, snapshot Snapshot) error {
	if snapshot.Len() == 0 {
		return ErrEmptySnapshot
	}
	creds, found, err := store.Load(ctx)
	if err != nil {
		return fmt.Errorf("loading WEKA Home credentials: %w", err)
	}
	if !found {
		creds, err = newCredentials()
		if err != nil {
			return err
		}
	}
	c, err := newClient(baseURL, proxyURL, creds)
	if err != nil {
		return err
	}
	if !found {
		// save before registering: a failed register is retried with these credentials after the next run's 401
		if err := store.Save(ctx, creds); err != nil {
			return fmt.Errorf("saving credentials of new deployment %s: %w", creds.DeploymentId, err)
		}
		if err := c.register(ctx); err != nil {
			return fmt.Errorf("registering new deployment %s: %w", creds.DeploymentId, err)
		}
	}
	err = c.sendSnapshot(ctx, snapshot)
	if !found || !errors.Is(err, errUnauthorized) {
		return err
	}
	if err := c.register(ctx); err != nil {
		if errors.Is(err, errAlreadyRegistered) {
			return fmt.Errorf("deployment %s is registered with a different key: %w", creds.DeploymentId, err)
		}
		return err
	}
	return c.sendSnapshot(ctx, snapshot)
}
