package store

// The blob store: receipt files on the data volume, named by an opaque key we
// generate, described by a row in the encrypted database.
//
// Three properties make this safe to point at attacker-influenced input, and every
// one of them is a requirement rather than a defensible design choice:
//
//  1. **The key is ours** (F6.4). A key is 16 random bytes as lowercase hex. The
//     uploaded filename never becomes a path segment — not "sanitised", not "based",
//     never joined. A sanitised filename is still an attacker-chosen string in a path,
//     and the class of bug that produces is the class this design removes rather than
//     filters.
//  2. **The type is sniffed, not claimed** (S10). The handler decides whether the bytes
//     are a PDF or an image by magic bytes and passes the result in; the client's
//     Content-Type is a hint for the form, never a fact for the response.
//  3. **Nothing here is ever served inline or without auth** (S10). That part is the
//     handler's job, and this comment names it so a future reader does not look for a
//     policy in the store's API and conclude there is none.
//
// The one rule this file enforces that a naive version gets wrong: a blob written
// inside a database transaction that then rolls back is an orphan. Every write path
// therefore registers the key it wrote and removes it on failure, so a failed expense
// insert cannot leave an untracked copy of a receipt on the volume — and, because
// receipts are never expired by the app (F12.8/ADR-011), an orphan would otherwise be
// permanent.

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// maxReceiptBytes caps an attachment. A five-year-old phone photo is a couple of
// megabytes and a scanned invoice is less; 10 MiB is generous and small enough that a
// handful of uploads cannot fill the volume.
const maxReceiptBytes = 10 << 20

// Receipt content types accepted, decided by magic bytes elsewhere. The allow-list
// lives here too so the store refuses a type the handler should not have produced.
const (
	ContentTypePDF  = "application/pdf"
	ContentTypeJPEG = "image/jpeg"
	ContentTypePNG  = "image/png"
	ContentTypeHEIC = "image/heic"
	ContentTypeWebP = "image/webp"
)

// receiptContentTypes is the closed set. A type not in this map is refused, which is
// what stops "application/octet-stream" and "text/html" reaching a download.
var receiptContentTypes = map[string]string{
	ContentTypePDF:  ".pdf",
	ContentTypeJPEG: ".jpg",
	ContentTypePNG:  ".png",
	ContentTypeHEIC: ".heic",
	ContentTypeWebP: ".webp",
}

// BlobStore owns the receipts directory.
type BlobStore struct {
	dir string
	// now is injected so a test can assert created_at without sleeping.
	now func() time.Time
}

// NewBlobStore returns a store rooted at <data>/blobs, creating it 0700.
//
// 0700 because S11's mitigation is that only the runtime user can read the volume: a
// receipt is a plaintext business record, and the directory mode is part of what makes
// that acceptable.
func NewBlobStore(dataDir string) (*BlobStore, error) {
	if strings.TrimSpace(dataDir) == "" {
		return nil, errors.New("store: no data directory for receipt blobs")
	}
	dir := filepath.Join(dataDir, "blobs")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("store: create the receipt directory: %w", err)
	}
	return &BlobStore{dir: dir, now: time.Now}, nil
}

// Dir is the directory receipts live in. It is exported so the handler can refuse to
// serve a path outside it, and so a test can stat a file.
func (b *BlobStore) Dir() string { return b.dir }

// StoredBlob describes a written receipt.
type StoredBlob struct {
	Key          string
	ContentType  string
	OriginalName string
	ByteSize     int64
	SHA256       string
	CreatedAt    time.Time
}

// ValidBlobKey reports whether a key could name a stored receipt: exactly 32 lowercase
// hex characters. It is the only function that turns a submitted value into a path, and
// the handler must call it before serving a download — the same rule as the statement
// quarantine key, for the same reason (one guard, tested, at the boundary).
func ValidBlobKey(key string) bool {
	if len(key) != 32 {
		return false
	}
	for i := 0; i < len(key); i++ {
		c := key[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// Put writes a receipt under a fresh key and returns its facts.
//
// The file is written to a temporary name in the same directory and renamed into place,
// so a reader never sees a half-written receipt and a crash mid-write leaves no
// plausible-looking truncated file. The bytes are never trusted further: the caller has
// already sniffed the type by magic bytes.
func (b *BlobStore) Put(data []byte, contentType, originalName string) (StoredBlob, error) {
	if len(data) == 0 {
		return StoredBlob{}, &ValidationError{Field: "receipt", Message: "That file is empty."}
	}
	if len(data) > maxReceiptBytes {
		return StoredBlob{}, &ValidationError{Field: "receipt", Message: fmt.Sprintf("A receipt must be %d MB or smaller.", maxReceiptBytes>>20)}
	}
	if _, ok := receiptContentTypes[contentType]; !ok {
		return StoredBlob{}, &ValidationError{Field: "receipt", Message: "A receipt must be a PDF or an image."}
	}

	key, err := newBlobKey()
	if err != nil {
		return StoredBlob{}, err
	}
	path := filepath.Join(b.dir, key+".bin")
	tmp, err := os.CreateTemp(b.dir, ".upload-*")
	if err != nil {
		return StoredBlob{}, fmt.Errorf("store: create the receipt file: %w", err)
	}
	tmpName := tmp.Name()
	cleanup := func() {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
	}
	if _, err := tmp.Write(data); err != nil {
		cleanup()
		return StoredBlob{}, fmt.Errorf("store: write the receipt: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		cleanup()
		return StoredBlob{}, fmt.Errorf("store: flush the receipt: %w", err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return StoredBlob{}, fmt.Errorf("store: close the receipt: %w", err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		_ = os.Remove(tmpName)
		return StoredBlob{}, fmt.Errorf("store: move the receipt into place: %w", err)
	}
	// 0600: the directory is 0700, and the file mode is the second lock.
	if err := os.Chmod(path, 0o600); err != nil {
		_ = os.Remove(path)
		return StoredBlob{}, fmt.Errorf("store: restrict the receipt's mode: %w", err)
	}

	sum := sha256.Sum256(data)
	return StoredBlob{
		Key:          key,
		ContentType:  contentType,
		OriginalName: filepath.Base(originalName),
		ByteSize:     int64(len(data)),
		SHA256:       hex.EncodeToString(sum[:]),
		CreatedAt:    b.now().UTC(),
	}, nil
}

// Read returns a stored receipt's bytes.
//
// It does **not** verify the recorded checksum, and the comment here used to say it did
// (docs/reviews/M10-expenses.md F2 verified a tampered file downloading byte-for-byte
// while two comments and a migration claimed a check existed). The verification lives in
// ReadVerified, which is what the download path and the store's own metadata writer use;
// keeping the plain read is deliberate, because Discard and the orphan-cleanup path need
// to touch a file's existence without paying for a hash they will ignore.
func (b *BlobStore) Read(key string) ([]byte, error) {
	if !ValidBlobKey(key) {
		return nil, &ValidationError{Field: "receipt", Message: "That is not a receipt."}
	}
	data, err := os.ReadFile(filepath.Join(b.dir, key+".bin"))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("store: read the receipt: %w", err)
	}
	return data, nil
}

// ReadVerified returns a stored receipt's bytes only if they still match the checksum
// recorded when it was written.
//
// This is the read the ATO record deserves: the column exists so the file can be shown
// to be the file, and a mismatch means the bytes changed on disk — corruption or
// tampering, either of which makes them no longer the record. It is a hard error, never a
// warning, and it names both hashes so the failure is diagnosable.
//
// The recorded hash is what was *uploaded*: recordBlobMeta is given the hash computed by
// Put rather than re-reading the file, so the row attests to the upload, not to whatever
// happened to be on disk a moment later.
func (b *BlobStore) ReadVerified(ctx context.Context, db *sql.DB, key string) ([]byte, string, error) {
	var want string
	err := db.QueryRowContext(ctx, `SELECT content_hash FROM receipt_blobs WHERE key = ?`, key).Scan(&want)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, "", ErrNotFound
	}
	if err != nil {
		return nil, "", fmt.Errorf("store: read the receipt's checksum: %w", err)
	}
	data, err := b.Read(key)
	if err != nil {
		return nil, "", err
	}
	sum := sha256.Sum256(data)
	got := hex.EncodeToString(sum[:])
	if got != want {
		return nil, "", fmt.Errorf("store: the receipt %s no longer matches its recorded checksum (recorded %s, on disk %s)", key, want, got)
	}
	return data, got, nil
}

// Discard removes a receipt's file. It is used for two things only: undoing a write
// whose transaction failed, and an owner deliberately removing an attachment. The app
// never expires a receipt (F12.8).
func (b *BlobStore) Discard(key string) {
	if !ValidBlobKey(key) {
		return
	}
	_ = os.Remove(filepath.Join(b.dir, key+".bin"))
}

// newBlobKey returns 16 random bytes as lowercase hex.
func newBlobKey() (string, error) {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", fmt.Errorf("store: generate a receipt key: %w", err)
	}
	return hex.EncodeToString(raw[:]), nil
}

// recordBlobMeta writes the receipt's facts into the encrypted database, inside the same
// transaction as the expense row, so a row can never point at an unrecorded file.
//
// The hash and size come from the StoredBlob that Put returned — the bytes that were
// uploaded — not from re-reading the file. Re-reading made the recorded value "whatever
// was on disk a moment after the write", which is precisely the claim an integrity check
// must not make (docs/reviews/M10-expenses.md F2).
func recordBlobMeta(ctx context.Context, ex execer, stored StoredBlob) error {
	_, err := ex.ExecContext(ctx,
		`INSERT INTO receipt_blobs (key, original_name, content_type, byte_size, content_hash, created_at)
		 VALUES (?, ?, ?, ?, ?, ?)`,
		stored.Key, stored.OriginalName, stored.ContentType, stored.ByteSize, stored.SHA256,
		formatTime(stored.CreatedAt))
	if err != nil {
		return fmt.Errorf("store: record the receipt: %w", err)
	}
	return nil
}

// ReceiptMeta is what the download path needs to set headers.
type ReceiptMeta struct {
	Key          string
	OriginalName string
	ContentType  string
	ByteSize     int64
}

// ReceiptFor reads the metadata for a receipt key.
func ReceiptFor(ctx context.Context, db *sql.DB, key string) (ReceiptMeta, error) {
	var m ReceiptMeta
	err := db.QueryRowContext(ctx,
		`SELECT key, original_name, content_type, byte_size FROM receipt_blobs WHERE key = ?`, key).
		Scan(&m.Key, &m.OriginalName, &m.ContentType, &m.ByteSize)
	if errors.Is(err, sql.ErrNoRows) {
		return ReceiptMeta{}, ErrNotFound
	}
	if err != nil {
		return ReceiptMeta{}, fmt.Errorf("store: read the receipt's details: %w", err)
	}
	return m, nil
}

// receiptDownloadName returns a filename safe for a Content-Disposition header, derived
// from the stored key and the sniffed type rather than from the uploaded name.
//
// The uploaded name is deliberately not used: it is attacker-controlled, and while a
// header value is escaped for CR/LF, a name of "../../etc/passwd" would still be what
// the user's browser saved. A predictable name (receipt-<8 hex>.pdf) is honest about the
// fact that the real identity is the key.
func receiptDownloadName(key, contentType string) string {
	ext := receiptContentTypes[contentType]
	if ext == "" {
		ext = ".bin"
	}
	if len(key) > 8 {
		key = key[:8]
	}
	return "receipt-" + key + ext
}
