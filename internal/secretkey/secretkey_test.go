package secretkey

import (
	"bytes"
	"encoding/base64"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func env(vals map[string]string) func(string) string {
	return func(k string) string { return vals[k] }
}

func writeKey(t *testing.T, dir string, raw []byte) string {
	t.Helper()
	path := filepath.Join(dir, "master.key")
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestLoadMasterKeySources(t *testing.T) {
	t.Parallel()
	raw := bytes.Repeat([]byte{0xA5}, Size)
	dataDir := filepath.Join(t.TempDir(), "data")
	path := writeKey(t, t.TempDir(), raw)

	fromFile, err := LoadMasterKey(env(map[string]string{EnvFile: path}), dataDir)
	if err != nil {
		t.Fatalf("file source: %v", err)
	}
	fromB64, err := LoadMasterKey(env(map[string]string{EnvBase64: base64.StdEncoding.EncodeToString(raw) + "\n"}), dataDir)
	if err != nil {
		t.Fatalf("base64 source: %v", err)
	}
	if fromFile.key != fromB64.key || !bytes.Equal(fromFile.key[:], raw) {
		t.Fatal("file and base64 sources must yield the same key")
	}
	if _, err := os.Stat(dataDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("loading must not create the data dir: %v", err)
	}
}

func TestLoadMasterKeyRejections(t *testing.T) {
	t.Parallel()
	secret := bytes.Repeat([]byte{0x5A}, Size)
	secretB64 := base64.StdEncoding.EncodeToString(secret)
	outside := t.TempDir()
	dataDir := t.TempDir()
	good := writeKey(t, outside, secret)
	short := filepath.Join(outside, "short.key")
	long := filepath.Join(outside, "long.key")
	if err := os.WriteFile(short, secret[:31], 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(long, append(append([]byte{}, secret...), '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	inData := writeKey(t, dataDir, secret)
	link := filepath.Join(outside, "link.key")
	if err := os.Symlink(inData, link); err != nil {
		t.Fatal(err)
	}
	unreadable := filepath.Join(outside, "unreadable.key")
	if err := os.WriteFile(unreadable, secret, 0o000); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name string
		env  map[string]string
		want string
	}{
		{"missing", nil, "master key is required"},
		{"dual", map[string]string{EnvFile: good, EnvBase64: secretB64}, "set exactly one"},
		{"file absent", map[string]string{EnvFile: filepath.Join(outside, "nope.key")}, EnvFile},
		{"file is dir", map[string]string{EnvFile: outside}, "not a regular file"},
		{"file short", map[string]string{EnvFile: short}, "got 31"},
		{"file long", map[string]string{EnvFile: long}, "more than 32"},
		{"file in data dir", map[string]string{EnvFile: inData}, "outside ONSHELF_DATA_DIR"},
		{"symlink into data dir", map[string]string{EnvFile: link}, "outside ONSHELF_DATA_DIR"},
		{"base64 malformed", map[string]string{EnvBase64: secretB64[:43] + "!"}, "not valid standard Base64"},
		{"base64 url alphabet", map[string]string{EnvBase64: base64.URLEncoding.EncodeToString(bytes.Repeat([]byte{0xFF}, Size))}, "not valid standard Base64"},
		{"base64 unpadded", map[string]string{EnvBase64: base64.RawStdEncoding.EncodeToString(secret)}, "not valid standard Base64"},
		{"base64 wrong length", map[string]string{EnvBase64: base64.StdEncoding.EncodeToString(secret[:16])}, "got 16"},
	}
	if os.Geteuid() != 0 {
		cases = append(cases, struct {
			name string
			env  map[string]string
			want string
		}{"file unreadable", map[string]string{EnvFile: unreadable}, "open key file"})
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			m, err := LoadMasterKey(env(tc.env), dataDir)
			if err == nil {
				t.Fatalf("expected rejection, got %v", m)
			}
			msg := err.Error()
			if !strings.Contains(msg, tc.want) {
				t.Fatalf("error %q missing %q", msg, tc.want)
			}
			if strings.Contains(msg, secretB64) || strings.Contains(msg, secretB64[:12]) || bytes.Contains([]byte(msg), secret[:8]) {
				t.Fatalf("error leaks key material: %q", msg)
			}
		})
	}
}

func TestMasterKeyPurposeIsolation(t *testing.T) {
	t.Parallel()
	m, err := NewMasterKey(bytes.Repeat([]byte{3}, Size))
	if err != nil {
		t.Fatal(err)
	}
	if s := m.String(); strings.Contains(s, "\x03") || !strings.Contains(s, "redacted") {
		t.Fatalf("String must redact: %q", s)
	}
	purposes := []Purpose{PurposeAudiobookshelf, PurposeLLM, PurposeEmbedding, PurposeReranker}
	aad := []byte("shared-aad")
	plain := []byte("token-value")
	for _, sealP := range purposes {
		sealer, err := m.Box(sealP)
		if err != nil {
			t.Fatal(err)
		}
		blob, err := sealer.Seal(plain, aad)
		if err != nil {
			t.Fatal(err)
		}
		again, err := sealer.Seal(plain, aad)
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Equal(blob, again) {
			t.Fatalf("%s: nonces must be fresh", sealP)
		}
		for _, openP := range purposes {
			opener, err := m.Box(openP)
			if err != nil {
				t.Fatal(err)
			}
			got, err := opener.Open(blob, aad)
			if sealP == openP {
				if err != nil || !bytes.Equal(got, plain) {
					t.Fatalf("%s round-trip: %q, %v", sealP, got, err)
				}
				if _, err := opener.Open(blob, []byte("other-aad")); !errors.Is(err, ErrDecrypt) {
					t.Fatalf("%s: wrong AAD must fail, got %v", sealP, err)
				}
				continue
			}
			if !errors.Is(err, ErrDecrypt) {
				t.Fatalf("sealed %s opened as %s: want ErrDecrypt, got %v", sealP, openP, err)
			}
		}
	}
	other, err := NewMasterKey(bytes.Repeat([]byte{4}, Size))
	if err != nil {
		t.Fatal(err)
	}
	a, _ := m.Box(PurposeLLM)
	b, _ := other.Box(PurposeLLM)
	blob, err := a.Seal(plain, aad)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.Open(blob, aad); !errors.Is(err, ErrDecrypt) {
		t.Fatalf("different master key must fail, got %v", err)
	}
}
