// Package backupcrypt seals a workload backup stream before upload and opens it on restore.
//
// A sealed stream is a header followed by AES-256-GCM chunks:
//
//   - Header (HeaderLen bytes): Magic, the 8 raw bytes of the hex Key.ID, and a 32-byte random salt.
//   - Per-object key: HKDF-SHA256 of Key.Secret with the header's salt and the info "berthy-backup-object-1", 32 bytes.
//   - Chunks are numbered from 0. The nonce of chunk i is i as an 11-byte big-endian integer followed by a flag byte,
//     1 for the last chunk and 0 otherwise. A sealed chunk is the ciphertext followed by its 16-byte tag.
//   - Every chunk's additional data is the header, then Project, Environment, Backup and ObjectKey of the Binding, in
//     that order, each as a 4-byte big-endian length followed by its bytes.
//   - Every chunk except the last holds exactly ChunkSize plaintext bytes. The last holds 0 to ChunkSize bytes and is
//     always present, so a stream cut at a chunk boundary does not open.
//
// Glossary: a sealed backup is an object encrypted on the server before upload; its backup key is the 32-byte
// Key.Secret, derived from a state key and named by that state key's ID.
package backupcrypt

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
)

const (
	// Stored format: the sealed backup magic is written to the backup header and read back later, also by agents restored from a snapshot or backup
	// taken before the rename to Kedgr. Keep these bytes; TestTheSealedFormatMatchesItsKnownAnswer pins them.
	Magic     = "BERTHYE1" // 8 bytes
	HeaderLen = 8 + 8 + 32 // magic, raw key ID, random salt
	ChunkSize = 64 << 10   // plaintext bytes per chunk
	Overhead  = 16         // GCM tag per chunk
)

// Stored format: ciphertext sealed with the object key derived using this info is written to the backup object and read back later, also by agents restored from a snapshot or backup
// taken before the rename to Kedgr. Keep these bytes; TestTheSealedFormatMatchesItsKnownAnswer pins them.
const objectKeyInfo = "berthy-backup-object-1"

// ErrInvalid: the stream is not a sealed stream of this key and binding: bad magic, another key ID, a chunk that fails
// authentication, or a cut. A cut inside the header or before a chunk's tag also matches io.ErrUnexpectedEOF.
var ErrInvalid = errors.New("backup ciphertext invalid")

var errClosed = errors.New("backupcrypt: write after close")

type Key struct {
	ID     string   // 16 lowercase hex: the state key's ID
	Secret [32]byte // never logged, never written outside sealed state
}

// Binding: a stream sealed for one object does not open as any other object, even another run of the same backup.
type Binding struct{ Project, Environment, Backup, ObjectKey string }

func rawID(id string) ([]byte, error) {
	b, err := hex.DecodeString(id)
	if err != nil || len(b) != 8 || hex.EncodeToString(b) != id {
		return nil, errors.New("backupcrypt: key ID is not 16 lowercase hex digits")
	}
	return b, nil
}

// open derives the per-object AEAD and the additional data that every chunk of the stream with this header shares.
func open(k Key, b Binding, header []byte) (cipher.AEAD, []byte, error) {
	key, err := hkdf.Key(sha256.New, k.Secret[:], header[16:HeaderLen], objectKeyInfo, 32)
	if err != nil {
		return nil, nil, err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, nil, err
	}
	aad := append([]byte{}, header...)
	for _, f := range []string{b.Project, b.Environment, b.Backup, b.ObjectKey} {
		aad = binary.BigEndian.AppendUint32(aad, uint32(len(f)))
		aad = append(aad, f...)
	}
	return aead, aad, nil
}

func nonce(counter uint64, last bool) []byte {
	n := make([]byte, 12)
	binary.BigEndian.PutUint64(n[3:11], counter)
	if last {
		n[11] = 1
	}
	return n
}

// Writer seals what is written to it. Only Close writes the last chunk, so a stream abandoned without Close does not
// open.
type Writer struct {
	dst     io.Writer
	aead    cipher.AEAD
	aad     []byte
	header  []byte // written before the first chunk; nil once written
	buf     []byte
	sealed  []byte
	counter uint64
	closed  bool
	err     error
}

// NewWriter validates k.ID and draws the salt. It writes nothing: the header goes out on the first Write or Close.
func NewWriter(w io.Writer, k Key, b Binding) (*Writer, error) {
	var salt [32]byte
	if _, err := rand.Read(salt[:]); err != nil {
		return nil, err
	}
	return newWriterWithSalt(w, k, b, salt)
}

func newWriterWithSalt(w io.Writer, k Key, b Binding, salt [32]byte) (*Writer, error) {
	id, err := rawID(k.ID)
	if err != nil {
		return nil, err
	}
	header := append(append([]byte(Magic), id...), salt[:]...)
	aead, aad, err := open(k, b, header)
	if err != nil {
		return nil, err
	}
	return &Writer{
		dst:    w,
		aead:   aead,
		aad:    aad,
		header: header,
		buf:    make([]byte, 0, ChunkSize),
		sealed: make([]byte, 0, ChunkSize+Overhead),
	}, nil
}

func (w *Writer) emit(p []byte) error {
	n, err := w.dst.Write(p)
	if err == nil && n < len(p) {
		err = io.ErrShortWrite
	}
	return err
}

func (w *Writer) writeHeader() error {
	if w.header == nil {
		return nil
	}
	if err := w.emit(w.header); err != nil {
		return err
	}
	w.header = nil
	return nil
}

func (w *Writer) sealChunk(last bool) error {
	w.sealed = w.aead.Seal(w.sealed[:0], nonce(w.counter, last), w.buf, w.aad)
	w.counter++
	w.buf = w.buf[:0]
	return w.emit(w.sealed)
}

func (w *Writer) Write(p []byte) (int, error) {
	if w.err != nil {
		return 0, w.err
	}
	if w.closed {
		return 0, errClosed
	}
	if w.err = w.writeHeader(); w.err != nil {
		return 0, w.err
	}
	written := 0
	for len(p) > 0 {
		// A full buffer is sealed as non-last only once more bytes arrive; Close seals it as last.
		if len(w.buf) == ChunkSize {
			if w.err = w.sealChunk(false); w.err != nil {
				return written, w.err
			}
		}
		n := copy(w.buf[len(w.buf):ChunkSize], p)
		w.buf = w.buf[:len(w.buf)+n]
		p = p[n:]
		written += n
	}
	return written, nil
}

// Close seals the buffered rest as the last chunk. Call it only after the plaintext is complete. It does not close the
// underlying writer.
func (w *Writer) Close() error {
	if w.err != nil {
		return w.err
	}
	if w.closed {
		return errClosed
	}
	w.closed = true
	if w.err = w.writeHeader(); w.err != nil {
		return w.err
	}
	w.err = w.sealChunk(true)
	return w.err
}

// NewReader opens a stream sealed with k for b. It returns only authenticated plaintext. Errors of r pass through
// unwrapped; malformed input is ErrInvalid.
func NewReader(r io.Reader, k Key, b Binding) io.Reader {
	return &reader{src: r, key: k, binding: b}
}

type reader struct {
	src     io.Reader
	key     Key
	binding Binding
	aead    cipher.AEAD
	aad     []byte
	buf     []byte // a sealed chunk plus one byte that tells whether another chunk follows
	carry   bool   // buf[0] holds the byte read past the previous chunk
	counter uint64
	plain   []byte // the last chunk's plaintext buffer, reused
	out     []byte // authenticated plaintext not yet returned
	done    bool
	err     error
}

var errCut = fmt.Errorf("%w: %w", ErrInvalid, io.ErrUnexpectedEOF)

// fill reads into buf[from:] until it is full or the source ends. Only a clean io.EOF ends it quietly; any other
// source error, io.ErrUnexpectedEOF included, is returned as is.
func (r *reader) fill(buf []byte, from int) (int, error) {
	filled := from
	for filled < len(buf) {
		n, err := r.src.Read(buf[filled:])
		filled += n
		if err == io.EOF {
			break
		}
		if err != nil {
			return filled, err
		}
	}
	return filled, nil
}

func (r *reader) readHeader() error {
	header := make([]byte, HeaderLen)
	n, err := r.fill(header, 0)
	if err != nil {
		return err
	}
	if n < HeaderLen {
		return errCut
	}
	id, err := rawID(r.key.ID)
	if err != nil {
		return err
	}
	if string(header[:8]) != Magic || !bytes.Equal(header[8:16], id) {
		return ErrInvalid
	}
	if r.aead, r.aad, err = open(r.key, r.binding, header); err != nil {
		return err
	}
	r.buf = make([]byte, ChunkSize+Overhead+1)
	r.plain = make([]byte, 0, ChunkSize)
	return nil
}

func (r *reader) readChunk() error {
	from := 0
	if r.carry {
		from = 1
	}
	filled, err := r.fill(r.buf, from)
	if err != nil {
		return err
	}
	last := filled < len(r.buf)
	size := filled
	if !last {
		size = ChunkSize + Overhead
	}
	if size < Overhead {
		return errCut
	}
	plain, err := r.aead.Open(r.plain[:0], nonce(r.counter, last), r.buf[:size], r.aad)
	if err != nil {
		return ErrInvalid
	}
	r.counter++
	r.plain = plain
	r.out = plain
	r.done = last
	r.carry = !last
	if r.carry {
		r.buf[0] = r.buf[size]
	}
	return nil
}

func (r *reader) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	for len(r.out) == 0 {
		switch {
		case r.err != nil:
			return 0, r.err
		case r.done:
			return 0, io.EOF
		case r.aead == nil:
			r.err = r.readHeader()
		default:
			r.err = r.readChunk()
		}
	}
	n := copy(p, r.out)
	r.out = r.out[n:]
	return n, nil
}
