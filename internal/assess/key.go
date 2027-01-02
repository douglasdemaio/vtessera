package assess

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"time"

	"github.com/mr-tron/base58"

	"github.com/douglasdemaio/vtessera/internal/attest"
)

// KeyFile is the evaluator's own Ed25519 identity, stored outside any Git tree.
// It is never the marketplace's, a seller's or a buyer's key.
type KeyFile struct {
	PrivateKeyBase64 string `json:"privateKeyBase64"`
	PublicKeyBase58  string `json:"publicKeyBase58"`
	CreatedAt        string `json:"createdAt"`
}

// GenerateKey writes a new key file with mode 0600, refusing to replace an
// existing file: a new key is a new evaluator identity.
func GenerateKey(path string, now time.Time) (string, error) {
	if err := ensureOutsideGitRepo(path); err != nil {
		return "", err
	}
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return "", err
	}
	kf := KeyFile{
		PrivateKeyBase64: base64.StdEncoding.EncodeToString(priv),
		PublicKeyBase58:  base58.Encode(pub),
		CreatedAt:        now.UTC().Format(time.RFC3339Nano),
	}
	b, err := json.MarshalIndent(kf, "", "  ")
	if err != nil {
		return "", err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return "", fmt.Errorf("create key file: %w", err)
	}
	defer f.Close()
	if _, err := f.Write(append(b, '\n')); err != nil {
		return "", err
	}
	return kf.PublicKeyBase58, nil
}

// LoadKey reads an evaluator key file and refuses loose permissions, because a
// key readable by other processes cannot be treated as an exclusive identity.
func LoadKey(path string) (*attest.SigningKey, string, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, "", fmt.Errorf("load key: %w", err)
	}
	if info.Mode().Perm()&0077 != 0 {
		return nil, "", fmt.Errorf("key file %s must have mode 0600, has %04o", path, info.Mode().Perm())
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, "", err
	}
	var kf KeyFile
	if err := json.Unmarshal(b, &kf); err != nil {
		return nil, "", fmt.Errorf("key file: %w", err)
	}
	priv, err := base64.StdEncoding.DecodeString(kf.PrivateKeyBase64)
	if err != nil {
		return nil, "", fmt.Errorf("key file: privateKeyBase64 invalid")
	}
	key, err := attest.NewSigningKey(priv)
	if err != nil {
		return nil, "", err
	}
	id := key.PublicKeyBase58()
	if kf.PublicKeyBase58 != id {
		return nil, "", fmt.Errorf("key file publicKeyBase58 does not match the private key")
	}
	return key, id, nil
}
