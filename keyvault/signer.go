package keyvault

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"math/big"

	"golang.org/x/crypto/cryptobyte"
	"golang.org/x/crypto/cryptobyte/asn1"
)

// signer is a crypto.Signer whose private key stays in Key Vault.
type signer struct {
	c    *Client
	path string // {name}/{version}/sign
	pub  *ecdsa.PublicKey
	alg  string
	hash crypto.Hash
}

func (s *signer) Public() crypto.PublicKey { return s.pub }

// Sign asks Key Vault to sign digest, which must come from the hash the
// key's curve goes with (SHA-256 for P-256, SHA-384 for P-384, SHA-512 for
// P-521). It returns an ASN.1 DER signature, checked against the public key.
// rand is not used.
func (s *signer) Sign(_ io.Reader, digest []byte, opts crypto.SignerOpts) ([]byte, error) {
	if opts.HashFunc() != s.hash || len(digest) != s.hash.Size() {
		return nil, fmt.Errorf("keyvault: %s needs a %d-byte %v digest, got %d bytes of %v",
			s.alg, s.hash.Size(), s.hash, len(digest), opts.HashFunc())
	}
	req := map[string]string{"alg": s.alg, "value": base64.RawURLEncoding.EncodeToString(digest)}
	var resp struct{ Value string }
	if err := s.c.call(context.Background(), "POST", s.path, req, &resp, attemptTimeout); err != nil {
		return nil, err
	}
	raw, err := base64.RawURLEncoding.DecodeString(resp.Value)
	if err != nil {
		return nil, fmt.Errorf("keyvault: signature: %w", err)
	}
	size := (s.pub.Curve.Params().BitSize + 7) / 8
	if len(raw) != 2*size {
		return nil, fmt.Errorf("keyvault: signature length %d, want %d", len(raw), 2*size)
	}
	var b cryptobyte.Builder
	b.AddASN1(asn1.SEQUENCE, func(b *cryptobyte.Builder) {
		b.AddASN1BigInt(new(big.Int).SetBytes(raw[:size]))
		b.AddASN1BigInt(new(big.Int).SetBytes(raw[size:]))
	})
	sig, err := b.Bytes()
	if err != nil {
		return nil, err
	}
	if !ecdsa.VerifyASN1(s.pub, digest, sig) {
		return nil, errors.New("keyvault: signature does not verify")
	}
	return sig, nil
}
