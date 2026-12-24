// Package secret encrypts private values before they reach the database.
package secret

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql/driver"
	"encoding/base64"
	"errors"
)

// version is the first byte of every sealed value and names the key it was made with.
// shortcut: one key, add a second version and re-encrypt when the key must be replaced.
const version = 1

var (
	sealer cipher.AEAD
	macKey []byte
)

// SetKey loads the key, 32 random bytes in base64. Call it once, before anything else here.
func SetKey(encoded string) error {
	key, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil || len(key) != 32 {
		return errors.New("the data key must be 32 bytes in base64; make one with: openssl rand -base64 32")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return err
	}
	if sealer, err = cipher.NewGCMWithRandomNonce(block); err != nil {
		return err
	}
	macKey = mac(key, []byte("fingerprint"))
	return nil
}

func mac(key, data []byte) []byte {
	h := hmac.New(sha256.New, key)
	h.Write(data)
	return h.Sum(nil)
}

var errNoKey = errors.New("secret: no data key loaded")

// Seal encrypts plain. Open needs the same place, so a value copied to another row is refused.
func Seal(plain []byte, place string) ([]byte, error) {
	if sealer == nil {
		return nil, errNoKey
	}
	return sealer.Seal([]byte{version}, nil, plain, []byte(place)), nil
}

func Open(sealed []byte, place string) ([]byte, error) {
	if sealer == nil {
		return nil, errNoKey
	}
	if len(sealed) == 0 || sealed[0] != version {
		return nil, errors.New("secret: unknown key version")
	}
	return sealer.Open(nil, nil, sealed[1:], []byte(place))
}

// Fingerprint is a hash that cannot be guessed back without the key, unlike a plain hash of
// a small value such as a salary.
func Fingerprint(data []byte) ([]byte, error) {
	if macKey == nil {
		return nil, errNoKey
	}
	return mac(macKey, data), nil
}

// Text is a string that is encrypted in the database. Use it for a bytea column in a record
// of a crud.Store, or *Text when the column may be NULL. Such a column cannot be searched,
// filtered, sorted or unique. The store seals each value for its table, column, tenant and
// record id, so a value copied to any other place is refused. Text does not know its place,
// so every other way to write or read it fails; use Seal and Open there.
type Text string

var errNoPlace = errors.New("secret: a Text can only be stored and read by a crud.Store")

func (Text) Value() (driver.Value, error) { return nil, errNoPlace }

func (*Text) Scan(any) error { return errNoPlace }
