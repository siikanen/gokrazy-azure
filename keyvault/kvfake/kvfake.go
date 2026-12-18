// Package kvfake stands in for IMDS and Azure Key Vault in tests and QEMU
// boot checks: it holds one EC key and answers Key Vault's get, sign and
// create routes for it.
package kvfake

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"strconv"
	"sync"
	"time"
)

const (
	KeyName = "root-ca"
	Version = "fake0001"
	Token   = "fake-token"
)

// Fake serves IMDS's token route and Key Vault's get, sign and create
// routes for one key. Get and sign answer for any key name at Version;
// create answers with the one key, at Version, for any name.
// As the real services do, it answers 400 to a token request whose resource
// is not https://vault.azure.net and to a Key Vault request whose
// api-version is not 7.4, and 401 to a Key Vault request without the token.
type Fake struct {
	key   *ecdsa.PrivateKey
	other *ecdsa.PrivateKey // signs when WrongKey is on
	crv   string
	hash  crypto.Hash
	mux   *http.ServeMux

	mu         sync.Mutex
	signs      int
	failN      int
	failStatus int
	retryAfter string
	wrongKey   bool
}

// New returns a Fake holding key, which must be on P-256, P-384 or P-521.
func New(key *ecdsa.PrivateKey) *Fake {
	f := &Fake{key: key, mux: http.NewServeMux()}
	switch key.Curve {
	case elliptic.P256():
		f.crv, f.hash = "P-256", crypto.SHA256
	case elliptic.P384():
		f.crv, f.hash = "P-384", crypto.SHA384
	case elliptic.P521():
		f.crv, f.hash = "P-521", crypto.SHA512
	default:
		panic("kvfake: key not on P-256, P-384 or P-521")
	}
	other, err := ecdsa.GenerateKey(key.Curve, rand.Reader)
	if err != nil {
		panic(err)
	}
	f.other = other
	f.mux.HandleFunc("GET /metadata/identity/oauth2/token", f.token)
	f.mux.HandleFunc("GET /keys/{name}/{version}", apiVersion(f.authed(f.get)))
	f.mux.HandleFunc("POST /keys/{name}/{version}/sign", f.sign)
	f.mux.HandleFunc("POST /keys/{name}/create", apiVersion(f.authed(f.create)))
	return f
}

func (f *Fake) ServeHTTP(w http.ResponseWriter, r *http.Request) { f.mux.ServeHTTP(w, r) }

// SignCount is the number of sign requests received, failed and refused
// ones included.
func (f *Fake) SignCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.signs
}

// FailSign makes the next n sign requests that carry the right api-version
// and token answer status, with a Retry-After header when retryAfter is not
// empty. A failed request still counts in SignCount.
func (f *Fake) FailSign(n, status int, retryAfter string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.failN, f.failStatus, f.retryAfter = n, status, retryAfter
}

// WrongKey makes sign answer with a signature from another key.
func (f *Fake) WrongKey(on bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.wrongKey = on
}

func (f *Fake) token(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Metadata") != "true" {
		http.Error(w, "Metadata: true required", http.StatusBadRequest)
		return
	}
	if r.URL.Query().Get("resource") != "https://vault.azure.net" {
		http.Error(w, `{"error":"invalid_resource","error_description":"kvfake issues tokens for https://vault.azure.net only"}`, http.StatusBadRequest)
		return
	}
	json.NewEncoder(w).Encode(map[string]string{
		"access_token": Token,
		"expires_on":   strconv.FormatInt(time.Now().Add(time.Hour).Unix(), 10),
	})
}

// apiVersion answers 400, as Key Vault does, unless api-version is 7.4.
func apiVersion(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !goodAPIVersion(w, r) {
			return
		}
		h(w, r)
	}
}

func goodAPIVersion(w http.ResponseWriter, r *http.Request) bool {
	if r.URL.Query().Get("api-version") != "7.4" {
		http.Error(w, `{"error":{"code":"BadParameter","message":"api-version 7.4 required"}}`, http.StatusBadRequest)
		return false
	}
	return true
}

func (f *Fake) authed(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !goodToken(w, r) {
			return
		}
		h(w, r)
	}
}

func goodToken(w http.ResponseWriter, r *http.Request) bool {
	if r.Header.Get("Authorization") != "Bearer "+Token {
		http.Error(w, `{"error":{"code":"Unauthorized"}}`, http.StatusUnauthorized)
		return false
	}
	return true
}

// bundle writes the key as Key Vault's KeyBundle with the kid for name.
func (f *Fake) bundle(w http.ResponseWriter, r *http.Request, name string) {
	pt, err := f.key.PublicKey.Bytes() // 0x04 || X || Y
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	n := (len(pt) - 1) / 2
	b64 := base64.RawURLEncoding.EncodeToString
	json.NewEncoder(w).Encode(map[string]any{
		"key": map[string]any{
			"kid":     "http://" + r.Host + "/keys/" + name + "/" + Version,
			"kty":     "EC-HSM",
			"crv":     f.crv,
			"key_ops": []string{"sign", "verify"},
			"x":       b64(pt[1 : 1+n]),
			"y":       b64(pt[1+n:]),
		},
		"attributes": map[string]any{"enabled": true, "exportable": false},
	})
}

func (f *Fake) get(w http.ResponseWriter, r *http.Request) {
	if r.PathValue("version") != Version {
		http.Error(w, `{"error":{"code":"KeyNotFound"}}`, http.StatusNotFound)
		return
	}
	f.bundle(w, r, r.PathValue("name"))
}

func (f *Fake) create(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Kty string `json:"kty"`
		Crv string `json:"crv"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if (req.Kty != "EC" && req.Kty != "EC-HSM") || req.Crv != f.crv {
		http.Error(w, "kvfake holds an "+f.crv+" key only", http.StatusBadRequest)
		return
	}
	f.bundle(w, r, r.PathValue("name"))
}

func (f *Fake) sign(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	f.signs++
	f.mu.Unlock()
	if !goodAPIVersion(w, r) || !goodToken(w, r) {
		return
	}
	f.mu.Lock()
	fail, status, retryAfter, wrong := f.failN > 0, f.failStatus, f.retryAfter, f.wrongKey
	if fail {
		f.failN--
	}
	f.mu.Unlock()
	if fail {
		if retryAfter != "" {
			w.Header().Set("Retry-After", retryAfter)
		}
		http.Error(w, `{"error":{"code":"Throttled"}}`, status)
		return
	}
	if r.PathValue("version") != Version {
		http.Error(w, `{"error":{"code":"KeyNotFound"}}`, http.StatusNotFound)
		return
	}
	var req struct {
		Alg   string `json:"alg"`
		Value string `json:"value"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	digest, err := base64.RawURLEncoding.DecodeString(req.Value)
	if err != nil || len(digest) != f.hash.Size() || req.Alg != "ES"+strconv.Itoa(f.hash.Size()*8) {
		http.Error(w, `{"error":{"code":"BadParameter"}}`, http.StatusBadRequest)
		return
	}
	key := f.key
	if wrong {
		key = f.other
	}
	rr, s, err := ecdsa.Sign(rand.Reader, key, digest)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	size := (key.Curve.Params().BitSize + 7) / 8
	sig := make([]byte, 2*size)
	rr.FillBytes(sig[:size])
	s.FillBytes(sig[size:])
	json.NewEncoder(w).Encode(map[string]string{
		"kid":   "http://" + r.Host + "/keys/" + r.PathValue("name") + "/" + Version,
		"value": base64.RawURLEncoding.EncodeToString(sig),
	})
}
