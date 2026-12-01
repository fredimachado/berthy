package backupcrypt

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"testing"
	"testing/iotest"
)

const sealedChunk = ChunkSize + Overhead

var (
	testKey     = Key{ID: "0011223344556677", Secret: [32]byte{1, 2, 3, 4, 5, 6, 7, 8, 9}}
	testBinding = Binding{
		Project:     "demo",
		Environment: "prod",
		Backup:      "uploads",
		ObjectKey:   "demo/prod/files/uploads/uploads/20261116T100100Z-1.tar.gz.enc",
	}
)

func pattern(n int) []byte {
	b := make([]byte, n)
	for i := range b {
		b[i] = byte(i*7 + 3)
	}
	return b
}

func seal(t *testing.T, k Key, b Binding, plaintext []byte) []byte {
	t.Helper()
	var ct bytes.Buffer
	w, err := NewWriter(&ct, k, b)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write(plaintext); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return ct.Bytes()
}

// readAll reads like io.ReadAll but fails on a read that returns no data and no error, which would make a caller
// loop forever. The reads are counted, not timed.
func readAll(t *testing.T, r io.Reader) ([]byte, error) {
	t.Helper()
	var got []byte
	buf := make([]byte, 4096)
	for i := 0; i < 1_000_000; i++ {
		n, err := r.Read(buf)
		if n == 0 && err == nil {
			t.Fatalf("read %d: no data and no error", i)
		}
		got = append(got, buf[:n]...)
		if err == io.EOF {
			return got, nil
		}
		if err != nil {
			return got, err
		}
	}
	t.Fatalf("no end after 1000000 reads, got %d bytes", len(got))
	return nil, nil
}

func chunksOf(n int) int {
	return max(1, (n+ChunkSize-1)/ChunkSize)
}

func TestASealedStreamRoundTripsAtEveryChunkBoundary(t *testing.T) {
	id, _ := hex.DecodeString(testKey.ID)
	for _, n := range []int{0, 1, ChunkSize - 1, ChunkSize, ChunkSize + 1, 3 * ChunkSize} {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			pt := pattern(n)
			ct := seal(t, testKey, testBinding, pt)
			if !bytes.HasPrefix(ct, append([]byte(Magic), id...)) {
				t.Fatalf("header starts %x, want %q and the raw ID %x", ct[:min(16, len(ct))], Magic, id)
			}
			chunks := chunksOf(n)
			if want := HeaderLen + n + Overhead*chunks; len(ct) != want {
				t.Fatalf("ciphertext is %d bytes, want %d", len(ct), want)
			}
			// Each non-last chunk is a whole sealed chunk at its offset: it opens alone, with the plaintext at its place.
			for i := 0; i < chunks-1; i++ {
				off := HeaderLen + i*sealedChunk
				prefix := append(append([]byte{}, ct[:off+sealedChunk]...), ct[len(ct)-Overhead:]...)
				got, _ := readAll(t, NewReader(bytes.NewReader(prefix), testKey, testBinding))
				if !bytes.Equal(got, pt[:(i+1)*ChunkSize]) {
					t.Fatalf("chunk %d at %d: released %d bytes, want %d", i, off, len(got), (i+1)*ChunkSize)
				}
			}
			got, err := readAll(t, NewReader(bytes.NewReader(ct), testKey, testBinding))
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(got, pt) {
				t.Fatalf("decrypted %d bytes, which differ from the %d bytes sealed", len(got), n)
			}
		})
	}
}

func TestNoPlaintextMarkerSurvivesSealing(t *testing.T) {
	marker := []byte("berthy-plaintext-marker-0123456789abcdefghijklmnopqrstuvwxyzABCD")
	if len(marker) != 64 {
		t.Fatalf("marker is %d bytes", len(marker))
	}
	pt := bytes.Repeat(marker, 3*ChunkSize/len(marker))
	ct := seal(t, testKey, testBinding, pt)
	if bytes.Contains(ct, marker[:32]) {
		t.Fatal("the ciphertext contains the plaintext marker")
	}
}

func TestNewWriterWritesNothingAndRefusesABadKeyID(t *testing.T) {
	var out bytes.Buffer
	if _, err := NewWriter(&out, testKey, testBinding); err != nil {
		t.Fatal(err)
	}
	if out.Len() != 0 {
		t.Fatalf("NewWriter wrote %d bytes", out.Len())
	}
	for _, id := range []string{"", "001122334455667", "00112233445566778", "0011223344556G77", "00112233445566AA"} {
		if _, err := NewWriter(&out, Key{ID: id}, testBinding); err == nil {
			t.Errorf("NewWriter accepted key ID %q", id)
		}
	}
}

func TestACutStreamFailsAtEveryBoundaryAndInsideAChunk(t *testing.T) {
	pt := pattern(3 * ChunkSize)
	ct := seal(t, testKey, testBinding, pt)
	cuts := []struct {
		at    int
		short bool // fewer bytes than a header or a tag: the error also matches io.ErrUnexpectedEOF
	}{
		{0, true},
		{20, true},
		{HeaderLen, true},
		{HeaderLen + 5, true},
		{HeaderLen + 100, false},
		{HeaderLen + sealedChunk, false},
		{HeaderLen + sealedChunk + 1, true},
		{HeaderLen + sealedChunk + 100, false},
		{HeaderLen + 2*sealedChunk, false},
		{HeaderLen + 2*sealedChunk + 100, false},
		{len(ct) - 1, false},
	}
	for _, c := range cuts {
		t.Run(fmt.Sprint(c.at), func(t *testing.T) {
			got, err := readAll(t, NewReader(bytes.NewReader(ct[:c.at]), testKey, testBinding))
			if !errors.Is(err, ErrInvalid) || errors.Is(err, io.EOF) {
				t.Fatalf("error %v, want ErrInvalid", err)
			}
			if c.short != errors.Is(err, io.ErrUnexpectedEOF) {
				t.Fatalf("error %v: matches io.ErrUnexpectedEOF %t, want %t", err, !c.short, c.short)
			}
			// Only whole chunks followed by more input are released.
			whole := 0
			if c.at > HeaderLen {
				whole = (c.at-HeaderLen+sealedChunk-1)/sealedChunk - 1
			}
			if !bytes.Equal(got, pt[:whole*ChunkSize]) {
				t.Fatalf("released %d bytes, want the first %d chunks (%d bytes)", len(got), whole, whole*ChunkSize)
			}
		})
	}
}

func TestAnAlteredOrReboundStreamReleasesNothingOfTheAlteredChunk(t *testing.T) {
	pt := pattern(3 * ChunkSize)
	ct := seal(t, testKey, testBinding, pt)
	flipped := func(at int) []byte {
		b := append([]byte{}, ct...)
		b[at] ^= 1
		return b
	}
	swapped := append([]byte{}, ct[:HeaderLen+sealedChunk]...)
	swapped = append(swapped, ct[HeaderLen+2*sealedChunk:]...)
	swapped = append(swapped, ct[HeaderLen+sealedChunk:HeaderLen+2*sealedChunk]...)
	otherSecret := testKey
	otherSecret.Secret[0] ^= 1
	otherID := testKey
	otherID.ID = "0011223344556678"
	rebound := func(f func(*Binding)) Binding {
		b := testBinding
		f(&b)
		return b
	}
	cases := []struct {
		name  string
		ct    []byte
		k     Key
		b     Binding
		whole int // chunks released before the altered one
	}{
		{"magic", flipped(3), testKey, testBinding, 0},
		{"key ID", flipped(10), testKey, testBinding, 0},
		{"salt", flipped(40), testKey, testBinding, 0},
		{"chunk 0", flipped(HeaderLen + 7), testKey, testBinding, 0},
		{"chunk 1", flipped(HeaderLen + sealedChunk + 7), testKey, testBinding, 1},
		{"chunk 2", flipped(HeaderLen + 2*sealedChunk + 7), testKey, testBinding, 2},
		{"tag of chunk 2", flipped(len(ct) - 1), testKey, testBinding, 2},
		{"last two chunks swapped", swapped, testKey, testBinding, 1},
		{"same ID, another secret", ct, otherSecret, testBinding, 0},
		{"another ID", ct, otherID, testBinding, 0},
		{"another project", ct, testKey, rebound(func(b *Binding) { b.Project = "demo2" }), 0},
		{"another environment", ct, testKey, rebound(func(b *Binding) { b.Environment = "staging" }), 0},
		{"another backup", ct, testKey, rebound(func(b *Binding) { b.Backup = "uploads2" }), 0},
		{"another object", ct, testKey, rebound(func(b *Binding) {
			b.ObjectKey = "demo/prod/files/uploads/uploads/20261116T100100Z-2.tar.gz.enc"
		}), 0},
		// Length-prefixed fields: moving a byte from one field to the next is another binding.
		{"shifted fields", ct, testKey, rebound(func(b *Binding) { b.Project, b.Environment = "dem", "oprod" }), 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := readAll(t, NewReader(bytes.NewReader(c.ct), c.k, c.b))
			if !errors.Is(err, ErrInvalid) {
				t.Fatalf("error %v, want ErrInvalid", err)
			}
			if !bytes.Equal(got, pt[:c.whole*ChunkSize]) {
				t.Fatalf("released %d bytes, want the first %d chunks (%d bytes)", len(got), c.whole, c.whole*ChunkSize)
			}
		})
	}
}

func TestTheReaderFollowsTheReaderContract(t *testing.T) {
	for _, n := range []int{0, 1, ChunkSize, 2*ChunkSize + 3} {
		pt := pattern(n)
		ct := seal(t, testKey, testBinding, pt)
		for name, wrap := range map[string]func(io.Reader) io.Reader{
			"one byte": iotest.OneByteReader,
			"half":     iotest.HalfReader,
			"data+EOF": iotest.DataErrReader,
		} {
			if err := iotest.TestReader(NewReader(wrap(bytes.NewReader(ct)), testKey, testBinding), pt); err != nil {
				t.Errorf("%d bytes, %s: %v", n, name, err)
			}
			got, err := readAll(t, NewReader(wrap(bytes.NewReader(ct)), testKey, testBinding))
			if err != nil || !bytes.Equal(got, pt) {
				t.Errorf("%d bytes, %s: read %d bytes, error %v", n, name, len(got), err)
			}
		}
	}
}

func TestTheReaderPassesStorageErrorsThrough(t *testing.T) {
	pt := pattern(3 * ChunkSize)
	ct := seal(t, testKey, testBinding, pt)
	errCut := errors.New("storage cut")
	for _, sourceErr := range []error{io.ErrUnexpectedEOF, errCut} {
		t.Run(sourceErr.Error(), func(t *testing.T) {
			src := io.MultiReader(bytes.NewReader(ct[:70000]), iotest.ErrReader(sourceErr))
			got, err := readAll(t, NewReader(src, testKey, testBinding))
			if !errors.Is(err, sourceErr) || errors.Is(err, ErrInvalid) {
				t.Fatalf("error %v, want the source's error and not ErrInvalid", err)
			}
			if !bytes.Equal(got, pt[:ChunkSize]) {
				t.Fatalf("released %d bytes, want chunk 0's %d", len(got), ChunkSize)
			}
		})
	}
}

// katSHA256 is the SHA-256 of the sealed stream below. Seat B of council round 2 generated it independently of this
// package; the planner reproduced it with .NET's HKDF.DeriveKey and AesGcm (PowerShell 7), and the coder reproduced it
// with a throwaway Go program using only crypto/hkdf, crypto/aes, crypto/cipher and crypto/sha256, on 2026-12-02.
// Keep it frozen: a different digest means stored backups no longer open.
const katSHA256 = "cbb681ee9d6527e5f9782ee4475afd193b9213dd79f77da8efb65680f802cb05"

func TestTheSealedFormatMatchesItsKnownAnswer(t *testing.T) {
	var k Key
	k.ID = "0011223344556677"
	var salt [32]byte
	for i := range 32 {
		k.Secret[i] = byte(i)
		salt[i] = byte(0x20 + i)
	}
	pt := make([]byte, ChunkSize+5)
	for i := range pt {
		pt[i] = byte(i % 251)
	}
	var out bytes.Buffer
	w, err := newWriterWithSalt(&out, k, testBinding, salt)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write(pt); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	ct := out.Bytes()
	if len(ct) != 65621 {
		t.Fatalf("sealed stream is %d bytes, want 65621", len(ct))
	}
	wantHead := append([]byte("BERTHYE1\x00\x11\x22\x33\x44\x55\x66\x77"), salt[:]...)
	if !bytes.Equal(ct[:HeaderLen], wantHead) {
		t.Fatalf("header %x, want %x", ct[:HeaderLen], wantHead)
	}
	if sum := sha256.Sum256(ct); hex.EncodeToString(sum[:]) != katSHA256 {
		t.Fatalf("sealed stream SHA-256 %x, want %s", sum, katSHA256)
	}
	got, err := readAll(t, NewReader(bytes.NewReader(ct), k, testBinding))
	if err != nil || !bytes.Equal(got, pt) {
		t.Fatalf("read %d bytes, error %v", len(got), err)
	}
}
