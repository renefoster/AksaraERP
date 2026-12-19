package platform

import (
	"errors"
	"testing"
	"time"
)

type failingReader struct{}

func (failingReader) Read([]byte) (int, error) {
	return 0, errors.New("entropy unavailable")
}

func TestRandomFailureIsReturned(t *testing.T) {
	old := randomReader
	randomReader = failingReader{}
	t.Cleanup(func() { randomReader = old })

	if _, err := hashPassword("password"); err == nil {
		t.Fatal("password hashing ignored random source failure")
	}
	if _, _, err := newToken("account"); err == nil {
		t.Fatal("token generation ignored random source failure")
	}
	if err := readRandom(make([]byte, 32)); err == nil {
		t.Fatal("random reader ignored failure")
	}
}

// The test values of RFC 6238, appendix B, for SHA-1. Our codes are their last six digits.
func TestCodesFollowTheStandard(t *testing.T) {
	key := []byte("12345678901234567890")
	for at, want := range map[int64]string{
		59: "287082", 1111111109: "081804", 1111111111: "050471",
		1234567890: "005924", 2000000000: "279037", 20000000000: "353130",
	} {
		if got := codeAt(key, at/codeSeconds); got != want {
			t.Errorf("at %d: want %s, got %s", at, want, got)
		}
	}
}

func TestCodeWorksOnceAndNearItsTime(t *testing.T) {
	key, now := []byte("12345678901234567890"), time.Unix(1111111111, 0)
	step := now.Unix() / codeSeconds
	for offset, want := range map[int64]bool{-2: false, -1: true, 0: true, 1: true, 2: false} {
		got, ok := matchCode(key, codeAt(key, step+offset), now, 0)
		if ok != want || ok && got != step+offset {
			t.Errorf("offset %d: got %v, %v", offset, got, ok)
		}
	}
	if _, ok := matchCode(key, codeAt(key, step), now, step); ok {
		t.Error("the same code worked twice")
	}
	if _, ok := matchCode(key, "", now, 0); ok {
		t.Error("an empty code worked")
	}
}
