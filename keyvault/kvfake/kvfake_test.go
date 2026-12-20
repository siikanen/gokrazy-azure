package kvfake

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha512"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/siikanen/gokrazy-azure/imds"
	"github.com/siikanen/gokrazy-azure/keyvault"
)

func newFake(t *testing.T) *httptest.Server {
	_, srv := newFakeAndServer(t)
	return srv
}

func newFakeAndServer(t *testing.T) (*Fake, *httptest.Server) {
	k, err := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	f := New(k)
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	return f, srv
}

func post(t *testing.T, url, body string, header map[string]string) *http.Response {
	t.Helper()
	req, _ := http.NewRequest("POST", url, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	for k, v := range header {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { resp.Body.Close() })
	return resp
}

var authed = map[string]string{"Authorization": "Bearer " + Token}

func get(t *testing.T, url string, header map[string]string) *http.Response {
	t.Helper()
	req, _ := http.NewRequest("GET", url, nil)
	for k, v := range header {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { resp.Body.Close() })
	return resp
}

func TestTokenRouteNeedsMetadataHeader(t *testing.T) {
	srv := newFake(t)
	url := srv.URL + "/metadata/identity/oauth2/token?api-version=2018-02-01&resource=https://vault.azure.net"
	if resp := get(t, url, nil); resp.StatusCode != http.StatusBadRequest {
		t.Errorf("without Metadata: %s", resp.Status)
	}
	resp := get(t, url, map[string]string{"Metadata": "true"})
	var tok struct {
		AccessToken string `json:"access_token"`
		ExpiresOn   string `json:"expires_on"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&tok); err != nil {
		t.Fatal(err)
	}
	exp, err := strconv.ParseInt(tok.ExpiresOn, 10, 64)
	if resp.StatusCode != http.StatusOK || tok.AccessToken != Token || err != nil ||
		time.Until(time.Unix(exp, 0)) < 59*time.Minute {
		t.Errorf("%s: %+v", resp.Status, tok)
	}
}

func TestKeyVaultRoutesNeedTheToken(t *testing.T) {
	srv := newFake(t)
	url := srv.URL + "/keys/" + KeyName + "/" + Version + "?api-version=7.4"
	if resp := get(t, url, nil); resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("no token: %s", resp.Status)
	}
	if resp := get(t, url, map[string]string{"Authorization": "Bearer other"}); resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("wrong token: %s", resp.Status)
	}
	if resp := get(t, url, map[string]string{"Authorization": "Bearer " + Token}); resp.StatusCode != http.StatusOK {
		t.Errorf("right token: %s", resp.Status)
	}
	resp, err := http.Post(srv.URL+"/keys/"+KeyName+"/"+Version+"/sign?api-version=7.4", "application/json", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("sign without token: %s", resp.Status)
	}
}

func TestTokenRouteNeedsTheVaultResource(t *testing.T) {
	srv := newFake(t)
	meta := map[string]string{"Metadata": "true"}
	base := srv.URL + "/metadata/identity/oauth2/token?api-version=2018-02-01"
	if resp := get(t, base, meta); resp.StatusCode != http.StatusBadRequest {
		t.Errorf("no resource: %s", resp.Status)
	}
	if resp := get(t, base+"&resource=https://monitor.azure.com", meta); resp.StatusCode != http.StatusBadRequest {
		t.Errorf("monitor resource: %s", resp.Status)
	}
	if resp := get(t, base+"&resource=https://vault.azure.net", meta); resp.StatusCode != http.StatusOK {
		t.Errorf("vault resource: %s", resp.Status)
	}
}

func TestKeyVaultRoutesNeedAPIVersion74(t *testing.T) {
	srv := newFake(t)
	keyURL := srv.URL + "/keys/" + KeyName + "/" + Version
	createURL := srv.URL + "/keys/" + KeyName + "/create"
	signURL := keyURL + "/sign"
	for _, q := range []string{"", "?api-version=7.3"} {
		if resp := get(t, keyURL+q, authed); resp.StatusCode != http.StatusBadRequest {
			t.Errorf("get %q: %s", q, resp.Status)
		}
		if resp := post(t, createURL+q, `{"kty":"EC-HSM","crv":"P-384"}`, authed); resp.StatusCode != http.StatusBadRequest {
			t.Errorf("create %q: %s", q, resp.Status)
		}
		if resp := post(t, signURL+q, signBody(), authed); resp.StatusCode != http.StatusBadRequest {
			t.Errorf("sign %q: %s", q, resp.Status)
		}
	}
	if resp := get(t, keyURL+"?api-version=7.4", authed); resp.StatusCode != http.StatusOK {
		t.Errorf("get 7.4: %s", resp.Status)
	}
	if resp := post(t, createURL+"?api-version=7.4", `{"kty":"EC-HSM","crv":"P-384"}`, authed); resp.StatusCode != http.StatusOK {
		t.Errorf("create 7.4: %s", resp.Status)
	}
	if resp := post(t, signURL+"?api-version=7.4", signBody(), authed); resp.StatusCode != http.StatusOK {
		t.Errorf("sign 7.4: %s", resp.Status)
	}
}

func signBody() string {
	d := sha512.Sum384([]byte("x"))
	return `{"alg":"ES384","value":"` + base64.RawURLEncoding.EncodeToString(d[:]) + `"}`
}

func TestUnauthorizedSignKeepsTheFailSlot(t *testing.T) {
	f, srv := newFakeAndServer(t)
	url := srv.URL + "/keys/" + KeyName + "/" + Version + "/sign?api-version=7.4"
	f.FailSign(1, http.StatusServiceUnavailable, "")
	if resp := post(t, url, signBody(), nil); resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("no token: %s", resp.Status)
	}
	if resp := post(t, url, signBody(), authed); resp.StatusCode != http.StatusServiceUnavailable {
		t.Errorf("first authed sign: %s, want the failure", resp.Status)
	}
	if resp := post(t, url, signBody(), authed); resp.StatusCode != http.StatusOK {
		t.Errorf("second authed sign: %s", resp.Status)
	}
	if n := f.SignCount(); n != 3 {
		t.Errorf("SignCount = %d, want 3", n)
	}
}

// vault serves f and returns a Key Vault client for it.
func vault(t *testing.T, f *Fake) (*keyvault.Client, *httptest.Server) {
	t.Helper()
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	return &keyvault.Client{BaseURL: srv.URL, Tokens: keyvault.StaticToken(Token), HTTP: srv.Client()}, srv
}

func p384(t *testing.T) *ecdsa.PrivateKey {
	t.Helper()
	k, err := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

// signs checks that s signs a digest that verifies under pub.
func signs(t *testing.T, s crypto.Signer, pub *ecdsa.PublicKey) {
	t.Helper()
	d := sha512.Sum384([]byte("x"))
	sig, err := s.Sign(rand.Reader, d[:], crypto.SHA384)
	if err != nil {
		t.Fatal(err)
	}
	if !ecdsa.VerifyASN1(pub, d[:], sig) {
		t.Error("signature does not verify")
	}
}

func TestEmptyVaultCreateThenLoad(t *testing.T) {
	f := Empty()
	c, _ := vault(t, f)
	ctx := context.Background()
	if _, err := c.GetSecret(ctx, "r"); !errors.Is(err, keyvault.ErrNotFound) {
		t.Errorf("GetSecret on an empty vault: %v", err)
	}
	if _, err := c.LatestKey(ctx, "r"); !errors.Is(err, keyvault.ErrNotFound) {
		t.Errorf("LatestKey on an empty vault: %v", err)
	}
	ref, pub, err := c.CreateECKey(ctx, "r", "P-384")
	if err != nil {
		t.Fatal(err)
	}
	if ref != (keyvault.KeyRef{Name: "r", Version: "fake0001"}) {
		t.Errorf("created %+v", ref)
	}
	latest, err := c.LatestKey(ctx, "r")
	if err != nil {
		t.Fatal(err)
	}
	if latest.Ref != ref || !latest.Public.(*ecdsa.PublicKey).Equal(pub) || latest.Type != "EC-HSM" || latest.Exportable {
		t.Errorf("LatestKey = %+v, want %+v %v, an EC-HSM key that cannot be exported", latest, ref, pub)
	}
	if err := c.SetSecret(ctx, "r", "PEM", "application/x-pem-file"); err != nil {
		t.Fatal(err)
	}
	if v, err := c.GetSecret(ctx, "r"); err != nil || v != "PEM" {
		t.Errorf("GetSecret = %q, %v", v, err)
	}
	if v, ok := f.Secret("r"); !ok || v != "PEM" {
		t.Errorf("Secret = %q, %v", v, ok)
	}
}

func TestVersions(t *testing.T) {
	f := Empty()
	k1, k2 := p384(t), p384(t)
	if v := f.AddKey("r", k1); v != "fake0001" {
		t.Errorf("first AddKey = %q", v)
	}
	if v := f.AddKey("r", k2); v != "fake0002" {
		t.Errorf("second AddKey = %q", v)
	}
	if n := f.KeyCount("r"); n != 2 {
		t.Errorf("KeyCount = %d", n)
	}
	c, _ := vault(t, f)
	ctx := context.Background()
	refs, err := c.KeyVersions(ctx, "r")
	want := []keyvault.KeyRef{{Name: "r", Version: "fake0002"}, {Name: "r", Version: "fake0001"}}
	if err != nil || !reflect.DeepEqual(refs, want) {
		t.Fatalf("KeyVersions = %v, %v", refs, err)
	}
	for i, k := range []*ecdsa.PrivateKey{k2, k1} {
		s, err := c.Signer(ctx, refs[i])
		if err != nil {
			t.Fatal(err)
		}
		if !s.Public().(*ecdsa.PublicKey).Equal(&k.PublicKey) {
			t.Errorf("%s: wrong public key", refs[i].Version)
		}
		signs(t, s, &k.PublicKey)
	}
}

func TestUnknownNameIs404(t *testing.T) {
	c, _ := vault(t, New(p384(t)))
	ctx := context.Background()
	if _, err := c.Signer(ctx, keyvault.KeyRef{Name: "other", Version: Version}); !errors.Is(err, keyvault.ErrNotFound) {
		t.Errorf("Signer for another name: %v", err)
	}
	if _, err := c.Signer(ctx, keyvault.KeyRef{Name: KeyName, Version: "fake0002"}); !errors.Is(err, keyvault.ErrNotFound) {
		t.Errorf("Signer for another version: %v", err)
	}
	if _, err := c.KeyVersions(ctx, "other"); !errors.Is(err, keyvault.ErrNotFound) {
		t.Errorf("KeyVersions for another name: %v", err)
	}
}

func TestDeny(t *testing.T) {
	f := Empty()
	c, _ := vault(t, f)
	ctx := context.Background()

	f.Deny(OpCreateKey, 403)
	if _, _, err := c.CreateECKey(ctx, "r", "P-384"); !errors.Is(err, keyvault.ErrForbidden) {
		t.Errorf("denied CreateECKey: %v", err)
	}
	if n := f.KeyCount("r"); n != 0 {
		t.Errorf("KeyCount after a denied create = %d", n)
	}
	f.Deny(OpCreateKey, 0)
	if _, _, err := c.CreateECKey(ctx, "r", "P-384"); err != nil {
		t.Errorf("CreateECKey after Deny(0): %v", err)
	}

	f.Deny(OpSetSecret, 403)
	if err := c.SetSecret(ctx, "r", "PEM", ""); !errors.Is(err, keyvault.ErrForbidden) {
		t.Errorf("denied SetSecret: %v", err)
	}
	if _, ok := f.Secret("r"); ok {
		t.Error("a denied SetSecret stored the secret")
	}
	f.Deny(OpSetSecret, 0)
	if err := c.SetSecret(ctx, "r", "PEM", ""); err != nil {
		t.Errorf("SetSecret after Deny(0): %v", err)
	}

	f.Deny(OpGetSecret, 403)
	if _, err := c.GetSecret(ctx, "r"); !errors.Is(err, keyvault.ErrForbidden) {
		t.Errorf("denied GetSecret: %v", err)
	}
	f.Deny(OpGetSecret, 0)
	if v, err := c.GetSecret(ctx, "r"); err != nil || v != "PEM" {
		t.Errorf("GetSecret after Deny(0) = %q, %v", v, err)
	}

	f.Deny(OpGetKey, 403)
	if _, err := c.LatestKey(ctx, "r"); !errors.Is(err, keyvault.ErrForbidden) {
		t.Errorf("denied LatestKey: %v", err)
	}
	if _, err := c.KeyVersions(ctx, "r"); !errors.Is(err, keyvault.ErrForbidden) {
		t.Errorf("denied KeyVersions: %v", err)
	}
	if _, err := c.Signer(ctx, keyvault.KeyRef{Name: "r", Version: "fake0001"}); !errors.Is(err, keyvault.ErrForbidden) {
		t.Errorf("denied Signer: %v", err)
	}
	f.Deny(OpGetKey, 0)
	if _, err := c.LatestKey(ctx, "r"); err != nil {
		t.Errorf("LatestKey after Deny(0): %v", err)
	}
}

func TestSnapshotRestore(t *testing.T) {
	f := Empty()
	c, _ := vault(t, f)
	ctx := context.Background()
	_, pub, err := c.CreateECKey(ctx, "r", "P-384")
	if err != nil {
		t.Fatal(err)
	}
	if err := c.SetSecret(ctx, "r", "PEM", ""); err != nil {
		t.Fatal(err)
	}
	snap, err := f.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	g, err := Restore(snap)
	if err != nil {
		t.Fatal(err)
	}
	gc, _ := vault(t, g)
	info, err := gc.LatestKey(ctx, "r")
	if err != nil || info.Ref.Version != "fake0001" || !info.Public.(*ecdsa.PublicKey).Equal(pub) {
		t.Fatalf("restored LatestKey = %+v, %v", info, err)
	}
	ref := info.Ref
	if v, err := gc.GetSecret(ctx, "r"); err != nil || v != "PEM" {
		t.Errorf("restored GetSecret = %q, %v", v, err)
	}
	s, err := gc.Signer(ctx, ref)
	if err != nil {
		t.Fatal(err)
	}
	signs(t, s, pub.(*ecdsa.PublicKey))
}

// TestKeyKinds stores a software key and an exportable HSM key next to an
// ordinary one; the bundles say what each is, and Snapshot and Restore keep
// it.
func TestKeyKinds(t *testing.T) {
	f := Empty()
	hsm, soft, exp := p384(t), p384(t), p384(t)
	if v := f.AddKey("r", hsm); v != "fake0001" {
		t.Errorf("AddKey = %q", v)
	}
	if v := f.AddKeyOfKind("r", soft, "EC", false); v != "fake0002" {
		t.Errorf("AddKeyOfKind EC = %q", v)
	}
	if v := f.AddKeyOfKind("r", exp, "EC-HSM", true); v != "fake0003" {
		t.Errorf("AddKeyOfKind exportable = %q", v)
	}
	want := []struct {
		version    string
		key        *ecdsa.PrivateKey
		kty        string
		exportable bool
	}{
		{"fake0001", hsm, "EC-HSM", false},
		{"fake0002", soft, "EC", false},
		{"fake0003", exp, "EC-HSM", true},
	}
	check := func(name string, f *Fake) {
		c, _ := vault(t, f)
		ctx := context.Background()
		for _, w := range want {
			got, err := c.KeyInfo(ctx, keyvault.KeyRef{Name: "r", Version: w.version})
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			if got.Type != w.kty || got.Exportable != w.exportable || !got.Public.(*ecdsa.PublicKey).Equal(&w.key.PublicKey) {
				t.Errorf("%s: KeyInfo %s = %+v, want %s exportable %v", name, w.version, got, w.kty, w.exportable)
			}
		}
		latest, err := c.LatestKey(ctx, "r")
		if err != nil || latest.Ref.Version != "fake0003" || latest.Type != "EC-HSM" || !latest.Exportable {
			t.Errorf("%s: LatestKey = %+v, %v", name, latest, err)
		}
	}
	check("fake", f)
	snap, err := f.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	g, err := Restore(snap)
	if err != nil {
		t.Fatal(err)
	}
	check("restored", g)
}

// TestCreateKeepsTheKindAskedFor: a created key's bundle reports the kty and
// exportable the request asked for.
func TestCreateKeepsTheKindAskedFor(t *testing.T) {
	f, srv := newFakeAndServer(t)
	url := srv.URL + "/keys/r/create?api-version=7.4"
	if resp := post(t, url, `{"kty":"EC","crv":"P-384","attributes":{"exportable":true}}`, authed); resp.StatusCode != http.StatusOK {
		t.Fatalf("create: %s", resp.Status)
	}
	c, _ := vault(t, f)
	got, err := c.LatestKey(context.Background(), "r")
	if err != nil || got.Type != "EC" || !got.Exportable {
		t.Errorf("LatestKey = %+v, %v, want an exportable EC key", got, err)
	}
}

func TestUserData(t *testing.T) {
	f := Empty()
	_, srv := vault(t, f)
	ctx := context.Background()
	f.SetUserData([]byte(`{"a":1}`))
	if b, err := imds.UserData(ctx, srv.URL, nil); err != nil || string(b) != `{"a":1}` {
		t.Errorf("UserData = %q, %v", b, err)
	}
	f.SetUserData(nil)
	if b, err := imds.UserData(ctx, srv.URL, nil); err != nil || b != nil {
		t.Errorf("UserData after SetUserData(nil) = %q, %v", b, err)
	}
	if resp := get(t, srv.URL+"/metadata/instance/compute?api-version=2021-01-01", nil); resp.StatusCode != http.StatusBadRequest {
		t.Errorf("without Metadata: %s", resp.Status)
	}
	if resp := get(t, srv.URL+"/metadata/instance/compute?api-version=2020-09-01", map[string]string{"Metadata": "true"}); resp.StatusCode != http.StatusBadRequest {
		t.Errorf("other api-version: %s", resp.Status)
	}
}

func TestOnChange(t *testing.T) {
	f := Empty()
	var mu sync.Mutex
	calls := 0
	f.OnChange(func() { mu.Lock(); calls++; mu.Unlock() })
	count := func() int { mu.Lock(); defer mu.Unlock(); return calls }
	c, _ := vault(t, f)
	ctx := context.Background()
	ref, _, err := c.CreateECKey(ctx, "r", "P-384")
	if err != nil {
		t.Fatal(err)
	}
	if n := count(); n != 1 {
		t.Errorf("after a create: %d calls", n)
	}
	if err := c.SetSecret(ctx, "r", "PEM", ""); err != nil {
		t.Fatal(err)
	}
	if n := count(); n != 2 {
		t.Errorf("after a secret write: %d calls", n)
	}
	c.LatestKey(ctx, "r")
	c.KeyVersions(ctx, "r")
	c.GetSecret(ctx, "r")
	if s, err := c.Signer(ctx, ref); err == nil {
		d := sha512.Sum384([]byte("x"))
		s.Sign(rand.Reader, d[:], crypto.SHA384)
	}
	if n := count(); n != 2 {
		t.Errorf("after reads: %d calls", n)
	}
}

func TestKeyAndSecretRoutesNeedAPIVersionAndToken(t *testing.T) {
	_, srv := vault(t, Empty())
	for _, u := range []string{"/keys/r", "/keys/r/versions", "/secrets/r"} {
		if resp := get(t, srv.URL+u+"?api-version=7.3", authed); resp.StatusCode != http.StatusBadRequest {
			t.Errorf("GET %s at 7.3: %s", u, resp.Status)
		}
		if resp := get(t, srv.URL+u+"?api-version=7.4", nil); resp.StatusCode != http.StatusUnauthorized {
			t.Errorf("GET %s without token: %s", u, resp.Status)
		}
	}
}

func TestCreateRefusesOtherKeyTypesAndCurves(t *testing.T) {
	f, srv := newFakeAndServer(t)
	url := srv.URL + "/keys/r/create?api-version=7.4"
	for _, body := range []string{`{"kty":"RSA","crv":"P-384"}`, `{"kty":"EC-HSM","crv":"P-192"}`, `{"kty":"EC-HSM","crv":"SECP256K1"}`} {
		if resp := post(t, url, body, authed); resp.StatusCode != http.StatusBadRequest {
			t.Errorf("%s: %s", body, resp.Status)
		}
	}
	for _, crv := range []string{"P-256", "P-384", "P-521"} {
		if resp := post(t, url, `{"kty":"EC","crv":"`+crv+`"}`, authed); resp.StatusCode != http.StatusOK {
			t.Errorf("%s: %s", crv, resp.Status)
		}
	}
	if n := f.KeyCount("r"); n != 3 {
		t.Errorf("KeyCount = %d", n)
	}
}
