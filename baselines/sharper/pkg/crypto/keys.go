package crypto

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
)

// KeyPair holds hex and raw byte representations of an Ed25519 key pair.
type KeyPair struct {
	PublicKeyHex  string
	PrivateKeyHex string
	PubKey        ed25519.PublicKey
	PrivKey       ed25519.PrivateKey
}

// DeriveReplicaKeyPair deterministically derives an Ed25519 keypair for a replica node.
func DeriveReplicaKeyPair(seed string, globalID int) (*KeyPair, error) {
	rawSeed := sha256.Sum256([]byte(fmt.Sprintf("%s-replica-%d", seed, globalID)))
	privKey := ed25519.NewKeyFromSeed(rawSeed[:])
	pubKey := privKey.Public().(ed25519.PublicKey)

	return &KeyPair{
		PublicKeyHex:  hex.EncodeToString(pubKey),
		PrivateKeyHex: hex.EncodeToString(privKey),
		PubKey:        pubKey,
		PrivKey:       privKey,
	}, nil
}

// DeriveClientKeyPair deterministically derives an Ed25519 keypair for a client.
func DeriveClientKeyPair(clientID string) (*KeyPair, error) {
	rawSeed := sha256.Sum256([]byte(fmt.Sprintf("sharper-client-seed-%s", clientID)))
	privKey := ed25519.NewKeyFromSeed(rawSeed[:])
	pubKey := privKey.Public().(ed25519.PublicKey)

	return &KeyPair{
		PublicKeyHex:  hex.EncodeToString(pubKey),
		PrivateKeyHex: hex.EncodeToString(privKey),
		PubKey:        pubKey,
		PrivKey:       privKey,
	}, nil
}

// Sign creates an hex-encoded Ed25519 signature over message bytes.
func Sign(privKey ed25519.PrivateKey, msg []byte) string {
	sig := ed25519.Sign(privKey, msg)
	return hex.EncodeToString(sig)
}

// Verify checks an hex-encoded Ed25519 signature against message bytes.
func Verify(pubKey ed25519.PublicKey, msg []byte, sigHex string) bool {
	sigBytes, err := hex.DecodeString(sigHex)
	if err != nil {
		return false
	}
	return ed25519.Verify(pubKey, msg, sigBytes)
}

// HashBytes computes the hex-encoded SHA-256 digest of data.
func HashBytes(data []byte) string {
	h := sha256.Sum256(data)
	return hex.EncodeToString(h[:])
}
