// Package keyvault signs with an EC key held in Azure Key Vault, as a
// crypto.Signer over Key Vault's REST API, and creates such keys.
package keyvault

import (
	"bytes"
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
	"strconv"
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

// call sends body (if not nil) as JSON to {BaseURL}/keys/{p}, retrying as
// described on Signer, and decodes the answer into out. attempt, when not
// zero, bounds each request. When ctx has a deadline, a wait that would end
// after it fails at once instead.
func (c *Client) call(ctx context.Context, method, p string, body, out any, attempt time.Duration) error {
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
	u := c.BaseURL + "/keys/" + p + "?api-version=" + APIVersion
	what := method + " " + c.BaseURL + "/keys/" + p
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
		return fmt.Errorf("keyvault: %s: %d %s: %s", what, status, http.StatusText(status), msg)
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
	p := url.PathEscape(key.Name) + "/" + url.PathEscape(key.Version)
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
	if err := c.call(ctx, "POST", url.PathEscape(name)+"/create", req, &b, 0); err != nil {
		return KeyRef{}, nil, err
	}
	if b.Key.Crv != curve {
		return KeyRef{}, nil, fmt.Errorf("keyvault: created a key on %q, asked for %q", b.Key.Crv, curve)
	}
	pub, err := b.Key.publicKey()
	if err != nil {
		return KeyRef{}, nil, err
	}
	version := path.Base(b.Key.Kid)
	if b.Key.Kid == "" || version == "" || version == name {
		return KeyRef{}, nil, fmt.Errorf("keyvault: no version in kid %q", b.Key.Kid)
	}
	return KeyRef{Name: name, Version: version}, pub, nil
}
