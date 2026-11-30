// Package autobackup: crypt.go encrypts the copies uploaded to remote targets.
//
// File layout (all integers big-endian), so a copy can be decrypted without
// Allister:
//
//	magic      13 bytes  "ALLISTER-ENC\x00"
//	version     1 byte   1
//	iterations  4 bytes  uint32, PBKDF2 iteration count (600000 when written;
//	                     readers accept 100000..10000000)
//	salt       16 bytes  random
//	nonce pfx   4 bytes  random
//	chunks...            until end of file, at least one
//
// Key: PBKDF2-HMAC-SHA256(password as UTF-8, salt, iterations) -> 32 bytes,
// used with AES-256-GCM (12-byte nonce, 16-byte tag).
//
// Each chunk is: uint32 length of the ciphertext, then the ciphertext (GCM
// output including the tag) of up to 65536 plaintext bytes. Only the last
// chunk may hold fewer than 65536 plaintext bytes; an empty input still
// produces one final, empty chunk (a 16-byte ciphertext).
//
//	nonce           = nonce prefix (4 bytes) || uint64 chunk index (0-based)
//	additional data = uint64 chunk index || one byte final flag
//	                  (1 on the last chunk, otherwise 0)
//
// Binding the index and the final flag detects reordered, dropped, duplicated
// and appended chunks. The result is the original backup zip once decrypted.
package autobackup

import (
	"bufio"
	"crypto/aes"
	"crypto/cipher"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
)

const (
	encMagic       = "ALLISTER-ENC\x00"
	encVersion     = 1
	encIterations  = 600000
	encMinIter     = 100000
	encMaxIter     = 10000000
	encSaltLen     = 16
	encNoncePfxLen = 4
	encChunkSize   = 65536
	encTagLen      = 16
	encHeaderLen   = len(encMagic) + 1 + 4 + encSaltLen + encNoncePfxLen
)

var (
	// ErrWrongPassword means the first chunk did not authenticate.
	ErrWrongPassword = errors.New("wrong password")
	// ErrDamaged means the data is not a valid, complete encrypted backup.
	ErrDamaged = errors.New("encrypted backup is damaged or incomplete")
)

// IsEncrypted reports whether head (the first bytes of a file) starts with the
// encrypted-backup magic and a supported version.
func IsEncrypted(head []byte) bool {
	return len(head) > len(encMagic) &&
		string(head[:len(encMagic)]) == encMagic && head[len(encMagic)] == encVersion
}

func newGCM(password string, salt []byte, iter int) (cipher.AEAD, error) {
	key, err := pbkdf2.Key(sha256.New, password, salt, iter, 32)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

func chunkNonce(pfx []byte, idx uint64) []byte {
	n := make([]byte, 12)
	copy(n, pfx)
	binary.BigEndian.PutUint64(n[4:], idx)
	return n
}

func chunkAD(idx uint64, final bool) []byte {
	ad := make([]byte, 9)
	binary.BigEndian.PutUint64(ad, idx)
	if final {
		ad[8] = 1
	}
	return ad
}

// Encrypt reads src to the end and writes the encrypted form to dst.
func Encrypt(dst io.Writer, src io.Reader, password string) error {
	hdr := make([]byte, 0, encHeaderLen)
	hdr = append(hdr, encMagic...)
	hdr = append(hdr, encVersion)
	hdr = binary.BigEndian.AppendUint32(hdr, encIterations)
	random := make([]byte, encSaltLen+encNoncePfxLen)
	if _, err := rand.Read(random); err != nil {
		return err
	}
	hdr = append(hdr, random...)
	salt, pfx := random[:encSaltLen], random[encSaltLen:]
	gcm, err := newGCM(password, salt, encIterations)
	if err != nil {
		return err
	}
	if _, err := dst.Write(hdr); err != nil {
		return err
	}

	cur, next := make([]byte, encChunkSize), make([]byte, encChunkSize)
	curN, err := io.ReadFull(src, cur)
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		return err
	}
	for idx := uint64(0); ; idx++ {
		final := curN < encChunkSize
		nextN := 0
		if !final {
			nextN, err = io.ReadFull(src, next)
			if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
				return err
			}
			final = nextN == 0
		}
		ct := gcm.Seal(nil, chunkNonce(pfx, idx), cur[:curN], chunkAD(idx, final))
		out := binary.BigEndian.AppendUint32(make([]byte, 0, 4+len(ct)), uint32(len(ct))) //nolint:gosec // len <= 65536+16
		if _, err := dst.Write(append(out, ct...)); err != nil {
			return err
		}
		if final {
			return nil
		}
		cur, next, curN = next, cur, nextN
	}
}

// Decrypt reverses Encrypt. Plaintext of a chunk is written only after that
// chunk authenticated.
func Decrypt(dst io.Writer, src io.Reader, password string) error {
	br := bufio.NewReader(src)
	hdr := make([]byte, encHeaderLen)
	if _, err := io.ReadFull(br, hdr); err != nil || !IsEncrypted(hdr) {
		return fmt.Errorf("%w: missing header", ErrDamaged)
	}
	off := len(encMagic) + 1
	iter := binary.BigEndian.Uint32(hdr[off:])
	if iter < encMinIter || iter > encMaxIter {
		return fmt.Errorf("%w: unsupported iteration count", ErrDamaged)
	}
	off += 4
	salt := hdr[off : off+encSaltLen]
	pfx := hdr[off+encSaltLen:]
	gcm, err := newGCM(password, salt, int(iter))
	if err != nil {
		return err
	}

	lenBuf := make([]byte, 4)
	for idx := uint64(0); ; idx++ {
		if _, err := io.ReadFull(br, lenBuf); err != nil {
			return fmt.Errorf("%w: final chunk missing", ErrDamaged)
		}
		n := binary.BigEndian.Uint32(lenBuf)
		if n < encTagLen || n > encChunkSize+encTagLen {
			return fmt.Errorf("%w: bad chunk length", ErrDamaged)
		}
		ct := make([]byte, n)
		if _, err := io.ReadFull(br, ct); err != nil {
			return fmt.Errorf("%w: truncated chunk", ErrDamaged)
		}
		_, peekErr := br.Peek(1)
		final := peekErr != nil
		nonce := chunkNonce(pfx, idx)
		plain, err := gcm.Open(nil, nonce, ct, chunkAD(idx, final))
		if err != nil {
			// A chunk that is genuine but not where it claims to be
			// (truncated, trailing data) is damage, not a wrong password.
			if _, err2 := gcm.Open(nil, nonce, ct, chunkAD(idx, !final)); err2 == nil || idx > 0 {
				return fmt.Errorf("%w: chunk %d", ErrDamaged, idx)
			}
			return ErrWrongPassword
		}
		if _, err := dst.Write(plain); err != nil {
			return err
		}
		if final {
			return nil
		}
	}
}
