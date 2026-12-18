package crypto

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
)

// KeyPair contains an Ed25519 key pair and its hex encodings for JSON config files.
type KeyPair struct {
	PublicKey  ed25519.PublicKey
	PrivateKey ed25519.PrivateKey
	PublicKeyHex  string
	PrivateKeyHex string
}

func keyPairFromSeed(seed []byte) *KeyPair {
	priv := ed25519.NewKeyFromSeed(seed)
	pub := priv.Public().(ed25519.PublicKey)
	return &KeyPair{
		PublicKey: pub, PrivateKey: priv,
		PublicKeyHex: hex.EncodeToString(pub), PrivateKeyHex: hex.EncodeToString(priv),
	}
}

// DeriveReplicaKeyPair deterministically derives a keypair for a flattened replica ID.
func DeriveReplicaKeyPair(seed string, globalID int) (*KeyPair, error) {
	material := sha256.Sum256([]byte(fmt.Sprintf("sharper-replica-key:%s:%d", seed, globalID)))
	return keyPairFromSeed(material[:]), nil
}

// DeriveClientKeyPair derives the deterministic signing key used by local benchmark clients.
func DeriveClientKeyPair(clientID string) (*KeyPair, error) {
	material := sha256.Sum256([]byte("sharper-client-key:" + clientID))
	return keyPairFromSeed(material[:]), nil
}

func DecodePublicKey(key string) (ed25519.PublicKey, error) {
	raw, err := hex.DecodeString(key)
	if err != nil {
		return nil, fmt.Errorf("decode public key: %w", err)
	}
	if len(raw) != ed25519.PublicKeySize {
		return nil, fmt.Errorf("invalid Ed25519 public key length %d", len(raw))
	}
	return ed25519.PublicKey(raw), nil
}

func EncodePublicKey(key ed25519.PublicKey) string { return hex.EncodeToString(key) }
func Sign(key ed25519.PrivateKey, payload []byte) []byte { return ed25519.Sign(key, payload) }
func Verify(key ed25519.PublicKey, payload, signature []byte) bool {
	return len(key) == ed25519.PublicKeySize && len(signature) == ed25519.SignatureSize && ed25519.Verify(key, payload, signature)
}
func HashBytes(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}
