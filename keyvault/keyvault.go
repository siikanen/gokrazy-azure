// Package keyvault signs with an EC key held in Azure Key Vault, as a
// crypto.Signer over Key Vault's REST API, creates and finds such keys, and
// reads and writes secrets.
package keyvault

import (
	"bytes"
	"cmp"
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"
)

// APIVersion is the Key Vault REST API version every request asks for.
const APIVersion = "7.4"

// TokenSource hands out bearer tokens for Key Vault (resource
// https://vault.azure.net). *imds.TokenSource is one.
type TokenSource interface {
	Token(ctx context.Context) (string, error)
	Invalidate()
}

// StaticToken is a TokenSource for a token obtained elsewhere (an operator's
// `az account get-access-token`). Invalidate does nothing.
type StaticToken string

func (t StaticToken) Token(context.Context) (string, error) { return string(t), nil }
func (StaticToken) Invalidate()                             {}

// KeyRef names one version of a key.
type KeyRef struct{ Name, Version string }

// Client talks to one vault.
type Client struct {
	BaseURL string // VaultURL(name), or a fake's URL
	Tokens  TokenSource
	HTTP    *http.Client                         // nil means a client with a 30 s timeout
	Sleep   func(context.Context, time.Duration) // nil means a real sleep

	// SignTimeout is the total time one Sign call may take, including
	// retries and the waits between them. Zero means 60 s.
	SignTimeout time.Duration
}

// VaultURL is the base URL of the vault called name.
func VaultURL(name string) string { return "https://" + name + ".vault.azure.net" }

// retries is how often a 429 or 5xx answer is retried, after waits of
// 1 s, 2 s, 4 s and 8 s unless Retry-After says otherwise.
const retries = 4

// attemptTimeout bounds each request of a Sign, which has no context.
const attemptTimeout = 30 * time.Second

// defaultSignTimeout bounds a whole Sign when SignTimeout is zero.
const defaultSignTimeout = 60 * time.Second

var defaultHTTP = &http.Client{Timeout: 30 * time.Second}

// ErrNotFound is what a 404 answer's *ResponseError is.
var ErrNotFound = errors.New("keyvault: not found")

// ErrForbidden is what a 403 answer's *ResponseError is, and a 401 answer's
// after a new token was refused too.
var ErrForbidden = errors.New("keyvault: not allowed")

// ResponseError is an answer that was not 200 and was not retried away.
type ResponseError struct {
	What    string // "GET https://v.vault.azure.net/keys/root-ca"
	Status  int
	Message string // at most 200 bytes of the body
}

func (e *ResponseError) Error() string {
	return fmt.Sprintf("keyvault: %s: %d %s: %s", e.What, e.Status, http.StatusText(e.Status), e.Message)
}

// Is reports ErrNotFound for a 404 and ErrForbidden for a 401 or 403.
func (e *ResponseError) Is(target error) bool {
	switch target {
	case ErrNotFound:
		return e.Status == http.StatusNotFound
	case ErrForbidden:
		return e.Status == http.StatusUnauthorized || e.Status == http.StatusForbidden
	}
	return false
}

// call sends body (if not nil) as JSON to {BaseURL}/{p}, where p starts
// "keys/" or "secrets/", retrying as described on Signer, and decodes the
// answer into out. attempt, when not zero, bounds each request. When ctx has
// a deadline, a wait that would end after it fails at once instead. An
// answer that is not 200 in the end is a *ResponseError.
func (c *Client) call(ctx context.Context, method, p string, body, out any, attempt time.Duration) error {
	u := c.BaseURL + "/" + p
	return c.callURL(ctx, method, u+"?api-version="+APIVersion, method+" "+u, body, out, attempt)
}

// callURL is call for the full URL u, named what in errors.
func (c *Client) callURL(ctx context.Context, method, u, what string, body, out any, attempt time.Duration) error {
	if c.Tokens == nil {
		return errors.New("keyvault: Client.Tokens is nil")
	}
	var payload []byte
	if body != nil {
		var err error
		if payload, err = json.Marshal(body); err != nil {
			return err
		}
	}
	reauthed := false
	wait := time.Second
	for try := 0; ; try++ {
		status, retryAfter, msg, err := c.once(ctx, method, u, payload, out, attempt)
		if err != nil {
			return fmt.Errorf("keyvault: %s: %w", what, err)
		}
		switch {
		case status == http.StatusOK:
			return nil
		case status == http.StatusUnauthorized && !reauthed:
			reauthed = true
			c.Tokens.Invalidate()
			try--
			continue
		case (status == http.StatusTooManyRequests || status >= 500) && try < retries:
			d := wait
			asked := false
			if s, err := strconv.Atoi(retryAfter); err == nil && s >= 0 {
				d, asked = time.Duration(s)*time.Second, true
			}
			if deadline, ok := ctx.Deadline(); ok && d > time.Until(deadline) {
				if asked {
					return fmt.Errorf("keyvault: %s: %d %s: Key Vault asked for a wait of %d seconds, beyond the signing budget",
						what, status, http.StatusText(status), int(d/time.Second))
				}
				return fmt.Errorf("keyvault: %s: %d %s: a wait of %d seconds before retrying is beyond the signing budget",
					what, status, http.StatusText(status), int(d/time.Second))
			}
			c.sleep(ctx, d)
			if err := ctx.Err(); err != nil {
				return fmt.Errorf("keyvault: %s: %w", what, err)
			}
			wait *= 2
			continue
		}
		return &ResponseError{What: what, Status: status, Message: string(msg)}
	}
}

// once sends one request. A non-200 answer is no error: it returns its
// status, Retry-After and at most 200 bytes of its body.
func (c *Client) once(ctx context.Context, method, u string, payload []byte, out any, attempt time.Duration) (int, string, []byte, error) {
	if attempt > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, attempt)
		defer cancel()
	}
	tok, err := c.Tokens.Token(ctx)
	if err != nil {
		return 0, "", nil, err
	}
	var rd io.Reader
	if payload != nil {
		rd = bytes.NewReader(payload)
	}
	req, err := http.NewRequestWithContext(ctx, method, u, rd)
	if err != nil {
		return 0, "", nil, err
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	hc := c.HTTP
	if hc == nil {
		hc = defaultHTTP
	}
	resp, err := hc.Do(req)
	if err != nil {
		return 0, "", nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 200))
		return resp.StatusCode, resp.Header.Get("Retry-After"), msg, nil
	}
	if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
		return 0, "", nil, fmt.Errorf("bad answer: %w", err)
	}
	return http.StatusOK, "", nil, nil
}

func (c *Client) sleep(ctx context.Context, d time.Duration) {
	if c.Sleep != nil {
		c.Sleep(ctx, d)
		return
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
	case <-ctx.Done():
	}
}

// jwk is the part of Key Vault's JsonWebKey this package reads.
type jwk struct {
	Kid string `json:"kid"`
	Kty string `json:"kty"`
	Crv string `json:"crv"`
	X   string `json:"x"`
	Y   string `json:"y"`
}

// curves maps Key Vault's curve names to the curve, the signing algorithm
// and its hash.
var curves = map[string]struct {
	curve elliptic.Curve
	alg   string
	hash  crypto.Hash
}{
	"P-256": {elliptic.P256(), "ES256", crypto.SHA256},
	"P-384": {elliptic.P384(), "ES384", crypto.SHA384},
	"P-521": {elliptic.P521(), "ES512", crypto.SHA512},
}

func (k jwk) publicKey() (*ecdsa.PublicKey, error) {
	if k.Kty != "EC" && k.Kty != "EC-HSM" {
		return nil, fmt.Errorf("keyvault: key type %q, want EC or EC-HSM", k.Kty)
	}
	cv, ok := curves[k.Crv]
	if !ok {
		return nil, fmt.Errorf("keyvault: curve %q, want P-256, P-384 or P-521", k.Crv)
	}
	x, errX := base64.RawURLEncoding.DecodeString(k.X)
	y, errY := base64.RawURLEncoding.DecodeString(k.Y)
	size := (cv.curve.Params().BitSize + 7) / 8
	if errX != nil || errY != nil || len(x) > size || len(y) > size {
		return nil, fmt.Errorf("keyvault: bad %s point", k.Crv)
	}
	// A coordinate may come without its leading zero bytes: pad it back to
	// the curve's size. ParseUncompressedPublicKey checks the point.
	pt := make([]byte, 1+2*size)
	pt[0] = 4
	copy(pt[1+size-len(x):1+size], x)
	copy(pt[1+2*size-len(y):], y)
	pub, err := ecdsa.ParseUncompressedPublicKey(cv.curve, pt)
	if err != nil {
		return nil, fmt.Errorf("keyvault: %w", err)
	}
	return pub, nil
}

// Signer reads the key's public half once. It fails when key.Version is
// empty, or when the key is not an EC key on P-256, P-384 or P-521.
//
// Every request carries a token from c.Tokens. A 401 answer invalidates the
// token and is retried once; 429 and 5xx answers are retried up to 4 times,
// after 1, 2, 4 and 8 s or what Retry-After asks; any other status fails at
// once. Transport errors and errors getting a token are not retried.
//
// The returned signer's Sign takes at most c.SignTimeout (60 s when zero),
// retries and waits included, and each request at most 30 s of that. When
// Key Vault asks for a wait beyond what is left, Sign fails at once rather
// than wait. Any error from Sign is safe to retry later: nothing is signed
// that the caller does not get back.
func (c *Client) Signer(ctx context.Context, key KeyRef) (crypto.Signer, error) {
	if key.Name == "" || key.Version == "" {
		return nil, errors.New("keyvault: a key name and version are required")
	}
	var b struct{ Key jwk }
	p := "keys/" + url.PathEscape(key.Name) + "/" + url.PathEscape(key.Version)
	if err := c.call(ctx, "GET", p, nil, &b, 0); err != nil {
		return nil, err
	}
	pub, err := b.Key.publicKey()
	if err != nil {
		return nil, err
	}
	return &signer{c: c, path: p + "/sign", pub: pub, alg: curves[b.Key.Crv].alg, hash: curves[b.Key.Crv].hash}, nil
}

// CreateECKey creates an HSM key: kty "EC-HSM", the given curve ("P-384"),
// key_ops ["sign","verify"], attributes.exportable false. It returns the
// new version. A 5xx answer is retried, so a create that worked but was
// answered with an error can leave an extra key version behind; the version
// returned is the one whose create succeeded.
func (c *Client) CreateECKey(ctx context.Context, name, curve string) (KeyRef, crypto.PublicKey, error) {
	req := map[string]any{
		"kty":        "EC-HSM",
		"crv":        curve,
		"key_ops":    []string{"sign", "verify"},
		"attributes": map[string]bool{"exportable": false},
	}
	var b struct{ Key jwk }
	if err := c.call(ctx, "POST", "keys/"+url.PathEscape(name)+"/create", req, &b, 0); err != nil {
		return KeyRef{}, nil, err
	}
	if b.Key.Crv != curve {
		return KeyRef{}, nil, fmt.Errorf("keyvault: created a key on %q, asked for %q", b.Key.Crv, curve)
	}
	return b.Key.refAndPublicKey(name)
}

// refAndPublicKey returns the version k's kid names, and k's public half.
func (k jwk) refAndPublicKey(name string) (KeyRef, crypto.PublicKey, error) {
	pub, err := k.publicKey()
	if err != nil {
		return KeyRef{}, nil, err
	}
	ref, err := kidRef(name, k.Kid)
	if err != nil {
		return KeyRef{}, nil, err
	}
	return ref, pub, nil
}

// kidRef reads the version off the end of kid, ".../keys/{name}/{version}".
func kidRef(name, kid string) (KeyRef, error) {
	version := path.Base(kid)
	if kid == "" || version == "" || version == name {
		return KeyRef{}, fmt.Errorf("keyvault: no version in kid %q", kid)
	}
	return KeyRef{Name: name, Version: version}, nil
}

// KeyInfo describes one version of a key.
type KeyInfo struct {
	Ref        KeyRef
	Public     crypto.PublicKey
	Type       string // Key Vault's kty: "EC-HSM" for an HSM key, "EC" for a software key
	Exportable bool   // the key's attributes.exportable; false when the vault does not say
}

// keyBundle is the part of Key Vault's KeyBundle this package reads.
type keyBundle struct {
	Key        jwk `json:"key"`
	Attributes struct {
		Exportable bool `json:"exportable"`
	} `json:"attributes"`
}

// info is b as a KeyInfo for the key called name.
func (b keyBundle) info(name string) (KeyInfo, error) {
	ref, pub, err := b.Key.refAndPublicKey(name)
	if err != nil {
		return KeyInfo{}, err
	}
	return KeyInfo{Ref: ref, Public: pub, Type: b.Key.Kty, Exportable: b.Attributes.Exportable}, nil
}

// LatestKey describes the newest version of the key called name. A key that
// does not exist is ErrNotFound.
func (c *Client) LatestKey(ctx context.Context, name string) (KeyInfo, error) {
	var b keyBundle
	if err := c.call(ctx, "GET", "keys/"+url.PathEscape(name), nil, &b, 0); err != nil {
		return KeyInfo{}, err
	}
	return b.info(name)
}

// KeyInfo describes the given version of a key. It fails when key.Version
// is empty. A key or version that does not exist is ErrNotFound.
func (c *Client) KeyInfo(ctx context.Context, key KeyRef) (KeyInfo, error) {
	if key.Name == "" || key.Version == "" {
		return KeyInfo{}, errors.New("keyvault: a key name and version are required")
	}
	var b keyBundle
	if err := c.call(ctx, "GET", "keys/"+url.PathEscape(key.Name)+"/"+url.PathEscape(key.Version), nil, &b, 0); err != nil {
		return KeyInfo{}, err
	}
	info, err := b.info(key.Name)
	if err != nil {
		return KeyInfo{}, err
	}
	if info.Ref != key {
		return KeyInfo{}, fmt.Errorf("keyvault: asked for version %s of key %s, got %s", key.Version, key.Name, info.Ref.Version)
	}
	return info, nil
}

// maxVersionPages bounds how many pages KeyVersions reads.
const maxVersionPages = 20

// KeyVersions returns the enabled versions of the key called name, newest
// first.
func (c *Client) KeyVersions(ctx context.Context, name string) ([]KeyRef, error) {
	type item struct {
		Kid        string `json:"kid"`
		Attributes struct {
			Enabled bool  `json:"enabled"`
			Created int64 `json:"created"`
		} `json:"attributes"`
	}
	var items []item
	next := ""
	for page := 0; ; page++ {
		if page == maxVersionPages {
			return nil, fmt.Errorf("keyvault: key %s has more than %d pages of versions", name, maxVersionPages)
		}
		var b struct {
			Value    []item  `json:"value"`
			NextLink *string `json:"nextLink"`
		}
		var err error
		if next == "" {
			err = c.call(ctx, "GET", "keys/"+url.PathEscape(name)+"/versions", nil, &b, 0)
		} else {
			u, _, _ := strings.Cut(next, "?")
			err = c.callURL(ctx, "GET", next, "GET "+u, nil, &b, 0)
		}
		if err != nil {
			return nil, err
		}
		items = append(items, b.Value...)
		if b.NextLink == nil || *b.NextLink == "" {
			break
		}
		// The bearer token goes along with the next request: only to this vault.
		if !sameOrigin(c.BaseURL, *b.NextLink) {
			return nil, fmt.Errorf("keyvault: nextLink %q is outside %s", *b.NextLink, c.BaseURL)
		}
		next = *b.NextLink
	}
	slices.SortStableFunc(items, func(a, b item) int { return cmp.Compare(b.Attributes.Created, a.Attributes.Created) })
	var refs []KeyRef
	for _, it := range items {
		if !it.Attributes.Enabled {
			continue
		}
		ref, err := kidRef(name, it.Kid)
		if err != nil {
			return nil, err
		}
		refs = append(refs, ref)
	}
	return refs, nil
}

// sameOrigin reports whether link has base's scheme, host name and port,
// a missing port being the scheme's default (443 for https, 80 for http).
func sameOrigin(base, link string) bool {
	b, errB := url.Parse(base)
	l, errL := url.Parse(link)
	if errB != nil || errL != nil || b.Host == "" || l.Host == "" || l.User != nil {
		return false
	}
	port := func(u *url.URL) string {
		if p := u.Port(); p != "" {
			return p
		}
		switch strings.ToLower(u.Scheme) {
		case "https":
			return "443"
		case "http":
			return "80"
		}
		return ""
	}
	return strings.EqualFold(b.Scheme, l.Scheme) && strings.EqualFold(b.Hostname(), l.Hostname()) &&
		port(b) != "" && port(b) == port(l)
}

// GetSecret returns the newest value of the secret called name. A secret
// that does not exist is ErrNotFound.
func (c *Client) GetSecret(ctx context.Context, name string) (string, error) {
	var b struct {
		Value string `json:"value"`
	}
	if err := c.call(ctx, "GET", "secrets/"+url.PathEscape(name), nil, &b, 0); err != nil {
		return "", err
	}
	return b.Value, nil
}

// SetSecret stores value as a new version of the secret called name.
func (c *Client) SetSecret(ctx context.Context, name, value, contentType string) error {
	req := map[string]string{"value": value, "contentType": contentType}
	var b struct{}
	return c.call(ctx, "PUT", "secrets/"+url.PathEscape(name), req, &b, 0)
}
