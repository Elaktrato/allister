package autobackup

import (
	"bytes"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"testing"
)

func encrypt(t *testing.T, plain []byte, pw string) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := Encrypt(&buf, bytes.NewReader(plain), pw); err != nil {
		t.Fatalf("Encrypt: %v", err)
	}
	return buf.Bytes()
}

// chunkOffsets returns the start offset of each chunk and the end of data.
func chunkOffsets(t *testing.T, enc []byte) []int {
	t.Helper()
	const hdr = 13 + 1 + 4 + 16 + 4
	var offs []int
	pos := hdr
	for pos < len(enc) {
		offs = append(offs, pos)
		pos += 4 + int(binary.BigEndian.Uint32(enc[pos:]))
	}
	offs = append(offs, pos)
	return offs
}

func TestEncryptRoundTrip(t *testing.T) {
	for _, n := range []int{0, 1, 65536, 200 * 1024} {
		plain := make([]byte, n)
		_, _ = rand.Read(plain)
		enc := encrypt(t, plain, "pw")
		if !IsEncrypted(enc) {
			t.Fatalf("n=%d: IsEncrypted false", n)
		}
		var out bytes.Buffer
		if err := Decrypt(&out, bytes.NewReader(enc), "pw"); err != nil {
			t.Fatalf("n=%d: Decrypt: %v", n, err)
		}
		if !bytes.Equal(out.Bytes(), plain) {
			t.Fatalf("n=%d: round trip mismatch", n)
		}
	}
}

func TestDecryptWrongPasswordAndTruncation(t *testing.T) {
	plain := make([]byte, 200*1024)
	_, _ = rand.Read(plain)
	enc := encrypt(t, plain, "right")
	offs := chunkOffsets(t, enc)
	if len(offs) < 5 {
		t.Fatalf("expected several chunks, got %d", len(offs)-1)
	}

	dec := func(b []byte, pw string) (int, error) {
		var out bytes.Buffer
		err := Decrypt(&out, bytes.NewReader(b), pw)
		return out.Len(), err
	}

	if _, err := dec(enc, "wrong"); !errors.Is(err, ErrWrongPassword) {
		t.Errorf("wrong password: %v", err)
	}
	// drop last chunk
	if _, err := dec(enc[:offs[len(offs)-2]], "right"); !errors.Is(err, ErrDamaged) {
		t.Errorf("dropped last chunk: %v", err)
	}
	// swap chunks 1 and 2 (equal length)
	sw := append([]byte(nil), enc...)
	c1 := enc[offs[1]:offs[2]]
	c2 := enc[offs[2]:offs[3]]
	copy(sw[offs[1]:], c2)
	copy(sw[offs[1]+len(c2):], c1)
	if _, err := dec(sw, "right"); !errors.Is(err, ErrDamaged) {
		t.Errorf("swapped chunks: %v", err)
	}
	// flipped byte in a later chunk
	fl := append([]byte(nil), enc...)
	fl[offs[2]+10] ^= 1
	if _, err := dec(fl, "right"); !errors.Is(err, ErrDamaged) {
		t.Errorf("flipped byte: %v", err)
	}
	// trailing data
	if _, err := dec(append(append([]byte(nil), enc...), 0), "right"); !errors.Is(err, ErrDamaged) {
		t.Errorf("trailing data: %v", err)
	}
	// plaintext of an unauthenticated chunk is never written
	n, err := dec(fl, "right")
	if err == nil || n > 2*65536 {
		t.Errorf("wrote %d bytes before failing on chunk 2 (err %v)", n, err)
	}
	// bad header values
	bad := append([]byte(nil), enc...)
	binary.BigEndian.PutUint32(bad[14:], 50)
	if _, err := dec(bad, "right"); !errors.Is(err, ErrDamaged) {
		t.Errorf("low iteration count: %v", err)
	}
	huge := append([]byte(nil), enc...)
	binary.BigEndian.PutUint32(huge[offs[1]:], 65536+17)
	if _, err := dec(huge, "right"); !errors.Is(err, ErrDamaged) {
		t.Errorf("oversized chunk: %v", err)
	}
	if _, err := dec([]byte("not encrypted"), "right"); !errors.Is(err, ErrDamaged) {
		t.Errorf("no header: %v", err)
	}
	if IsEncrypted([]byte("PK\x03\x04")) {
		t.Error("zip detected as encrypted")
	}
}

func TestEncryptedOutputHasNoPlaintext(t *testing.T) {
	marker := bytes.Repeat([]byte("SECRET-MARKER-"), 1000)
	enc := encrypt(t, marker, "pw")
	if bytes.Contains(enc, []byte("SECRET-MARKER")) {
		t.Fatal("plaintext visible in output")
	}
	if bytes.Equal(enc, encrypt(t, marker, "pw")) {
		t.Fatal("two encryptions identical (salt/nonce not random)")
	}
}
