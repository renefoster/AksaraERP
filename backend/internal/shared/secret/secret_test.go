package secret

import (
	"bytes"
	"encoding/base64"
	"testing"
)

func TestSeal(t *testing.T) {
	if _, err := Seal([]byte("x"), ""); err == nil {
		t.Fatal("sealed without a key")
	}
	for _, bad := range []string{"", "not base64!", base64.StdEncoding.EncodeToString(make([]byte, 16))} {
		if SetKey(bad) == nil {
			t.Fatalf("accepted the key %q", bad)
		}
	}
	if err := SetKey(base64.StdEncoding.EncodeToString(make([]byte, 32))); err != nil {
		t.Fatal(err)
	}
	plain := []byte("3171234567890001")
	a, _ := Seal(plain, "row 1")
	b, _ := Seal(plain, "row 1")
	if bytes.Contains(a, plain) || bytes.Equal(a, b) {
		t.Fatal("the sealed value gives the text away")
	}
	if got, err := Open(a, "row 1"); err != nil || !bytes.Equal(got, plain) {
		t.Fatalf("got %q, %v", got, err)
	}
	if _, err := Open(a, "row 2"); err == nil {
		t.Fatal("opened in another place")
	}
	a[len(a)-1] ^= 1
	if _, err := Open(a, "row 1"); err == nil {
		t.Fatal("opened a changed value")
	}
	b[0] = 9
	if _, err := Open(b, "row 1"); err == nil {
		t.Fatal("opened an unknown version")
	}
	text := Text("private")
	if v, err := text.Value(); v != nil || err == nil {
		t.Fatalf("a Text without a place was written: %v", v)
	}
	if unbound, _ := Seal(plain, ""); text.Scan(unbound) == nil || text != "private" {
		t.Fatal("a Text without a place was read")
	}
}
