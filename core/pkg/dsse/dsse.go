// Package dsse implements Dead Simple Signing Envelopes (DSSE v1.0) with
// Ed25519 signers. Signatures cover the Pre-Authentication Encoding (PAE) of
// payloadType and payload, so neither can be swapped without detection.
package dsse

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
)

var (
	ErrNoSignatures     = errors.New("dsse: envelope has no signatures")
	ErrPayloadType      = errors.New("dsse: unexpected payloadType")
	ErrThresholdNotMet  = errors.New("dsse: signature threshold not met")
	ErrMalformedPayload = errors.New("dsse: payload is not valid base64")
	ErrUnknownKey       = errors.New("dsse: no trusted key for signature")
)

type Signature struct {
	KeyID string `json:"keyid"`
	Sig   string `json:"sig"`
}

type Envelope struct {
	PayloadType string      `json:"payloadType"`
	Payload     string      `json:"payload"`
	Signatures  []Signature `json:"signatures"`
}

// PAE is the DSSE v1 pre-authentication encoding.
func PAE(payloadType string, payload []byte) []byte {
	b := []byte("DSSEv1 ")
	b = append(b, strconv.Itoa(len(payloadType))...)
	b = append(b, ' ')
	b = append(b, payloadType...)
	b = append(b, ' ')
	b = append(b, strconv.Itoa(len(payload))...)
	b = append(b, ' ')
	return append(b, payload...)
}

type Signer interface {
	KeyID() string
	Sign(msg []byte) ([]byte, error)
}

type Verifier interface {
	KeyID() string
	Verify(msg, sig []byte) bool
}

// KeyIDFor derives a stable key id from an Ed25519 public key.
func KeyIDFor(pub ed25519.PublicKey) string {
	sum := sha256.Sum256(pub)
	return "sha256:" + hex.EncodeToString(sum[:])
}

type Ed25519Signer struct{ priv ed25519.PrivateKey }

func NewEd25519Signer(priv ed25519.PrivateKey) *Ed25519Signer { return &Ed25519Signer{priv: priv} }
func (s *Ed25519Signer) KeyID() string {
	return KeyIDFor(s.priv.Public().(ed25519.PublicKey))
}
func (s *Ed25519Signer) Sign(msg []byte) ([]byte, error) { return ed25519.Sign(s.priv, msg), nil }
func (s *Ed25519Signer) Verifier() *Ed25519Verifier {
	return &Ed25519Verifier{pub: s.priv.Public().(ed25519.PublicKey)}
}

type Ed25519Verifier struct{ pub ed25519.PublicKey }

func NewEd25519Verifier(pub ed25519.PublicKey) *Ed25519Verifier { return &Ed25519Verifier{pub: pub} }
func (v *Ed25519Verifier) KeyID() string                        { return KeyIDFor(v.pub) }
func (v *Ed25519Verifier) Verify(msg, sig []byte) bool          { return ed25519.Verify(v.pub, msg, sig) }

// Keyring maps key ids to trusted verifiers.
type Keyring map[string]Verifier

func NewKeyring(vs ...Verifier) Keyring {
	k := Keyring{}
	for _, v := range vs {
		k[v.KeyID()] = v
	}
	return k
}

// Sign produces an envelope signed by every signer given.
func Sign(payloadType string, payload []byte, signers ...Signer) (Envelope, error) {
	if len(signers) == 0 {
		return Envelope{}, ErrNoSignatures
	}
	msg := PAE(payloadType, payload)
	env := Envelope{PayloadType: payloadType, Payload: base64.StdEncoding.EncodeToString(payload)}
	for _, s := range signers {
		sig, err := s.Sign(msg)
		if err != nil {
			return Envelope{}, fmt.Errorf("dsse: sign: %w", err)
		}
		env.Signatures = append(env.Signatures, Signature{KeyID: s.KeyID(), Sig: base64.StdEncoding.EncodeToString(sig)})
	}
	return env, nil
}

// Verify checks that at least threshold distinct trusted keys signed the
// envelope and returns the authenticated payload. Signatures from unknown keys
// or that fail verification never count toward the threshold.
func Verify(env Envelope, wantType string, keys Keyring, threshold int) ([]byte, []string, error) {
	if threshold < 1 {
		threshold = 1
	}
	if env.PayloadType != wantType {
		return nil, nil, fmt.Errorf("%w: got %q want %q", ErrPayloadType, env.PayloadType, wantType)
	}
	if len(env.Signatures) == 0 {
		return nil, nil, ErrNoSignatures
	}
	payload, err := base64.StdEncoding.Strict().DecodeString(env.Payload)
	if err != nil {
		return nil, nil, ErrMalformedPayload
	}
	msg := PAE(env.PayloadType, payload)
	accepted := map[string]bool{}
	var order []string
	for _, s := range env.Signatures {
		v, ok := keys[s.KeyID]
		if !ok || accepted[s.KeyID] {
			continue
		}
		sig, err := base64.StdEncoding.Strict().DecodeString(s.Sig)
		if err != nil || !v.Verify(msg, sig) {
			continue
		}
		accepted[s.KeyID] = true
		order = append(order, s.KeyID)
	}
	if len(order) < threshold {
		return nil, order, fmt.Errorf("%w: %d of %d", ErrThresholdNotMet, len(order), threshold)
	}
	return payload, order, nil
}

// PublicKeyHex returns the signer's public key, hex encoded, for publishing
// in trust roots and test vectors.
func (s *Ed25519Signer) PublicKeyHex() string {
	return hex.EncodeToString(s.priv.Public().(ed25519.PublicKey))
}
