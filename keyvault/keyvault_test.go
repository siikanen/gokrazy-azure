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
	if got != ref {
		t.Errorf("KeyRef = %+v", got)
	}
	if p, ok := pub.(*ecdsa.PublicKey); !ok || !p.Equal(&testKey.PublicKey) {
		t.Errorf("public key = %v", pub)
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
