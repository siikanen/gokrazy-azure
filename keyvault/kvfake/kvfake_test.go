package kvfake

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha512"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"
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
