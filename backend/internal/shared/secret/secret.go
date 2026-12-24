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
	"fmt"
	"os"
	"strconv"
	"strings"
)

// A key and its version, the first byte of every sealed value and fingerprint made with it.
// Replacing the key: docs/KEY-ROTATION.md.
type key struct {
	version byte
	sealer  cipher.AEAD
	mac     []byte
}

var (
	current *key
	keys    map[byte]*key // current and older keys, by version
)

// Version is the version of the current key, 0 before SetKeys.
func Version() byte {
	if current == nil {
		return 0
	}
	return current.version
}

// SetKey loads one key as version 1, 32 random bytes in base64.
func SetKey(encoded string) error { return SetKeys(encoded, 1, "") }

// SetKeys loads the current key and its version, and older keys that may still be read,
// as "1:base64,2:base64". Call it once, before anything else here.
func SetKeys(encoded string, version int, older string) error {
	cur, err := newKey(encoded, version)
	if err != nil {
		return err
	}
	all := map[byte]*key{cur.version: cur}
	for item := range strings.SplitSeq(older, ",") {
		if item = strings.TrimSpace(item); item == "" {
			continue
		}
		v, enc, ok := strings.Cut(item, ":")
		n, err := strconv.Atoi(v)
		if !ok || err != nil {
			return errors.New("older keys must look like 1:base64,2:base64")
		}
		k, err := newKey(enc, n)
		if err != nil {
			return fmt.Errorf("older key %d: %w", n, err)
		}
		if _, dup := all[k.version]; dup {
			return fmt.Errorf("key version %d is given twice", n)
		}
		all[k.version] = k
	}
	current, keys = cur, all
	return nil
}

// FromEnv loads DATA_KEY, DATA_KEY_VERSION (default 1) and DATA_OLD_KEYS.
func FromEnv() error {
	version := 1
	if v := os.Getenv("DATA_KEY_VERSION"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil {
			return errors.New("DATA_KEY_VERSION must be a number from 1 to 255")
		}
		version = n
	}
	if err := SetKeys(os.Getenv("DATA_KEY"), version, os.Getenv("DATA_OLD_KEYS")); err != nil {
		return fmt.Errorf("DATA_KEY: %w", err)
	}
	return nil
}

func newKey(encoded string, version int) (*key, error) {
	if version < 1 || version > 255 {
		return nil, errors.New("the key version must be from 1 to 255")
	}
	raw, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil || len(raw) != 32 {
		return nil, errors.New("the data key must be 32 bytes in base64; make one with: openssl rand -base64 32")
	}
	block, err := aes.NewCipher(raw)
	if err != nil {
		return nil, err
	}
	sealer, err := cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		return nil, err
	}
	return &key{version: byte(version), sealer: sealer, mac: mac(raw, []byte("fingerprint"))}, nil
}

func mac(key, data []byte) []byte {
	h := hmac.New(sha256.New, key)
	h.Write(data)
	return h.Sum(nil)
}

var errNoKey = errors.New("secret: no data key loaded")

// ErrUnknownKey means that a value was made with a key that is no longer loaded.
var ErrUnknownKey = errors.New("secret: the key of this value is not loaded")

// Seal encrypts plain. Open needs the same place, so a value copied to another row is refused.
func Seal(plain []byte, place string) ([]byte, error) {
	if current == nil {
		return nil, errNoKey
	}
	return current.sealer.Seal([]byte{current.version}, nil, plain, []byte(place)), nil
}

func Open(sealed []byte, place string) ([]byte, error) {
	if current == nil {
		return nil, errNoKey
	}
	if len(sealed) == 0 {
		return nil, errors.New("secret: empty value")
	}
	k := keys[sealed[0]]
	if k == nil {
		return nil, fmt.Errorf("%w: version %d", ErrUnknownKey, sealed[0])
	}
	return k.sealer.Open(nil, nil, sealed[1:], []byte(place))
}

// Reseal encrypts sealed again with the current key. It reports false, and returns sealed
// unchanged, when the value already uses the current key.
func Reseal(sealed []byte, place string) ([]byte, bool, error) {
	if current == nil {
		return nil, false, errNoKey
	}
	if len(sealed) > 0 && sealed[0] == current.version {
		return sealed, false, nil
	}
	plain, err := Open(sealed, place)
	if err != nil {
		return nil, false, err
	}
	out, err := Seal(plain, place)
	return out, err == nil, err
}

// Fingerprint is a hash that cannot be guessed back without the key, unlike a plain hash of
// a small value such as a salary. It is made with the current key and does not say which
// key that was, so equal values give equal hashes for a unique constraint. Replacing the
// key makes them anew: list the column as the Hash of its value in db.Encrypted.
func Fingerprint(data []byte) ([]byte, error) {
	if current == nil {
		return nil, errNoKey
	}
	return mac(current.mac, data), nil
}

// FingerprintWith is Fingerprint made with the key of the given version.
func FingerprintWith(version byte, data []byte) ([]byte, error) {
	if current == nil {
		return nil, errNoKey
	}
	k := keys[version]
	if k == nil {
		return nil, fmt.Errorf("%w: version %d", ErrUnknownKey, version)
	}
	return mac(k.mac, data), nil
}

// TaggedFingerprint is a Fingerprint that starts with the key version, for a hash that cannot
// be made again because the data is not kept, such as that of a request.
func TaggedFingerprint(data []byte) ([]byte, error) {
	sum, err := Fingerprint(data)
	if err != nil {
		return nil, err
	}
	return append([]byte{current.version}, sum...), nil
}

// SameFingerprint reports whether saved is the TaggedFingerprint of data, made with any
// loaded key. A hash of sha256.Size bytes, without a tag, was made with key 1.
func SameFingerprint(data, saved []byte) (bool, error) {
	if current == nil {
		return false, errNoKey
	}
	version, sum := FingerprintVersion(saved), saved
	if len(saved) == sha256.Size+1 {
		sum = saved[1:]
	}
	k := keys[version]
	if k == nil {
		return false, fmt.Errorf("%w: version %d", ErrUnknownKey, version)
	}
	return hmac.Equal(mac(k.mac, data), sum), nil
}

// FingerprintVersion returns the version of the key a TaggedFingerprint was made with.
func FingerprintVersion(saved []byte) byte {
	if len(saved) == sha256.Size+1 {
		return saved[0]
	}
	return 1
}

// Text is a string that is encrypted in the database. Use it for a bytea column in a record
// of a crud.Store, or *Text when the column may be NULL. Such a column cannot be searched,
// filtered, sorted or unique. The store seals each value for its table, column, tenant and
// record id, so a value copied to any other place is refused. Text does not know its place,
// so every other way to write or read it fails; use Seal and Open there.
// List every encrypted column in db.Encrypted, so that it can be re-encrypted.
type Text string

var errNoPlace = errors.New("secret: a Text can only be stored and read by a crud.Store")

func (Text) Value() (driver.Value, error) { return nil, errNoPlace }

func (*Text) Scan(any) error { return errNoPlace }
