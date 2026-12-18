package kvfake

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"
)

func newFake(t *testing.T) *httptest.Server {
	k, err := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(New(k))
	t.Cleanup(srv.Close)
	return srv
}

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
