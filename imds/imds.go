// Package imds tells whether this is an Azure VM and gets managed identity
// tokens and the VM's user data from Azure's instance metadata service.
package imds

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"sync"
	"time"
)

// DefaultURL is where IMDS listens on every Azure VM.
const DefaultURL = "http://169.254.169.254"

// Resources a token can be asked for.
const (
	ResourceMonitor  = "https://monitor.azure.com"
	ResourceKeyVault = "https://vault.azure.net"
)

// TokenSource gets a token for Resource from IMDS for the VM's managed
// identity and caches it until 5 minutes before it expires.
type TokenSource struct {
	IMDS     string           // empty means DefaultURL
	Resource string           // required
	ClientID string           // optional: picks one of several user-assigned identities
	HTTP     *http.Client     // nil means a client with a 10 s timeout
	Now      func() time.Time // nil means time.Now

	mu      sync.Mutex
	token   string
	expires time.Time
}

var defaultHTTP = &http.Client{Timeout: 10 * time.Second}

// Token returns the cached token, fetching a new one when needed. The lock is
// held across the fetch so concurrent callers share one request.
func (s *TokenSource) Token(ctx context.Context) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now, base, hc := s.Now, s.IMDS, s.HTTP
	if now == nil {
		now = time.Now
	}
	if base == "" {
		base = DefaultURL
	}
	if hc == nil {
		hc = defaultHTTP
	}
	if s.token != "" && now().Add(5*time.Minute).Before(s.expires) {
		return s.token, nil
	}
	if s.Resource == "" {
		return "", errors.New("imds token: no resource")
	}
	q := url.Values{"api-version": {"2018-02-01"}, "resource": {s.Resource}}
	if s.ClientID != "" {
		q.Set("client_id", s.ClientID)
	}
	req, err := http.NewRequestWithContext(ctx, "GET", base+"/metadata/identity/oauth2/token?"+q.Encode(), nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Metadata", "true")
	resp, err := hc.Do(req)
	if err != nil {
		return "", fmt.Errorf("imds token: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 200))
		return "", fmt.Errorf("imds token: %s: %s", resp.Status, body)
	}
	var t struct {
		AccessToken string `json:"access_token"`
		ExpiresOn   string `json:"expires_on"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&t); err != nil {
		return "", fmt.Errorf("imds token: %w", err)
	}
	sec, err := strconv.ParseInt(t.ExpiresOn, 10, 64)
	if err != nil || t.AccessToken == "" {
		return "", fmt.Errorf("imds token: bad answer (expires_on %q, token empty %v)", t.ExpiresOn, t.AccessToken == "")
	}
	s.token, s.expires = t.AccessToken, time.Unix(sec, 0)
	return s.token, nil
}

// Invalidate drops the cached token, e.g. after the ingestion API answers 401.
func (s *TokenSource) Invalidate() {
	s.mu.Lock()
	s.token = ""
	s.mu.Unlock()
}
