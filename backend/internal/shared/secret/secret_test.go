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

func TestKeyRotation(t *testing.T) {
	one := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{1}, 32))
	two := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{2}, 32))
	for _, bad := range []struct {
		version int
		older   string
	}{{0, ""}, {256, ""}, {2, "1"}, {2, "x:" + one}, {2, "2:" + one}, {2, "1:short"}} {
		if SetKeys(two, bad.version, bad.older) == nil {
			t.Fatalf("accepted version %d with older keys %q", bad.version, bad.older)
		}
	}
	if err := SetKey(one); err != nil {
		t.Fatal(err)
	}
	old, _ := Seal([]byte("totp secret"), "row 1")
	sum, _ := TaggedFingerprint([]byte("POST /x"))
	legacy := sum[1:] // as saved before fingerprints had a version

	if err := SetKeys(two, 2, " 1:"+one+" "); err != nil {
		t.Fatal(err)
	}
	if Version() != 2 {
		t.Fatalf("version %d", Version())
	}
	if got, err := Open(old, "row 1"); err != nil || string(got) != "totp secret" {
		t.Fatalf("cannot read a value of the older key: %q, %v", got, err)
	}
	fresh, changed, err := Reseal(old, "row 1")
	if err != nil || !changed || fresh[0] != 2 {
		t.Fatalf("reseal: %v %v %v", fresh, changed, err)
	}
	if again, changed, _ := Reseal(fresh, "row 1"); changed || !bytes.Equal(again, fresh) {
		t.Fatal("resealed a value that already uses the current key")
	}
	if _, _, err := Reseal(old, "row 2"); err == nil {
		t.Fatal("resealed a value in another place")
	}
	for _, saved := range [][]byte{sum, legacy} {
		if same, err := SameFingerprint([]byte("POST /x"), saved); err != nil || !same {
			t.Fatalf("an older fingerprint no longer matches: %v", err)
		}
		if same, _ := SameFingerprint([]byte("POST /y"), saved); same {
			t.Fatal("matched another request")
		}
	}
	now, _ := TaggedFingerprint([]byte("POST /x"))
	if FingerprintVersion(now) != 2 || FingerprintVersion(legacy) != 1 {
		t.Fatal("wrong fingerprint versions")
	}
	plainNow, _ := Fingerprint([]byte("POST /x"))
	plainOld, _ := FingerprintWith(1, []byte("POST /x"))
	if !bytes.Equal(plainNow, now[1:]) || !bytes.Equal(plainOld, legacy) || len(plainNow) != 32 {
		t.Fatal("an untagged fingerprint differs from the tagged one")
	}

	if err := SetKeys(two, 2, ""); err != nil { // the older key removed
		t.Fatal(err)
	}
	if _, err := Open(old, "row 1"); err == nil {
		t.Fatal("opened a value without its key")
	}
	if got, err := Open(fresh, "row 1"); err != nil || string(got) != "totp secret" {
		t.Fatalf("lost a re-encrypted value: %v", err)
	}
	if _, err := SameFingerprint([]byte("POST /x"), legacy); err == nil {
		t.Fatal("compared a fingerprint without its key")
	}
}
