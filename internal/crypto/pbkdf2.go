package crypto

import (
	"crypto/hmac"
	"crypto/sha512"
	"encoding/binary"
	"math"
)

// maxPBKDF2SHA512Blocks is RFC 8018 §5.2's (2^32 - 1) derived-block upper bound.
const maxPBKDF2SHA512Blocks = int64(1<<32 - 1)

// PBKDF2SHA512 derives a key of keyLen bytes from password and salt using
// RFC 8018 PBKDF2 with HMAC-SHA512 and iter iterations over stdlib crypto/hmac
// and crypto/sha512.
//
// Unlike stdlib crypto/pbkdf2.Key (and frozen x/crypto/pbkdf2.Key, which wraps
// it via string(password)), this operates directly on mutable []byte so BIP-39
// mnemonics do not create immutable string copies that survive KeyStore.Zeroize.
// Returns nil when iter <= 0, keyLen <= 0, or keyLen exceeds RFC 8018 / int limits.
func PBKDF2SHA512(password, salt []byte, iter, keyLen int) []byte {
	if iter <= 0 || keyLen <= 0 {
		return nil
	}
	const hashLen = sha512.Size
	numBlocks := int64(keyLen-1)/hashLen + 1
	if numBlocks > maxPBKDF2SHA512Blocks || numBlocks > int64(math.MaxInt/hashLen) {
		return nil
	}

	prf := hmac.New(sha512.New, password)
	dk := make([]byte, 0, int(numBlocks)*hashLen)
	var blockIdx [4]byte
	var u [hashLen]byte
	var t [hashLen]byte
	defer clear(u[:])
	defer clear(t[:])

	for block := int64(1); block <= numBlocks; block++ {
		prf.Reset()
		_, _ = prf.Write(salt)
		binary.BigEndian.PutUint32(blockIdx[:], uint32(block))
		_, _ = prf.Write(blockIdx[:])
		prf.Sum(u[:0])
		t = u

		for n := 2; n <= iter; n++ {
			prf.Reset()
			_, _ = prf.Write(u[:])
			prf.Sum(u[:0])
			for i := 0; i < hashLen; i++ {
				t[i] ^= u[i]
			}
		}
		dk = append(dk, t[:]...)
	}
	return dk[:keyLen]
}
