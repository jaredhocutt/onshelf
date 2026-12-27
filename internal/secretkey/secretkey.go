// Package secretkey loads the operator-provisioned OnShelf master key, derives
// per-purpose AES-256 keys from it with HKDF-SHA-256, and seals small secrets
// with AES-256-GCM (nonce || ciphertext) bound to caller AAD.
package secretkey

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// Size is the master key length in bytes.
const Size = 32

// Environment variables naming the master key source; exactly one must be set.
const (
	EnvFile   = "ONSHELF_MASTER_KEY_FILE"
	EnvBase64 = "ONSHELF_MASTER_KEY_BASE64"
)

// Purpose is a stable HKDF info label; each encrypted secret class has its own.
// Changing a label makes every secret sealed under it undecryptable.
type Purpose string

const (
	PurposeAudiobookshelf Purpose = "onshelf/v1/audiobookshelf-token"
	PurposeLLM            Purpose = "onshelf/v1/llm-api-key"
	PurposeEmbedding      Purpose = "onshelf/v1/embedding-api-key"
	PurposeReranker       Purpose = "onshelf/v1/reranker-api-key"
)

// ErrDecrypt reports a blob that fails authentication (wrong key, purpose, AAD, or tampering).
var ErrDecrypt = errors.New("secret could not be decrypted")

// MasterKey holds the 32-byte master key. Its formatting is redacted.
type MasterKey struct {
	key [Size]byte
}

func (*MasterKey) String() string   { return "secretkey.MasterKey(redacted)" }
func (*MasterKey) GoString() string { return "secretkey.MasterKey(redacted)" }

// NewMasterKey wraps exactly Size raw bytes.
func NewMasterKey(raw []byte) (*MasterKey, error) {
	if len(raw) != Size {
		return nil, fmt.Errorf("master key must be %d bytes, got %d", Size, len(raw))
	}
	m := &MasterKey{}
	copy(m.key[:], raw)
	return m, nil
}

// LoadMasterKey reads the master key from exactly one of EnvFile (a file of
// exactly Size raw bytes outside dataDir) or EnvBase64 (standard Base64 of
// exactly Size bytes). It never touches dataDir and errors never contain key
// material.
func LoadMasterKey(getenv func(string) string, dataDir string) (*MasterKey, error) {
	path, encoded := getenv(EnvFile), getenv(EnvBase64)
	switch {
	case path != "" && encoded != "":
		return nil, fmt.Errorf("both %s and %s are set; set exactly one", EnvFile, EnvBase64)
	case path != "":
		return loadFile(path, dataDir)
	case encoded != "":
		return decodeBase64(encoded)
	default:
		return nil, fmt.Errorf("master key is required: set %s or %s to a %d-byte key", EnvFile, EnvBase64, Size)
	}
}

func loadFile(path, dataDir string) (*MasterKey, error) {
	inside, err := within(path, dataDir)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", EnvFile, err)
	}
	if inside {
		return nil, fmt.Errorf("%s must point outside ONSHELF_DATA_DIR so backups of the data directory do not carry the key", EnvFile)
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("%s: open key file: %w", EnvFile, err)
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("%s: stat key file: %w", EnvFile, err)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s: key file %s is not a regular file", EnvFile, path)
	}
	raw, err := io.ReadAll(io.LimitReader(f, Size+1))
	if err != nil {
		return nil, fmt.Errorf("%s: read key file: %w", EnvFile, err)
	}
	if len(raw) != Size {
		return nil, fmt.Errorf("%s: key file must hold exactly %d raw bytes, got %s", EnvFile, Size, sizeDesc(len(raw)))
	}
	return NewMasterKey(raw)
}

func sizeDesc(n int) string {
	if n > Size {
		return fmt.Sprintf("more than %d", Size)
	}
	return fmt.Sprint(n)
}

func decodeBase64(encoded string) (*MasterKey, error) {
	raw, err := base64.StdEncoding.Strict().DecodeString(strings.TrimSpace(encoded))
	if err != nil {
		return nil, fmt.Errorf("%s is not valid standard Base64", EnvBase64)
	}
	if len(raw) != Size {
		return nil, fmt.Errorf("%s must decode to exactly %d bytes, got %d", EnvBase64, Size, len(raw))
	}
	return NewMasterKey(raw)
}

// within reports whether path resolves inside dir, following symlinks where
// the paths exist.
func within(path, dir string) (bool, error) {
	p, err := resolve(path)
	if err != nil {
		return false, err
	}
	d, err := resolve(dir)
	if err != nil {
		return false, err
	}
	rel, err := filepath.Rel(d, p)
	if err != nil {
		return false, fmt.Errorf("compare key file with data directory: %w", err)
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))), nil
}

func resolve(path string) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", fmt.Errorf("resolve %s: %w", path, err)
	}
	resolved, err := filepath.EvalSymlinks(abs)
	if errors.Is(err, os.ErrNotExist) {
		return abs, nil
	}
	if err != nil {
		return "", fmt.Errorf("resolve %s: %w", path, err)
	}
	return resolved, nil
}

// Box seals and opens AES-256-GCM blobs laid out as nonce || ciphertext.
type Box struct {
	gcm cipher.AEAD
}

func (*Box) String() string   { return "secretkey.Box(redacted)" }
func (*Box) GoString() string { return "secretkey.Box(redacted)" }

// Box returns a Box keyed by HKDF-SHA-256(master, info=purpose).
func (m *MasterKey) Box(purpose Purpose) (*Box, error) {
	if m == nil {
		return nil, errors.New("master key is required")
	}
	if purpose == "" {
		return nil, errors.New("key purpose is required")
	}
	return m.box(string(purpose), string(purpose))
}

// familyBoxDomain prefixes every family-scoped HKDF info string. Its NUL byte
// keeps scoped contexts disjoint from printable legacy purpose labels.
const familyBoxDomain = "onshelf/v1/family-box\x00"

// FamilyBox returns a Box keyed by HKDF-SHA-256(master, info=ctx) where ctx is
// familyBoxDomain followed by the family ID and purpose, each prefixed with its
// 4-byte big-endian length, so no two (family, purpose) pairs share a key and
// none collides with a legacy Box(purpose) key. familyID must be a canonical
// 32-character lowercase hexadecimal OnShelf ID.
func (m *MasterKey) FamilyBox(familyID string, purpose Purpose) (*Box, error) {
	if m == nil {
		return nil, errors.New("master key is required")
	}
	if !canonicalID(familyID) {
		return nil, fmt.Errorf("family ID %q must be 32 lowercase hexadecimal characters", familyID)
	}
	if purpose == "" {
		return nil, errors.New("key purpose is required")
	}
	info := make([]byte, 0, len(familyBoxDomain)+8+len(familyID)+len(purpose))
	info = append(info, familyBoxDomain...)
	info = binary.BigEndian.AppendUint32(info, uint32(len(familyID)))
	info = append(info, familyID...)
	info = binary.BigEndian.AppendUint32(info, uint32(len(purpose)))
	info = append(info, purpose...)
	return m.box(string(info), fmt.Sprintf("family %s %s", familyID, purpose))
}

// canonicalID reports whether id matches db.NewID's 32-character lowercase hex form.
func canonicalID(id string) bool {
	if len(id) != 32 {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// box derives an AES-256-GCM Box from HKDF info; label names it in errors.
func (m *MasterKey) box(info, label string) (*Box, error) {
	key, err := hkdf.Key(sha256.New, m.key[:], nil, info, Size)
	if err != nil {
		return nil, fmt.Errorf("derive %s key: %w", label, err)
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, fmt.Errorf("init aes cipher: %w", err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("init aes-gcm: %w", err)
	}
	return &Box{gcm: gcm}, nil
}

// Seal encrypts plain with a fresh random nonce, authenticating aad.
func (b *Box) Seal(plain, aad []byte) ([]byte, error) {
	nonce := make([]byte, b.gcm.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, fmt.Errorf("generate aes-gcm nonce: %w", err)
	}
	return b.gcm.Seal(nonce, nonce, plain, aad), nil
}

// Open decrypts a Seal blob, returning ErrDecrypt on any authentication failure.
func (b *Box) Open(blob, aad []byte) ([]byte, error) {
	if len(blob) < b.gcm.NonceSize()+b.gcm.Overhead() {
		return nil, ErrDecrypt
	}
	n := b.gcm.NonceSize()
	plain, err := b.gcm.Open(nil, blob[:n], blob[n:], aad)
	if err != nil {
		return nil, ErrDecrypt
	}
	return plain, nil
}
