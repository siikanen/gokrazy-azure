// Package kvfake stands in for IMDS and Azure Key Vault in tests and QEMU
// boot checks: a small vault of EC keys, with versions, and secrets, and the
// VM's user data.
package kvfake

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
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

// Op is a kind of Key Vault request that Deny can refuse.
type Op int

const (
	OpGetKey    Op = iota // GET a key, its newest version or its versions
	OpCreateKey           // POST /keys/{name}/create
	OpGetSecret           // GET /secrets/{name}
	OpSetSecret           // PUT /secrets/{name}
)

// Fake serves IMDS's token and compute metadata routes and Key Vault's key
// and secret routes for the keys and secrets it holds. Versions of a key are
// fake0001, fake0002, … in the order they were added; a key's created time
// is that number. Each version has a kind, which its bundles report: its kty
// ("EC-HSM" or "EC") and whether it is exportable. A name or version it does
// not hold answers 404.
// As the real services do, it answers 400 to a token request whose resource
// is not https://vault.azure.net, to a metadata request without
// api-version 2021-01-01, and to a Key Vault request whose api-version is
// not 7.4, and 401 to a Key Vault request without the token.
type Fake struct {
	mux *http.ServeMux

	mu         sync.Mutex
	keys       map[string][]keyVersion // oldest first
	secrets    map[string]string
	userData   []byte
	deny       map[Op]int
	onChange   func()
	signs      int
	failN      int
	failStatus int
	retryAfter string
	wrongKey   bool
}

// keyVersion is one version of a key, and its kind.
type keyVersion struct {
	key        *ecdsa.PrivateKey
	kty        string // "EC-HSM" or "EC"
	exportable bool
}

// curves maps Key Vault's curve names to the curve and its signing hash.
var curves = map[string]struct {
	curve elliptic.Curve
	hash  crypto.Hash
}{
	"P-256": {elliptic.P256(), crypto.SHA256},
	"P-384": {elliptic.P384(), crypto.SHA384},
	"P-521": {elliptic.P521(), crypto.SHA512},
}

// curveName is Key Vault's name for c, or "" when the fake does not hold
// keys on c.
func curveName(c elliptic.Curve) string {
	for name, cv := range curves {
		if cv.curve == c {
			return name
		}
	}
	return ""
}

// Empty returns a Fake with no keys and no secrets.
func Empty() *Fake {
	f := &Fake{
		mux:     http.NewServeMux(),
		keys:    map[string][]keyVersion{},
		secrets: map[string]string{},
		deny:    map[Op]int{},
	}
	f.mux.HandleFunc("GET /metadata/identity/oauth2/token", f.token)
	f.mux.HandleFunc("GET /metadata/instance/compute", f.compute)
	f.mux.HandleFunc("GET /keys/{name}", f.vault(OpGetKey, f.latest))
	f.mux.HandleFunc("GET /keys/{name}/versions", f.vault(OpGetKey, f.versions))
	f.mux.HandleFunc("GET /keys/{name}/{version}", f.vault(OpGetKey, f.get))
	f.mux.HandleFunc("POST /keys/{name}/create", f.vault(OpCreateKey, f.create))
	f.mux.HandleFunc("POST /keys/{name}/{version}/sign", f.sign)
	f.mux.HandleFunc("GET /secrets/{name}", f.vault(OpGetSecret, f.getSecret))
	f.mux.HandleFunc("PUT /secrets/{name}", f.vault(OpSetSecret, f.setSecret))
	return f
}

// New returns a Fake holding key, which must be on P-256, P-384 or P-521,
// as KeyName at Version.
func New(key *ecdsa.PrivateKey) *Fake {
	f := Empty()
	f.AddKey(KeyName, key)
	return f
}

// AddKey stores key, which must be on P-256, P-384 or P-521, as the newest
// version of the key called name, an HSM key that cannot be exported, and
// returns that version.
func (f *Fake) AddKey(name string, key *ecdsa.PrivateKey) (version string) {
	return f.AddKeyOfKind(name, key, "EC-HSM", false)
}

// AddKeyOfKind is AddKey for a key of type kty, "EC-HSM" or "EC", that can
// be exported when exportable is true.
func (f *Fake) AddKeyOfKind(name string, key *ecdsa.PrivateKey, kty string, exportable bool) (version string) {
	return versionName(f.addKey(name, keyVersion{key: key, kty: kty, exportable: exportable}))
}

// addKey stores v as the newest version of the key called name and returns
// the version's number.
func (f *Fake) addKey(name string, v keyVersion) int {
	if curveName(v.key.Curve) == "" {
		panic("kvfake: key not on P-256, P-384 or P-521")
	}
	if v.kty != "EC-HSM" && v.kty != "EC" {
		panic("kvfake: key type not EC-HSM or EC")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.keys[name] = append(f.keys[name], v)
	return len(f.keys[name])
}

func versionName(n int) string { return fmt.Sprintf("fake%04d", n) }

// KeyCount is the number of versions of the key called name.
func (f *Fake) KeyCount(name string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.keys[name])
}

// Secret returns the value of the secret called name.
func (f *Fake) Secret(name string) (value string, ok bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	value, ok = f.secrets[name]
	return value, ok
}

// PutSecret stores value as the secret called name.
func (f *Fake) PutSecret(name, value string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.secrets[name] = value
}

// SetUserData sets the VM's user data; nil means the VM has none.
func (f *Fake) SetUserData(data []byte) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.userData = data
}

// Deny makes requests of op that carry the right api-version and token
// answer status. A status of 0 lets them through again.
func (f *Fake) Deny(op Op, status int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if status == 0 {
		delete(f.deny, op)
	} else {
		f.deny[op] = status
	}
}

// OnChange sets fn to be called after each key creation and each secret
// write over HTTP, once the change is stored.
func (f *Fake) OnChange(fn func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.onChange = fn
}

func (f *Fake) changed() {
	f.mu.Lock()
	fn := f.onChange
	f.mu.Unlock()
	if fn != nil {
		fn()
	}
}

// snapshot is the JSON form of Snapshot: each key's versions, oldest first,
// as PKCS #8 PEM, their kinds in the same order, and the secrets. A key
// without kinds (a snapshot from before kinds were kept) holds HSM keys that
// cannot be exported.
type snapshot struct {
	Keys    map[string][]string `json:"keys"`
	Kinds   map[string][]kind   `json:"kinds,omitempty"`
	Secrets map[string]string   `json:"secrets"`
}

type kind struct {
	Kty        string `json:"kty"`
	Exportable bool   `json:"exportable"`
}

// Snapshot returns the keys and secrets as JSON, for Restore.
func (f *Fake) Snapshot() ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	s := snapshot{Keys: map[string][]string{}, Kinds: map[string][]kind{}, Secrets: f.secrets}
	for name, versions := range f.keys {
		for _, v := range versions {
			der, err := x509.MarshalPKCS8PrivateKey(v.key)
			if err != nil {
				return nil, err
			}
			s.Keys[name] = append(s.Keys[name], string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})))
			s.Kinds[name] = append(s.Kinds[name], kind{Kty: v.kty, Exportable: v.exportable})
		}
	}
	return json.MarshalIndent(s, "", "  ")
}

// Restore returns a Fake holding the keys and secrets of a Snapshot.
func Restore(data []byte) (*Fake, error) {
	var s snapshot
	if err := json.Unmarshal(data, &s); err != nil {
		return nil, fmt.Errorf("kvfake: %w", err)
	}
	f := Empty()
	for name, versions := range s.Keys {
		kinds := s.Kinds[name]
		if kinds != nil && len(kinds) != len(versions) {
			return nil, fmt.Errorf("kvfake: key %s: %d versions but %d kinds", name, len(versions), len(kinds))
		}
		for i, p := range versions {
			block, _ := pem.Decode([]byte(p))
			if block == nil || block.Type != "PRIVATE KEY" {
				return nil, fmt.Errorf("kvfake: key %s version %d: no PKCS #8 PEM block", name, i+1)
			}
			k, err := x509.ParsePKCS8PrivateKey(block.Bytes)
			if err != nil {
				return nil, fmt.Errorf("kvfake: key %s version %d: %w", name, i+1, err)
			}
			ek, ok := k.(*ecdsa.PrivateKey)
			if !ok || curveName(ek.Curve) == "" {
				return nil, fmt.Errorf("kvfake: key %s version %d: not an EC key on P-256, P-384 or P-521", name, i+1)
			}
			v := keyVersion{key: ek, kty: "EC-HSM"}
			if kinds != nil {
				v.kty, v.exportable = kinds[i].Kty, kinds[i].Exportable
			}
			if v.kty != "EC-HSM" && v.kty != "EC" {
				return nil, fmt.Errorf("kvfake: key %s version %d: key type %q, want EC-HSM or EC", name, i+1, v.kty)
			}
			f.keys[name] = append(f.keys[name], v)
		}
	}
	for name, v := range s.Secrets {
		f.secrets[name] = v
	}
	return f, nil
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

// compute answers the instance compute metadata, with the user data.
func (f *Fake) compute(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Metadata") != "true" {
		http.Error(w, "Metadata: true required", http.StatusBadRequest)
		return
	}
	if r.URL.Query().Get("api-version") != "2021-01-01" {
		http.Error(w, `{"error":"Bad request. api-version 2021-01-01 required"}`, http.StatusBadRequest)
		return
	}
	f.mu.Lock()
	ud := base64.StdEncoding.EncodeToString(f.userData)
	f.mu.Unlock()
	json.NewEncoder(w).Encode(map[string]string{"name": "fake", "userData": ud})
}

// vault checks a Key Vault request's api-version and token, then answers a
// denied op its status, and hands any other request to h.
func (f *Fake) vault(op Op, h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !goodAPIVersion(w, r) || !goodToken(w, r) {
			return
		}
		f.mu.Lock()
		status := f.deny[op]
		f.mu.Unlock()
		if status != 0 {
			http.Error(w, `{"error":{"code":"Forbidden"}}`, status)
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

func goodToken(w http.ResponseWriter, r *http.Request) bool {
	if r.Header.Get("Authorization") != "Bearer "+Token {
		http.Error(w, `{"error":{"code":"Unauthorized"}}`, http.StatusUnauthorized)
		return false
	}
	return true
}

func keyNotFound(w http.ResponseWriter) {
	http.Error(w, `{"error":{"code":"KeyNotFound"}}`, http.StatusNotFound)
}

// lookup returns the version called ver of the key called name, and its
// number; ver "" means the newest. It returns nil when there is no such key.
func (f *Fake) lookup(name, ver string) (*keyVersion, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	versions := f.keys[name]
	if len(versions) == 0 {
		return nil, 0
	}
	if ver == "" {
		v := versions[len(versions)-1]
		return &v, len(versions)
	}
	for i, v := range versions {
		if versionName(i+1) == ver {
			return &v, i + 1
		}
	}
	return nil, 0
}

func kid(r *http.Request, name string, n int) string {
	return "http://" + r.Host + "/keys/" + name + "/" + versionName(n)
}

// bundle writes version n of the key called name as Key Vault's KeyBundle.
func bundle(w http.ResponseWriter, r *http.Request, name string, n int, v *keyVersion) {
	key := v.key
	pt, err := key.PublicKey.Bytes() // 0x04 || X || Y
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	size := (len(pt) - 1) / 2
	b64 := base64.RawURLEncoding.EncodeToString
	json.NewEncoder(w).Encode(map[string]any{
		"key": map[string]any{
			"kid":     kid(r, name, n),
			"kty":     v.kty,
			"crv":     curveName(key.Curve),
			"key_ops": []string{"sign", "verify"},
			"x":       b64(pt[1 : 1+size]),
			"y":       b64(pt[1+size:]),
		},
		"attributes": map[string]any{"enabled": true, "exportable": v.exportable, "created": n},
	})
}

func (f *Fake) latest(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	key, n := f.lookup(name, "")
	if key == nil {
		keyNotFound(w)
		return
	}
	bundle(w, r, name, n, key)
}

func (f *Fake) get(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	key, n := f.lookup(name, r.PathValue("version"))
	if key == nil {
		keyNotFound(w)
		return
	}
	bundle(w, r, name, n, key)
}

func (f *Fake) versions(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	n := f.KeyCount(name)
	if n == 0 {
		keyNotFound(w)
		return
	}
	items := make([]map[string]any, n)
	for i := range items {
		items[i] = map[string]any{
			"kid":        kid(r, name, i+1),
			"attributes": map[string]any{"enabled": true, "created": i + 1},
		}
	}
	json.NewEncoder(w).Encode(map[string]any{"value": items, "nextLink": nil})
}

func (f *Fake) create(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Kty        string `json:"kty"`
		Crv        string `json:"crv"`
		Attributes struct {
			Exportable bool `json:"exportable"`
		} `json:"attributes"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	cv, ok := curves[req.Crv]
	if (req.Kty != "EC" && req.Kty != "EC-HSM") || !ok {
		http.Error(w, `{"error":{"code":"BadParameter","message":"kvfake creates EC keys on P-256, P-384 or P-521 only"}}`, http.StatusBadRequest)
		return
	}
	key, err := ecdsa.GenerateKey(cv.curve, rand.Reader)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	name := r.PathValue("name")
	v := keyVersion{key: key, kty: req.Kty, exportable: req.Attributes.Exportable}
	n := f.addKey(name, v)
	f.changed()
	bundle(w, r, name, n, &v)
}

func secretID(r *http.Request, name string) string {
	return "http://" + r.Host + "/secrets/" + name + "/" + versionName(1)
}

func (f *Fake) getSecret(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	v, ok := f.Secret(name)
	if !ok {
		http.Error(w, `{"error":{"code":"SecretNotFound"}}`, http.StatusNotFound)
		return
	}
	json.NewEncoder(w).Encode(map[string]string{"id": secretID(r, name), "value": v})
}

func (f *Fake) setSecret(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Value       *string `json:"value"`
		ContentType string  `json:"contentType"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Value == nil {
		http.Error(w, `{"error":{"code":"BadParameter","message":"a value is required"}}`, http.StatusBadRequest)
		return
	}
	name := r.PathValue("name")
	f.PutSecret(name, *req.Value)
	f.changed()
	json.NewEncoder(w).Encode(map[string]string{"id": secretID(r, name), "value": *req.Value, "contentType": req.ContentType})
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
	name := r.PathValue("name")
	v, n := f.lookup(name, r.PathValue("version"))
	if v == nil {
		keyNotFound(w)
		return
	}
	key := v.key
	var req struct {
		Alg   string `json:"alg"`
		Value string `json:"value"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	hash := curves[curveName(key.Curve)].hash
	digest, err := base64.RawURLEncoding.DecodeString(req.Value)
	if err != nil || len(digest) != hash.Size() || req.Alg != "ES"+strconv.Itoa(hash.Size()*8) {
		http.Error(w, `{"error":{"code":"BadParameter"}}`, http.StatusBadRequest)
		return
	}
	if wrong {
		if key, err = ecdsa.GenerateKey(key.Curve, rand.Reader); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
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
		"kid":   kid(r, name, n),
		"value": base64.RawURLEncoding.EncodeToString(sig),
	})
}
