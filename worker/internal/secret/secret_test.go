package secret

import "testing"

// Produced by src/lib/crypto.ts encrypt() with this throwaway key, so a change
// on either side that breaks compatibility fails here.
const (
	fixtureKey      = "EfTBNvkfXLBO1WTMkIADZTLJ7ukvxnwnhEpQ1x6hIHg="
	fixtureEnvelope = "v1./q1vxbl85GMcVFse.xppU5ckkIfY8qg603Rep8A==.p3lE5MPXq/JwnsvVaoCTfSDs1yV2"
)

func TestDecryptsWhatTheWebAppEncrypted(t *testing.T) {
	key, err := ParseKey(fixtureKey)
	if err != nil {
		t.Fatal(err)
	}
	got, err := key.Decrypt(fixtureEnvelope)
	if err != nil {
		t.Fatal(err)
	}
	if got != "sk-test-ünïcode-123" {
		t.Fatalf("got %q", got)
	}
}

func TestRejectsTamperingAndWrongKeys(t *testing.T) {
	key, _ := ParseKey(fixtureKey)
	tampered := fixtureEnvelope[:len(fixtureEnvelope)-2] + "AA"
	if _, err := key.Decrypt(tampered); err == nil {
		t.Fatal("tampered ciphertext decrypted")
	}
	if _, err := key.Decrypt("v2.a.b.c"); err == nil {
		t.Fatal("unknown version accepted")
	}
	other, _ := ParseKey("AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=")
	if _, err := other.Decrypt(fixtureEnvelope); err == nil {
		t.Fatal("wrong key decrypted")
	}
	if _, err := ParseKey("c2hvcnQ="); err == nil {
		t.Fatal("short key accepted")
	}
}
