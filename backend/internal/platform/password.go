package platform

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"fmt"
	"io"
	"runtime"

	"golang.org/x/crypto/argon2"

	"erp/internal/shared/api"
)

// Argon2id settings from the OWASP password storage guide.
const (
	argonMemory  = 19 * 1024 // KiB
	argonTime    = 2
	argonThreads = 1
)

var b64 = base64.RawStdEncoding

// hashing limits parallel hashes, so a flood of logins cannot exhaust memory or the connection pool.
var hashing = make(chan struct{}, max(2, runtime.NumCPU()/2))
var randomReader io.Reader = rand.Reader

func readRandom(dst []byte) error {
	_, err := io.ReadFull(randomReader, dst)
	return err
}

func acquireHashing(ctx context.Context) (release func(), err error) {
	select {
	case hashing <- struct{}{}:
		return func() { <-hashing }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func hashPassword(password string) (string, error) {
	salt := make([]byte, 16)
	if err := readRandom(salt); err != nil {
		return "", fmt.Errorf("generate password salt: %w", err)
	}
	key := argon2.IDKey([]byte(password), salt, argonTime, argonMemory, argonThreads, 32)
	return fmt.Sprintf("$argon2id$v=19$m=%d,t=%d,p=%d$%s$%s", argonMemory, argonTime, argonThreads,
		b64.EncodeToString(salt), b64.EncodeToString(key)), nil
}

func verifyPassword(password, hash string) bool {
	var memory, time uint32
	var threads uint8
	var rest string
	if _, err := fmt.Sscanf(hash, "$argon2id$v=19$m=%d,t=%d,p=%d$%s", &memory, &time, &threads, &rest); err != nil {
		return false
	}
	if len(rest) < 23 || rest[22] != '$' { // a 16-byte salt is 22 characters
		return false
	}
	salt, err1 := b64.DecodeString(rest[:22])
	want, err2 := b64.DecodeString(rest[23:])
	if err1 != nil || err2 != nil || len(want) == 0 {
		return false
	}
	got := argon2.IDKey([]byte(password), salt, time, memory, threads, uint32(len(want)))
	return subtle.ConstantTimeCompare(got, want) == 1
}

func checkPassword(f api.Fields, field, password string) {
	f.Check(len(password) >= 10 && len(password) <= 200, field, "must be 10 to 200 characters")
}

// dummyHash makes a login for an unknown user take as long as a real one.
var dummyHash = mustHashPassword("no such user")

func mustHashPassword(password string) string {
	hash, err := hashPassword(password)
	if err != nil {
		panic(err)
	}
	return hash
}
