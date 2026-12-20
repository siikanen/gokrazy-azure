package keyvault_test

import (
	"bytes"
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/sha512"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/siikanen/gokrazy-azure/imds"
	"github.com/siikanen/gokrazy-azure/keyvault"
	"github.com/siikanen/gokrazy-azure/keyvault/kvfake"
)

var _ keyvault.TokenSource = (*imds.TokenSource)(nil)

var testKey = func() *ecdsa.PrivateKey {
	k, err := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	if err != nil {
		panic(err)
	}
	return k
}()

var ref = keyvault.KeyRef{Name: kvfake.KeyName, Version: kvfake.Version}

// sleeps records the waits a Client asks for instead of waiting.
type sleeps []time.Duration

func (s *sleeps) sleep(_ context.Context, d time.Duration) { *s = append(*s, d) }

func client(srv *httptest.Server, s *sleeps) *keyvault.Client {
	return &keyvault.Client{BaseURL: srv.URL, Tokens: keyvault.StaticToken(kvfake.Token), HTTP: srv.Client(), Sleep: s.sleep}
}

func newSigner(t *testing.T, c *keyvault.Client) crypto.Signer {
	t.Helper()
	s, err := c.Signer(context.Background(), ref)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func digest384(msg string) []byte {
	d := sha512.Sum384([]byte(msg))
	return d[:]
}

// signOverride serves everything from fake except sign, which h answers.
func signOverride(fake http.Handler, h http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/sign") {
			h(w, r)
			return
		}
		fake.ServeHTTP(w, r)
	})
}

func TestSignerSignsAndVerifies(t *testing.T) {
	srv := httptest.NewServer(kvfake.New(testKey))
	defer srv.Close()
	signer := newSigner(t, client(srv, new(sleeps)))
	d := digest384("hello")
	sig, err := signer.Sign(rand.Reader, d, crypto.SHA384)
	if err != nil {
		t.Fatal(err)
	}
	if !ecdsa.VerifyASN1(&testKey.PublicKey, d, sig) {
		t.Error("signature does not verify")
	}
	if pub, ok := signer.Public().(*ecdsa.PublicKey); !ok || !pub.Equal(&testKey.PublicKey) {
		t.Errorf("Public() = %v", signer.Public())
	}
}

func TestSignerWorksWithX509(t *testing.T) {
	srv := httptest.NewServer(kvfake.New(testKey))
	defer srv.Close()
	signer := newSigner(t, client(srv, new(sleeps)))
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "test root"},
		NotBefore:             time.Now(),
		NotAfter:              time.Now().Add(time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, signer.Public(), signer)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	if err := cert.CheckSignatureFrom(cert); err != nil {
		t.Error(err)
	}
}

func TestSignerNeedsAVersion(t *testing.T) {
	requests := 0
	fake := kvfake.New(testKey)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		fake.ServeHTTP(w, r)
	}))
	defer srv.Close()
	_, err := client(srv, new(sleeps)).Signer(context.Background(), keyvault.KeyRef{Name: kvfake.KeyName})
	if err == nil || !strings.Contains(err.Error(), "version") || requests != 0 {
		t.Errorf("err = %v, requests = %d", err, requests)
	}
}

func TestSignerRejectsWrongHash(t *testing.T) {
	fake := kvfake.New(testKey)
	srv := httptest.NewServer(fake)
	defer srv.Close()
	signer := newSigner(t, client(srv, new(sleeps)))
	d := sha256.Sum256([]byte("hello"))
	if _, err := signer.Sign(rand.Reader, d[:], crypto.SHA256); err == nil {
		t.Error("Sign with SHA-256 on a P-384 key succeeded")
	}
	if n := fake.SignCount(); n != 0 {
		t.Errorf("SignCount = %d", n)
	}
}

// flipToken gives "stale" while stale is set; Invalidate clears it.
type flipToken struct {
	stale         bool
	invalidations int
}

func (f *flipToken) Token(context.Context) (string, error) {
	if f.stale {
		return "stale", nil
	}
	return kvfake.Token, nil
}

func (f *flipToken) Invalidate() { f.invalidations++; f.stale = false }

func TestSignRetriesAfter401WithAFreshToken(t *testing.T) {
	srv := httptest.NewServer(kvfake.New(testKey))
	defer srv.Close()
	tokens := &flipToken{}
	c := client(srv, new(sleeps))
	c.Tokens = tokens
	signer := newSigner(t, c)
	tokens.stale = true
	if _, err := signer.Sign(rand.Reader, digest384("x"), crypto.SHA384); err != nil {
		t.Fatal(err)
	}
	if tokens.invalidations != 1 {
		t.Errorf("Invalidate called %d times", tokens.invalidations)
	}
}

func TestSignHonoursRetryAfter(t *testing.T) {
	fake := kvfake.New(testKey)
	srv := httptest.NewServer(fake)
	defer srv.Close()
	var s sleeps
	signer := newSigner(t, client(srv, &s))
	fake.FailSign(1, 429, "7")
	if _, err := signer.Sign(rand.Reader, digest384("x"), crypto.SHA384); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(s, sleeps{7 * time.Second}) {
		t.Errorf("sleeps = %v", s)
	}
}

func TestSignBacksOffOn5xx(t *testing.T) {
	fake := kvfake.New(testKey)
	srv := httptest.NewServer(fake)
	defer srv.Close()
	var s sleeps
	signer := newSigner(t, client(srv, &s))
	fake.FailSign(2, 503, "")
	if _, err := signer.Sign(rand.Reader, digest384("x"), crypto.SHA384); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(s, sleeps{time.Second, 2 * time.Second}) {
		t.Errorf("sleeps = %v", s)
	}
	if n := fake.SignCount(); n != 3 {
		t.Errorf("SignCount = %d", n)
	}
}

func TestSignGivesUpAfterFourRetries(t *testing.T) {
	fake := kvfake.New(testKey)
	srv := httptest.NewServer(fake)
	defer srv.Close()
	var s sleeps
	signer := newSigner(t, client(srv, &s))
	fake.FailSign(10, 503, "")
	if _, err := signer.Sign(rand.Reader, digest384("x"), crypto.SHA384); err == nil {
		t.Fatal("Sign succeeded")
	}
	if !reflect.DeepEqual(s, sleeps{time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second}) {
		t.Errorf("sleeps = %v", s)
	}
	if n := fake.SignCount(); n != 5 {
		t.Errorf("SignCount = %d, want 5", n)
	}
}

func TestSignRefusesARetryAfterBeyondItsBudget(t *testing.T) {
	fake := kvfake.New(testKey)
	srv := httptest.NewServer(fake)
	defer srv.Close()
	var s sleeps
	signer := newSigner(t, client(srv, &s))
	fake.FailSign(1, 429, "3600")
	_, err := signer.Sign(rand.Reader, digest384("x"), crypto.SHA384)
	if err == nil || !strings.Contains(err.Error(), "wait of 3600 seconds") || !strings.Contains(err.Error(), "budget") {
		t.Errorf("err = %v", err)
	}
	if len(s) != 0 || fake.SignCount() != 1 {
		t.Errorf("sleeps = %v, SignCount = %d", s, fake.SignCount())
	}
}

func TestSignHonoursRetryAfterWithinASetBudget(t *testing.T) {
	fake := kvfake.New(testKey)
	srv := httptest.NewServer(fake)
	defer srv.Close()
	var s sleeps
	c := client(srv, &s)
	c.SignTimeout = 10 * time.Second
	signer := newSigner(t, c)
	fake.FailSign(1, 503, "9")
	if _, err := signer.Sign(rand.Reader, digest384("x"), crypto.SHA384); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(s, sleeps{9 * time.Second}) {
		t.Errorf("sleeps = %v", s)
	}
}

func TestSignStopsBackingOffAtItsBudget(t *testing.T) {
	fake := kvfake.New(testKey)
	srv := httptest.NewServer(fake)
	defer srv.Close()
	var s sleeps
	c := client(srv, &s)
	c.SignTimeout = 5 * time.Second
	signer := newSigner(t, c)
	fake.FailSign(10, 503, "")
	_, err := signer.Sign(rand.Reader, digest384("x"), crypto.SHA384)
	if err == nil || !strings.Contains(err.Error(), "wait of 8 seconds") {
		t.Errorf("err = %v", err)
	}
	if !reflect.DeepEqual(s, sleeps{time.Second, 2 * time.Second, 4 * time.Second}) || fake.SignCount() != 4 {
		t.Errorf("sleeps = %v, SignCount = %d", s, fake.SignCount())
	}
}

func TestSignRejectsASignatureFromAnotherKey(t *testing.T) {
	fake := kvfake.New(testKey)
	srv := httptest.NewServer(fake)
	defer srv.Close()
	signer := newSigner(t, client(srv, new(sleeps)))
	fake.WrongKey(true)
	_, err := signer.Sign(rand.Reader, digest384("x"), crypto.SHA384)
	if err == nil || !strings.Contains(err.Error(), "does not verify") {
		t.Errorf("err = %v", err)
	}
}

func TestSignRejectsAShortSignature(t *testing.T) {
	srv := httptest.NewServer(signOverride(kvfake.New(testKey), func(w http.ResponseWriter, _ *http.Request) {
		json.NewEncoder(w).Encode(map[string]string{"value": base64.RawURLEncoding.EncodeToString(make([]byte, 95))})
	}))
	defer srv.Close()
	signer := newSigner(t, client(srv, new(sleeps)))
	_, err := signer.Sign(rand.Reader, digest384("x"), crypto.SHA384)
	if err == nil || !strings.Contains(err.Error(), "length") {
		t.Errorf("err = %v", err)
	}
}

func TestCreateECKey(t *testing.T) {
	fake := kvfake.New(testKey)
	var body []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/create") {
			body, _ = io.ReadAll(r.Body)
			r.Body = io.NopCloser(bytes.NewReader(body))
		}
		fake.ServeHTTP(w, r)
	}))
	defer srv.Close()
	got, pub, err := client(srv, new(sleeps)).CreateECKey(context.Background(), kvfake.KeyName, "P-384")
	if err != nil {
		t.Fatal(err)
	}
	if want := (keyvault.KeyRef{Name: kvfake.KeyName, Version: "fake0002"}); got != want {
		t.Errorf("KeyRef = %+v, want %+v", got, want)
	}
	if p, ok := pub.(*ecdsa.PublicKey); !ok || p.Curve != elliptic.P384() || p.Equal(&testKey.PublicKey) {
		t.Errorf("public key = %v, want a new P-384 key", pub)
	}
	var req struct {
		Kty        string   `json:"kty"`
		Crv        string   `json:"crv"`
		KeyOps     []string `json:"key_ops"`
		Attributes struct {
			Exportable *bool `json:"exportable"`
		} `json:"attributes"`
	}
	if err := json.Unmarshal(body, &req); err != nil {
		t.Fatalf("%v: %s", err, body)
	}
	if req.Kty != "EC-HSM" || req.Crv != "P-384" || !reflect.DeepEqual(req.KeyOps, []string{"sign", "verify"}) ||
		req.Attributes.Exportable == nil || *req.Attributes.Exportable {
		t.Errorf("request body %s", body)
	}
}

func TestForbiddenIsNotRetried(t *testing.T) {
	var s sleeps
	srv := httptest.NewServer(signOverride(kvfake.New(testKey), func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, `{"error":{"code":"Forbidden"}}`, http.StatusForbidden)
	}))
	defer srv.Close()
	signer := newSigner(t, client(srv, &s))
	_, err := signer.Sign(rand.Reader, digest384("x"), crypto.SHA384)
	if err == nil || !strings.Contains(err.Error(), "403") || len(s) != 0 {
		t.Errorf("err = %v, sleeps = %v", err, s)
	}
}

func TestNilTokensIsAnError(t *testing.T) {
	requests := 0
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { requests++ }))
	defer srv.Close()
	c := &keyvault.Client{BaseURL: srv.URL, HTTP: srv.Client()}
	_, err := c.Signer(context.Background(), ref)
	if err == nil || !strings.Contains(err.Error(), "Tokens") || requests != 0 {
		t.Errorf("Signer: err = %v, requests = %d", err, requests)
	}
	_, _, err = c.CreateECKey(context.Background(), kvfake.KeyName, "P-384")
	if err == nil || !strings.Contains(err.Error(), "Tokens") || requests != 0 {
		t.Errorf("CreateECKey: err = %v, requests = %d", err, requests)
	}
}

// keyServer answers every request with a KeyBundle for crv with the given
// coordinates.
func keyServer(crv string, x, y []byte) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b64 := base64.RawURLEncoding.EncodeToString
		json.NewEncoder(w).Encode(map[string]any{"key": map[string]any{
			"kid": "https://v.vault.azure.net/keys/" + kvfake.KeyName + "/" + kvfake.Version,
			"kty": "EC-HSM", "crv": crv, "x": b64(x), "y": b64(y),
		}})
	}))
}

// coords returns key's X and Y at full length.
func coords(t *testing.T, key *ecdsa.PublicKey) (x, y []byte) {
	t.Helper()
	pt, err := key.Bytes()
	if err != nil {
		t.Fatal(err)
	}
	n := (len(pt) - 1) / 2
	return pt[1 : 1+n], pt[1+n:]
}

func TestPublicKeyWithAShortCoordinate(t *testing.T) {
	// Find a key whose X or Y starts with a zero byte, as Key Vault may send
	// without it.
	var key *ecdsa.PrivateKey
	var x, y []byte
	for i := 0; ; i++ {
		k, err := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		if x, y = coords(t, &k.PublicKey); x[0] == 0 || y[0] == 0 {
			key = k
			break
		}
		if i > 100000 {
			t.Fatal("no key with a leading zero byte")
		}
	}
	short := func(b []byte) []byte {
		if b[0] == 0 {
			return b[1:]
		}
		return b
	}
	srv := keyServer("P-384", short(x), short(y))
	defer srv.Close()
	s, err := client(srv, new(sleeps)).Signer(context.Background(), ref)
	if err != nil {
		t.Fatal(err)
	}
	if pub, ok := s.Public().(*ecdsa.PublicKey); !ok || !pub.Equal(&key.PublicKey) {
		t.Errorf("Public() = %v", s.Public())
	}
}

func TestPublicKeyWithALongCoordinateFails(t *testing.T) {
	x, y := coords(t, &testKey.PublicKey)
	srv := keyServer("P-384", append([]byte{0}, x...), y)
	defer srv.Close()
	if _, err := client(srv, new(sleeps)).Signer(context.Background(), ref); err == nil || !strings.Contains(err.Error(), "point") {
		t.Errorf("err = %v", err)
	}
}

func TestPublicKeyOffTheCurveFails(t *testing.T) {
	x, y := coords(t, &testKey.PublicKey)
	y = append([]byte(nil), y...)
	y[len(y)-1] ^= 1
	srv := keyServer("P-384", x, y)
	defer srv.Close()
	if _, err := client(srv, new(sleeps)).Signer(context.Background(), ref); err == nil {
		t.Error("Signer accepted a point off the curve")
	}
}

func TestCreateECKeyChecksTheCurve(t *testing.T) {
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	x, y := coords(t, &k.PublicKey)
	srv := keyServer("P-256", x, y)
	defer srv.Close()
	_, _, err = client(srv, new(sleeps)).CreateECKey(context.Background(), kvfake.KeyName, "P-384")
	if err == nil || !strings.Contains(err.Error(), "P-256") {
		t.Errorf("err = %v", err)
	}
}

func TestGetSecret(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.URL.Path != "/secrets/root-ca" || r.URL.Query().Get("api-version") != "7.4" {
			t.Errorf("request %s %s", r.Method, r.URL)
			http.NotFound(w, r)
			return
		}
		json.NewEncoder(w).Encode(map[string]string{"value": "PEM"})
	}))
	defer srv.Close()
	got, err := client(srv, new(sleeps)).GetSecret(context.Background(), "root-ca")
	if err != nil || got != "PEM" {
		t.Errorf("GetSecret = %q, %v", got, err)
	}
}

func TestGetSecretNotFound(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"error":{"code":"SecretNotFound"}}`, http.StatusNotFound)
	}))
	defer srv.Close()
	_, err := client(srv, new(sleeps)).GetSecret(context.Background(), "root-ca")
	if !errors.Is(err, keyvault.ErrNotFound) {
		t.Errorf("err = %v, want ErrNotFound", err)
	}
	var re *keyvault.ResponseError
	if !errors.As(err, &re) || re.Status != http.StatusNotFound {
		t.Errorf("err = %#v, want a *ResponseError with Status 404", err)
	}
	if errors.Is(err, keyvault.ErrForbidden) {
		t.Error("a 404 is ErrForbidden")
	}
}

func TestSetSecret(t *testing.T) {
	var method string
	var body []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/secrets/root-ca" || r.URL.Query().Get("api-version") != "7.4" {
			t.Errorf("request %s %s", r.Method, r.URL)
		}
		method = r.Method
		body, _ = io.ReadAll(r.Body)
		json.NewEncoder(w).Encode(map[string]string{"value": "v", "id": "https://v.vault.azure.net/secrets/root-ca/1"})
	}))
	defer srv.Close()
	if err := client(srv, new(sleeps)).SetSecret(context.Background(), "root-ca", "v", "application/x-pem-file"); err != nil {
		t.Fatal(err)
	}
	var got, want any
	json.Unmarshal(body, &got)
	json.Unmarshal([]byte(`{"value":"v","contentType":"application/x-pem-file"}`), &want)
	if method != "PUT" || !reflect.DeepEqual(got, want) {
		t.Errorf("request %s %s", method, body)
	}
}

func TestForbidden(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"error":{"code":"Forbidden"}}`, http.StatusForbidden)
	}))
	defer srv.Close()
	_, err := client(srv, new(sleeps)).GetSecret(context.Background(), "root-ca")
	if !errors.Is(err, keyvault.ErrForbidden) || errors.Is(err, keyvault.ErrNotFound) {
		t.Errorf("403: err = %v, want ErrForbidden", err)
	}

	requests := 0
	srv401 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		http.Error(w, "unauthorized", http.StatusUnauthorized)
	}))
	defer srv401.Close()
	tokens := &flipToken{}
	c := client(srv401, new(sleeps))
	c.Tokens = tokens
	_, err = c.GetSecret(context.Background(), "root-ca")
	if !errors.Is(err, keyvault.ErrForbidden) {
		t.Errorf("401: err = %v, want ErrForbidden", err)
	}
	if tokens.invalidations != 1 || requests != 2 {
		t.Errorf("Invalidate called %d times, %d requests", tokens.invalidations, requests)
	}
}

// bundle is a KeyBundle for key, whose kid ends in version.
func bundle(t *testing.T, key *ecdsa.PublicKey, version string) map[string]any {
	x, y := coords(t, key)
	b64 := base64.RawURLEncoding.EncodeToString
	return map[string]any{"key": map[string]any{
		"kid": "https://v.vault.azure.net/keys/root-ca/" + version,
		"kty": "EC-HSM", "crv": "P-384", "x": b64(x), "y": b64(y),
	}}
}

func TestLatestKey(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.URL.Path != "/keys/root-ca" || r.URL.Query().Get("api-version") != "7.4" {
			t.Errorf("request %s %s", r.Method, r.URL)
		}
		b := bundle(t, &testKey.PublicKey, "v2")
		b["attributes"] = map[string]any{"enabled": true, "exportable": false}
		json.NewEncoder(w).Encode(b)
	}))
	defer srv.Close()
	got, err := client(srv, new(sleeps)).LatestKey(context.Background(), "root-ca")
	if err != nil {
		t.Fatal(err)
	}
	if got.Ref != (keyvault.KeyRef{Name: "root-ca", Version: "v2"}) {
		t.Errorf("Ref = %+v", got.Ref)
	}
	if p, ok := got.Public.(*ecdsa.PublicKey); !ok || !p.Equal(&testKey.PublicKey) {
		t.Errorf("public key = %v", got.Public)
	}
	if got.Type != "EC-HSM" || got.Exportable {
		t.Errorf("Type = %q, Exportable = %v, want EC-HSM, false", got.Type, got.Exportable)
	}
}

// TestKeyInfoTellsTypeAndExportable reads a key's type and whether it can be
// exported, from LatestKey and from KeyInfo for one version.
func TestKeyInfoTellsTypeAndExportable(t *testing.T) {
	for _, tc := range []struct {
		name       string
		kty        string
		attributes map[string]any // nil: the bundle has none
		exportable bool
	}{
		{"HSM key", "EC-HSM", map[string]any{"enabled": true, "exportable": false}, false},
		{"software key", "EC", map[string]any{"enabled": true, "exportable": false}, false},
		{"exportable HSM key", "EC-HSM", map[string]any{"enabled": true, "exportable": true}, true},
		{"no attributes", "EC-HSM", nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var paths []string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				paths = append(paths, r.URL.Path)
				b := bundle(t, &testKey.PublicKey, "v3")
				b["key"].(map[string]any)["kty"] = tc.kty
				if tc.attributes != nil {
					b["attributes"] = tc.attributes
				}
				json.NewEncoder(w).Encode(b)
			}))
			defer srv.Close()
			c := client(srv, new(sleeps))
			latest, err := c.LatestKey(context.Background(), "root-ca")
			if err != nil {
				t.Fatal(err)
			}
			one, err := c.KeyInfo(context.Background(), keyvault.KeyRef{Name: "root-ca", Version: "v3"})
			if err != nil {
				t.Fatal(err)
			}
			for _, got := range []keyvault.KeyInfo{latest, one} {
				if got.Ref != (keyvault.KeyRef{Name: "root-ca", Version: "v3"}) || got.Type != tc.kty || got.Exportable != tc.exportable {
					t.Errorf("KeyInfo = %+v, want type %q exportable %v", got, tc.kty, tc.exportable)
				}
				if p, ok := got.Public.(*ecdsa.PublicKey); !ok || !p.Equal(&testKey.PublicKey) {
					t.Errorf("public key = %v", got.Public)
				}
			}
			if want := []string{"/keys/root-ca", "/keys/root-ca/v3"}; !reflect.DeepEqual(paths, want) {
				t.Errorf("paths = %v, want %v", paths, want)
			}
		})
	}
}

func TestKeyInfoNeedsAVersion(t *testing.T) {
	requests := 0
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { requests++ }))
	defer srv.Close()
	if _, err := client(srv, new(sleeps)).KeyInfo(context.Background(), keyvault.KeyRef{Name: "root-ca"}); err == nil || requests != 0 {
		t.Errorf("err = %v, requests = %d", err, requests)
	}
}

func TestLatestKeyNotFound(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"error":{"code":"KeyNotFound"}}`, http.StatusNotFound)
	}))
	defer srv.Close()
	_, err := client(srv, new(sleeps)).LatestKey(context.Background(), "root-ca")
	if !errors.Is(err, keyvault.ErrNotFound) {
		t.Errorf("err = %v, want ErrNotFound", err)
	}
}

func TestKeyVersions(t *testing.T) {
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		kid := func(v string) string { return "https://v.vault.azure.net/keys/root-ca/" + v }
		switch {
		case r.URL.Path == "/keys/root-ca/versions" && r.URL.Query().Get("api-version") == "7.4" && r.URL.Query().Get("page") == "":
			json.NewEncoder(w).Encode(map[string]any{
				"value": []any{
					map[string]any{"kid": kid("v1"), "attributes": map[string]any{"enabled": true, "created": 10}},
					map[string]any{"kid": kid("v2"), "attributes": map[string]any{"enabled": false, "created": 20}},
				},
				"nextLink": srv.URL + "/keys/root-ca/versions?api-version=7.4&page=2",
			})
		case r.URL.Path == "/keys/root-ca/versions" && r.URL.Query().Get("page") == "2":
			json.NewEncoder(w).Encode(map[string]any{
				"value": []any{
					map[string]any{"kid": kid("v3"), "attributes": map[string]any{"enabled": true, "created": 30}},
				},
				"nextLink": nil,
			})
		default:
			t.Errorf("request %s %s", r.Method, r.URL)
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	got, err := client(srv, new(sleeps)).KeyVersions(context.Background(), "root-ca")
	if err != nil {
		t.Fatal(err)
	}
	want := []keyvault.KeyRef{{Name: "root-ca", Version: "v3"}, {Name: "root-ca", Version: "v1"}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("KeyVersions = %+v, want %+v", got, want)
	}
}

func TestErrorTextUnchanged(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		io.WriteString(w, "bad thing")
	}))
	defer srv.Close()
	_, err := client(srv, new(sleeps)).Signer(context.Background(), ref)
	want := "keyvault: GET " + srv.URL + "/keys/root-ca/fake0001: 400 Bad Request: bad thing"
	if err == nil || err.Error() != want {
		t.Errorf("err = %v, want %s", err, want)
	}
}

func TestKeyVersionsRefusesANextLinkElsewhere(t *testing.T) {
	elsewhere := 0
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		elsewhere++
		json.NewEncoder(w).Encode(map[string]any{"value": []any{}})
	}))
	defer other.Close()
	_, port, _ := strings.Cut(strings.TrimPrefix(other.URL, "http://"), ":")
	for _, link := range []string{
		"http://localhost:" + port + "/keys/root-ca/versions?page=2", // another host
		other.URL + "/keys/root-ca/versions?page=2",                  // the same host, another port
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			json.NewEncoder(w).Encode(map[string]any{
				"value": []any{map[string]any{
					"kid": "https://v.vault.azure.net/keys/root-ca/v1", "attributes": map[string]any{"enabled": true, "created": 10},
				}},
				"nextLink": link,
			})
		}))
		_, err := client(srv, new(sleeps)).KeyVersions(context.Background(), "root-ca")
		srv.Close()
		if err == nil || !strings.Contains(err.Error(), "nextLink") {
			t.Errorf("nextLink %s: err = %v", link, err)
		}
	}
	if elsewhere != 0 {
		t.Errorf("%d requests went to another origin", elsewhere)
	}
}
