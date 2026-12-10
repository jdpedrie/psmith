package crypto

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

func TestResolveSecret_PrefersTheEncryptedColumn(t *testing.T) {
	c := mustCipher(t)
	enc, err := c.Encrypt([]byte("from the encrypted column"))
	if err != nil {
		t.Fatalf("Encrypt: %v", err)
	}

	got, err := ResolveSecret(c, enc, []byte("legacy plaintext"))
	if err != nil || string(got) != "from the encrypted column" {
		t.Errorf("both set: got %q, %v", got, err)
	}

	got, err = ResolveSecret(c, nil, []byte("legacy plaintext"))
	if err != nil || string(got) != "legacy plaintext" {
		t.Errorf("plaintext only: got %q, %v", got, err)
	}

	got, err = ResolveSecret(c, nil, nil)
	if err != nil || got != nil {
		t.Errorf("neither set: got %q, %v", got, err)
	}
}

// An unreadable encrypted value is an error, never a silent fall back to the
// legacy plaintext beside it.
func TestResolveSecret_DecryptFailureDoesNotFallBack(t *testing.T) {
	c := mustCipher(t)
	got, err := ResolveSecret(c, []byte("short"), []byte("legacy plaintext"))
	if !errors.Is(err, ErrInvalidCiphertext) {
		t.Errorf("err = %v, want ErrInvalidCiphertext", err)
	}
	if got != nil {
		t.Errorf("got %q alongside the error", got)
	}

	other := mustCipher(t)
	enc, _ := other.Encrypt([]byte("sealed under another key"))
	if got, err := ResolveSecret(c, enc, []byte("legacy plaintext")); err == nil || got != nil {
		t.Errorf("wrong key: got %q, %v", got, err)
	}
}

// The bytes must not come out under any verb, including the ones that print
// a byte slice numerically: %#v and %d render "abc" as 0x61 0x62 0x63 and
// 97 98 99, which is the secret in another spelling.
func TestSecret_NoVerbPrintsTheBytes(t *testing.T) {
	type cfg struct{ APIKey Secret }
	secret := Secret("abc")
	for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%q", "%x", "%X", "%d", "%b", "%o", "%c", "%U"} {
		for name, value := range map[string]any{"bare": secret, "in a struct": cfg{secret}} {
			got := fmt.Sprintf(verb, value)
			if !strings.Contains(got, "[REDACTED]") {
				t.Errorf("%s %s: %q does not show the placeholder", verb, name, got)
			}
			rest := strings.ReplaceAll(got, "[REDACTED]", "")
			for _, leak := range []string{"abc", "61", "97", "0x", "1100001"} {
				if strings.Contains(rest, leak) {
					t.Errorf("%s %s: %q contains %q", verb, name, got, leak)
				}
			}
		}
	}
}

func TestAESGCM_EmptyPlaintextIsNotNil(t *testing.T) {
	c := mustCipher(t)
	enc, err := c.Encrypt([]byte{})
	if err != nil || enc == nil {
		t.Fatalf("Encrypt(empty) = %v, %v; want a ciphertext, since empty is not NULL", enc, err)
	}
	dec, err := c.Decrypt(enc)
	if err != nil || len(dec) != 0 {
		t.Errorf("Decrypt = %q, %v", dec, err)
	}
}
