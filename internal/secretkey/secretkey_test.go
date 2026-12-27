package secretkey

import (
	"bytes"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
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

const (
	famA = "0123456789abcdef0123456789abcdef"
	famB = "fedcba9876543210fedcba9876543210"
)

func fixtureKey(t *testing.T) *MasterKey {
	t.Helper()
	m, err := NewMasterKey(bytes.Repeat([]byte{0x42}, Size))
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func mustHex(t *testing.T, s string) []byte {
	t.Helper()
	b, err := hex.DecodeString(s)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// Fixtures were sealed once and pinned: the legacy blob by the pre-family code,
// so changes to either derivation make stored secrets fail here first.
func TestBoxFixturesStayDecryptable(t *testing.T) {
	t.Parallel()
	m := fixtureKey(t)
	legacy, err := m.Box(PurposeAudiobookshelf)
	if err != nil {
		t.Fatal(err)
	}
	got, err := legacy.Open(mustHex(t, "42cc35ed03f45fefe0b4066be87d0b851cf570e9f9462b90beb8160651363e7aca1a470bead6d47b"), []byte("aad"))
	if err != nil || string(got) != "legacy-token" {
		t.Fatalf("legacy fixture: %q, %v", got, err)
	}
	family, err := m.FamilyBox(famA, PurposeLLM)
	if err != nil {
		t.Fatal(err)
	}
	got, err = family.Open(mustHex(t, "afa5d2065ef1ef6635b3ca3b9509c08e1c6ac3b975794f979f1dfe0104edaccc7d7237a6ace3e4b4"), []byte("aad"))
	if err != nil || string(got) != "family-token" {
		t.Fatalf("family fixture: %q, %v", got, err)
	}
}

func TestFamilyBoxIsolation(t *testing.T) {
	t.Parallel()
	m := fixtureKey(t)
	plain, aad := []byte("family-secret"), []byte("row-aad")
	sealer, err := m.FamilyBox(famA, PurposeLLM)
	if err != nil {
		t.Fatal(err)
	}
	blob, err := sealer.Seal(plain, aad)
	if err != nil {
		t.Fatal(err)
	}
	reopened, err := m.FamilyBox(famA, PurposeLLM)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := reopened.Open(blob, aad); err != nil || !bytes.Equal(got, plain) {
		t.Fatalf("same family/purpose/AAD round-trip: %q, %v", got, err)
	}
	if _, err := reopened.Open(blob, []byte("other-aad")); !errors.Is(err, ErrDecrypt) {
		t.Fatalf("wrong AAD must fail, got %v", err)
	}
	legacy, err := m.Box(PurposeLLM)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := legacy.Open(blob, aad); !errors.Is(err, ErrDecrypt) {
		t.Fatalf("legacy box must not open family blob, got %v", err)
	}
	for _, c := range []struct{ fam, purpose string }{{famB, string(PurposeLLM)}, {famA, string(PurposeEmbedding)}} {
		other, err := m.FamilyBox(c.fam, Purpose(c.purpose))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := other.Open(blob, aad); !errors.Is(err, ErrDecrypt) {
			t.Fatalf("%s/%s must not open %s/%s blob, got %v", c.fam, c.purpose, famA, PurposeLLM, err)
		}
	}
}

func TestFamilyBoxContextBoundaries(t *testing.T) {
	t.Parallel()
	m := fixtureKey(t)
	// Shifting bytes between family and purpose, or forging a legacy label that
	// spells out the scoped context, must never yield the same key.
	scoped, err := m.FamilyBox(famA, "onshelf/v1/x")
	if err != nil {
		t.Fatal(err)
	}
	blob, err := scoped.Seal([]byte("p"), nil)
	if err != nil {
		t.Fatal(err)
	}
	shifted, err := m.FamilyBox("0123456789abcdef0123456789abcde0", "f"+"onshelf/v1/x")
	if err != nil {
		t.Fatal(err)
	}
	forged, err := m.Box(Purpose("onshelf/v1/family-box\x00" + famA + "onshelf/v1/x"))
	if err != nil {
		t.Fatal(err)
	}
	for name, b := range map[string]*Box{"shifted": shifted, "forged legacy": forged} {
		if _, err := b.Open(blob, nil); !errors.Is(err, ErrDecrypt) {
			t.Fatalf("%s context must not open scoped blob, got %v", name, err)
		}
	}
}

func TestFamilyBoxRejections(t *testing.T) {
	t.Parallel()
	m := fixtureKey(t)
	cases := []struct {
		name, fam string
		purpose   Purpose
		want      string
	}{
		{"empty family", "", PurposeLLM, "family ID"},
		{"short family", famA[:31], PurposeLLM, "family ID"},
		{"long family", famA + "0", PurposeLLM, "family ID"},
		{"uppercase family", strings.ToUpper(famA), PurposeLLM, "family ID"},
		{"non-hex family", "g123456789abcdef0123456789abcdef", PurposeLLM, "family ID"},
		{"empty purpose", famA, "", "key purpose is required"},
	}
	for _, tc := range cases {
		if b, err := m.FamilyBox(tc.fam, tc.purpose); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("%s: want error containing %q, got %v, %v", tc.name, tc.want, b, err)
		}
	}
	var nilKey *MasterKey
	if _, err := nilKey.FamilyBox(famA, PurposeLLM); err == nil {
		t.Fatal("nil master key must fail")
	}
}

func TestKeyFormattingRedacted(t *testing.T) {
	t.Parallel()
	m := fixtureKey(t)
	b, err := m.FamilyBox(famA, PurposeLLM)
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range []any{m, b} {
		for _, verb := range []string{"%v", "%+v", "%#v", "%s"} {
			out := fmt.Sprintf(verb, v)
			if !strings.Contains(out, "redacted") || strings.Contains(out, "BBBB") || strings.Contains(out, "4242") {
				t.Fatalf("%s of %T must redact, got %q", verb, v, out)
			}
		}
	}
}
