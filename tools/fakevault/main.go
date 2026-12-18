// fakevault stands in for IMDS and Azure Key Vault in a QEMU boot check: it
// serves kvfake with the P-384 key in -key (created when missing), under the
// name kvfake.KeyName at version kvfake.Version, for the token
// kvfake.Token.
package main

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"log"
	"net"
	"net/http"
	"os"

	"github.com/siikanen/gokrazy-azure/keyvault/kvfake"
)

func main() {
	listen := flag.String("listen", "127.0.0.1:18444", "address to serve on")
	keyFile := flag.String("key", "", "PEM EC private key on P-384; created with mode 0600 when missing")
	flag.Parse()
	if *keyFile == "" {
		log.Fatal("fakevault: -key is required")
	}
	key, err := loadOrCreate(*keyFile)
	if err != nil {
		log.Fatalf("fakevault: %v", err)
	}
	ln, err := net.Listen("tcp", *listen)
	if err != nil {
		log.Fatalf("fakevault: %v", err)
	}
	fmt.Printf("fakevault: listening on %s\n", ln.Addr())
	log.Fatal(http.Serve(ln, kvfake.New(key)))
}

func loadOrCreate(path string) (*ecdsa.PrivateKey, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		key, err := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
		if err != nil {
			return nil, err
		}
		der, err := x509.MarshalECPrivateKey(key)
		if err != nil {
			return nil, err
		}
		pemBytes := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: der})
		if err := os.WriteFile(path, pemBytes, 0o600); err != nil {
			return nil, err
		}
		return key, nil
	}
	if err != nil {
		return nil, err
	}
	block, _ := pem.Decode(data)
	if block == nil {
		return nil, fmt.Errorf("%s: no PEM block", path)
	}
	var key *ecdsa.PrivateKey
	if block.Type == "PRIVATE KEY" { // PKCS #8, as openssl genpkey writes
		k, err := x509.ParsePKCS8PrivateKey(block.Bytes)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		var ok bool
		if key, ok = k.(*ecdsa.PrivateKey); !ok {
			return nil, fmt.Errorf("%s: not an EC key", path)
		}
	} else if key, err = x509.ParseECPrivateKey(block.Bytes); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if key.Curve != elliptic.P384() {
		return nil, fmt.Errorf("%s: key is on %s, want P-384", path, key.Curve.Params().Name)
	}
	return key, nil
}
