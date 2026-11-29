package store

// Stored invoice documents (M6, F9.1).
//
// F9.1 is precise about what this file must guarantee: an invoice is rendered to
// a PDF that is **stored**, not re-rendered on download, the stored PDF is what
// was emailed, and a reissue renders a new version that keeps the old one. Three
// rules follow, and each is a database condition rather than a handler's care:
//
//  1. (invoice_id, content_hash) is UNIQUE, so identical bytes are one row: a
//     re-render that produces the same document is a no-op rather than a duplicate,
//     and one that produces different bytes appends a version. It can never be an
//     overwrite of bytes a customer already has. The identity was originally the
//     generator version, which the migration header explains was wrong.
//  2. A partial UNIQUE index keeps at most one `is_current` row per invoice, so
//     "the document we sent" is singular. Superseding one document unmarks the
//     previous row in the same transaction that inserts its replacement.
//  3. A document is only stored for an **issued** invoice. A draft has no number
//     (F4.6) and printing payment instructions on a page nobody has seen invites
//     a payment against it, so StoreDraft is refused — the PDF package refuses an
//     empty number too, and this is the second guard.

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"time"
)

// InvoiceDocument is one stored rendering of an invoice.
type InvoiceDocument struct {
	ID               int64
	InvoiceID        int64
	Version          int
	GeneratorVersion int
	Filename         string
	ContentType      string
	ByteSize         int64
	SHA256           string
	IsCurrent        bool
	RenderedAt       time.Time
	CreatedAt        time.Time
}

// ErrDocumentExists means these exact bytes are already stored for this invoice. It is
// not a failure the caller must fix: the correct response is to use the stored one,
// because a second copy of identical bytes is another row with no new information.
var ErrDocumentExists = errors.New("store: this invoice already has this exact document")

// ErrInvoiceNotIssued means a document was offered for a draft. F9.1's document
// belongs to an issued invoice; a draft has no number to print on it.
var ErrInvoiceNotIssued = errors.New("store: a draft has no document; issue the invoice first")

// ErrInvoiceVoided means a document was offered for a voided invoice. The document it was
// issued with stays — it is the record of what the customer received — and the correction
// for a withdrawn invoice is a new invoice, never a re-render of the old one.
var ErrInvoiceVoided = errors.New("store: that invoice is voided; void and reissue is the correction, not a re-render")

// DocumentInput is what the renderer produced, handed to the store for storage.
type DocumentInput struct {
	InvoiceID        int64
	GeneratorVersion int
	Filename         string
	Bytes            []byte
}

// Version is the display ordinal of a stored document: 1 for the first, 2 for the
// next different rendering, and so on. It is assigned by StoreDocument and is
// never the identity — the content hash is (see the migration header).

// StoreDocument writes a rendered document for an issued invoice and marks it
// current, superseding whatever was current before.
//
// **The identity of a document is its bytes.** A second call that produces the
// same content hash returns ErrDocumentExists and changes nothing, so a retried
// issue after a crash is safe. A call that produces different bytes — a changed
// layout, a flipped GST registration, a corrected invoice cannot happen because
// issued rows are immutable, but the first two can — inserts a new version and
// keeps the old one, which is F9.1.
//
// A caller that gets ErrDocumentExists should read the stored document with
// CurrentDocument and use that.
func StoreDocument(ctx context.Context, db *sql.DB, in DocumentInput) (InvoiceDocument, error) {
	var (
		doc        InvoiceDocument
		existingID int64
	)
	err := inTx(ctx, db, func(ex execer) error {
		var err error
		doc, existingID, err = StoreDocumentIn(ctx, ex, in)
		return err
	})
	if err != nil {
		return InvoiceDocument{}, err
	}
	if existingID != 0 {
		// These bytes were already stored (and, if they were superseded, are now current
		// again). The transaction is committed, so the caller's ErrDocumentExists means
		// "nothing new was written" and not "nothing happened".
		stored, _, rerr := DocumentAtVersion(ctx, db, in.InvoiceID, 0)
		if rerr != nil {
			return InvoiceDocument{}, rerr
		}
		return stored, fmt.Errorf("%w: document v%d is already stored", ErrDocumentExists, stored.Version)
	}
	return doc, nil
}

// StoreDocumentIn is StoreDocument on a caller-supplied transaction seam (M12).
//
// It exists so a generated recurring invoice can store its PDF **in the transaction that
// issues it and queues its email** (F11.7). The M12 review found the gap as a P0: the queue
// row pointed at no document, the first drain failed permanently, and the failed row then
// hid the invoice from the "issued but not emailed" list — the milestone's own compensating
// control, defeated by its own happy path.
//
// existing is non-zero when these exact bytes were already stored. StoreDocument reports that
// as ErrDocumentExists after committing, because the re-mark of an earlier version is a write
// that must survive; a generation path has just created the invoice, so it cannot be a
// repeat.
func StoreDocumentIn(ctx context.Context, ex execer, in DocumentInput) (InvoiceDocument, int64, error) {
	// The body below is unchanged; only the return values gained the `existing` id.
	if len(in.Bytes) == 0 {
		return InvoiceDocument{}, 0, errors.New("store: refusing to store an empty document")
	}
	if in.GeneratorVersion < 1 {
		return InvoiceDocument{}, 0, fmt.Errorf("store: generator version %d is not valid", in.GeneratorVersion)
	}
	if err := checkDocumentFilename(in.Filename); err != nil {
		return InvoiceDocument{}, 0, err
	}

	doc := InvoiceDocument{
		InvoiceID:        in.InvoiceID,
		GeneratorVersion: in.GeneratorVersion,
		Filename:         in.Filename,
		ContentType:      "application/pdf",
		ByteSize:         int64(len(in.Bytes)),
		SHA256:           sha256Hex(in.Bytes),
		IsCurrent:        true,
	}

	// existingID is set when this exact content is already stored. It is decided inside the
	// transaction and reported *after* the commit, because returning ErrDocumentExists from
	// inside would roll the transaction back — and the N2 re-mark below is a write that must
	// survive. (Measured: with the sentinel returned from inside, the re-mark was silently
	// undone and "current" stayed on the superseded version.)
	var existingID int64

	run := func() error {
		// The invoice must be issued and not voided. Both are read here rather than
		// trusted from the caller's earlier read, because a handler is not the place an
		// invariant lives (this file says so at the top, and the independent M6 review
		// found the handler-only guard was insufficient: a voided invoice could be
		// re-rendered into a *new current* document, even a "Tax invoice", and the voided
		// invoice's page then offered it for download).
		//
		// `number` is non-empty exactly when issued (the schema's CHECK couples those two
		// facts), and `voided_at` is the withdrawal. Reading both in the same query as the
		// insert's transaction means no window exists in which an invoice is voided after
		// the check and before the write.
		var number, voidedAt sql.NullString
		err := ex.QueryRowContext(ctx, `SELECT number, voided_at FROM invoices WHERE id = ?`, in.InvoiceID).Scan(&number, &voidedAt)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("store: read invoice before storing its document: %w", err)
		}
		if !number.Valid || number.String == "" {
			return ErrInvoiceNotIssued
		}
		if voidedAt.Valid {
			// A voided invoice keeps the document it was issued with, which is the evidence
			// of what was sent; it must never acquire a *newer* one, because the correction
			// for a withdrawn invoice is a new invoice with a new number (AGENTS.md 3).
			return ErrInvoiceVoided
		}

		// If these exact bytes are already stored for this invoice, there is
		// nothing to write. Checking before the supersede keeps a benign retry
		// from unmarking and re-marking the current document, which would be a
		// write with no information in it (and a fresh rendered_at on a document
		// that did not change).
		//
		// The review's N2: this row may be an *earlier* version that is not currently
		// marked current — a config flipped one way, re-rendered, then flipped back. The app
		// now renders these bytes, so "current" must mean these bytes, otherwise the invoice
		// page and any email would disagree about which document is the one to use. Re-marking
		// writes no new version (the bytes are still one row) and moves the current flag,
		// which is exactly the state the owner asked for by pressing Re-render.
		var foundID, foundVersion int64
		var foundCurrent int
		err = ex.QueryRowContext(ctx,
			`SELECT id, version, is_current FROM invoice_documents WHERE invoice_id = ? AND content_hash = ?`,
			in.InvoiceID, doc.SHA256).Scan(&foundID, &foundVersion, &foundCurrent)
		if err == nil {
			existingID = foundID
			if foundCurrent == 0 {
				if _, uerr := ex.ExecContext(ctx,
					`UPDATE invoice_documents SET is_current = 0 WHERE invoice_id = ? AND is_current = 1`,
					in.InvoiceID); uerr != nil {
					return fmt.Errorf("store: supersede the current document: %w", uerr)
				}
				if _, uerr := ex.ExecContext(ctx,
					`UPDATE invoice_documents SET is_current = 1 WHERE id = ?`, foundID); uerr != nil {
					return fmt.Errorf("store: re-mark the earlier document current: %w", uerr)
				}
			}
			return nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("store: check for an existing document: %w", err)
		}

		// The display ordinal is one past the highest for this invoice. The
		// transaction is BEGIN IMMEDIATE, so the read and the insert cannot be
		// interleaved with another writer; the UNIQUE (invoice_id, version)
		// constraint is the belt to that braces.
		var nextVersion int64
		if err := ex.QueryRowContext(ctx,
			`SELECT coalesce(max(version), 0) + 1 FROM invoice_documents WHERE invoice_id = ?`,
			in.InvoiceID).Scan(&nextVersion); err != nil {
			return fmt.Errorf("store: assign the document version: %w", err)
		}

		now := formatTime(time.Now())
		// Supersede, then insert: the partial unique index forbids two current
		// rows, so the order matters and doing it inside the transaction is what
		// keeps the invariant true at every committed instant.
		if _, err := ex.ExecContext(ctx,
			`UPDATE invoice_documents SET is_current = 0 WHERE invoice_id = ? AND is_current = 1`,
			in.InvoiceID); err != nil {
			return fmt.Errorf("store: supersede the previous document: %w", err)
		}

		res, err := ex.ExecContext(ctx,
			`INSERT INTO invoice_documents
			    (invoice_id, version, generator_version, content_hash, filename, content_type, byte_size, pdf, is_current, rendered_at, created_at)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?, 1, ?, ?)`,
			in.InvoiceID, nextVersion, in.GeneratorVersion, doc.SHA256, in.Filename, doc.ContentType, doc.ByteSize, in.Bytes, now, now)
		if err != nil {
			// UNIQUE (invoice_id, content_hash) fired despite the check above: a
			// concurrent writer won the race. The document is already stored,
			// which is the same answer as the check returning early.
			if isUniqueViolation(err) {
				return ErrDocumentExists
			}
			return fmt.Errorf("store: store invoice document: %w", err)
		}
		if doc.ID, err = res.LastInsertId(); err != nil {
			return fmt.Errorf("store: read the stored document's id: %w", err)
		}
		doc.Version = int(nextVersion)
		return nil
	}
	if err := run(); err != nil {
		return InvoiceDocument{}, 0, err
	}
	doc.RenderedAt = time.Now()
	doc.CreatedAt = doc.RenderedAt
	return doc, existingID, nil
}

// CurrentDocument reads the document new sends should use: the current row for
// the invoice, at whatever generator version produced it.
func CurrentDocument(ctx context.Context, db *sql.DB, invoiceID int64) (InvoiceDocument, []byte, error) {
	return readDocument(ctx, db, invoiceID, 0)
}

// DocumentAtVersion reads a specific display ordinal, which is how a test (and,
// later, an audit screen) proves the emailed bytes are still recoverable after a
// layout change.
func DocumentAtVersion(ctx context.Context, db *sql.DB, invoiceID int64, version int) (InvoiceDocument, []byte, error) {
	return readDocument(ctx, db, invoiceID, version)
}

// readDocument is the shared read. version 0 means "the current row"; a positive
// value selects that display ordinal.
func readDocument(ctx context.Context, db *sql.DB, invoiceID int64, version int) (InvoiceDocument, []byte, error) {
	query := `SELECT id, invoice_id, version, generator_version, filename, content_type, byte_size, content_hash, is_current, rendered_at, created_at, pdf
	            FROM invoice_documents WHERE invoice_id = ?`
	args := []any{invoiceID}
	if version > 0 {
		query += ` AND version = ?`
		args = append(args, version)
	} else {
		query += ` AND is_current = 1`
	}

	var (
		d        InvoiceDocument
		current  int
		rendered string
		created  string
		pdf      []byte
	)
	err := db.QueryRowContext(ctx, query, args...).Scan(
		&d.ID, &d.InvoiceID, &d.Version, &d.GeneratorVersion, &d.Filename, &d.ContentType,
		&d.ByteSize, &d.SHA256, &current, &rendered, &created, &pdf)
	if errors.Is(err, sql.ErrNoRows) {
		return InvoiceDocument{}, nil, ErrNotFound
	}
	if err != nil {
		return InvoiceDocument{}, nil, fmt.Errorf("store: read invoice document: %w", err)
	}
	d.IsCurrent = current == 1
	d.RenderedAt = parseTime(rendered)
	d.CreatedAt = parseTime(created)
	// The bytes and their recorded checksum must agree. A mismatch means the
	// row was written by something other than StoreDocument or the database was
	// damaged; either way the caller must not email a document it cannot vouch
	// for. This is cheap (a 30 KB hash) and it makes the stored checksum mean
	// something at the one moment it is consulted.
	if got := sha256Hex(pdf); got != d.SHA256 {
		return InvoiceDocument{}, nil, fmt.Errorf("store: stored document %d is corrupt: sha256 %s, recorded %s", d.ID, got, d.SHA256)
	}
	if int64(len(pdf)) != d.ByteSize {
		return InvoiceDocument{}, nil, fmt.Errorf("store: stored document %d is corrupt: %d bytes, recorded %d", d.ID, len(pdf), d.ByteSize)
	}
	return d, pdf, nil
}

// ListDocuments returns an invoice's stored renderings, newest version first,
// without the bytes. It is what a detail page and a review use to show that
// history was kept rather than replaced.
func ListDocuments(ctx context.Context, db *sql.DB, invoiceID int64) ([]InvoiceDocument, error) {
	rows, err := db.QueryContext(ctx,
		`SELECT id, invoice_id, version, generator_version, filename, content_type, byte_size, content_hash, is_current, rendered_at, created_at
		   FROM invoice_documents WHERE invoice_id = ? ORDER BY version DESC`, invoiceID)
	if err != nil {
		return nil, fmt.Errorf("store: list invoice documents: %w", err)
	}
	defer rows.Close()

	var out []InvoiceDocument
	for rows.Next() {
		var (
			d        InvoiceDocument
			current  int
			rendered string
			created  string
		)
		if err := rows.Scan(&d.ID, &d.InvoiceID, &d.Version, &d.GeneratorVersion, &d.Filename, &d.ContentType,
			&d.ByteSize, &d.SHA256, &current, &rendered, &created); err != nil {
			return nil, fmt.Errorf("store: scan invoice document: %w", err)
		}
		d.IsCurrent = current == 1
		d.RenderedAt = parseTime(rendered)
		d.CreatedAt = parseTime(created)
		out = append(out, d)
	}
	return out, rows.Err()
}

// checkDocumentFilename refuses a filename that is blank, laden with control
// characters, or trying to escape a directory.
//
// The name is generated by internal/pdf, so this is defence in depth rather than
// a trust boundary: a name that reaches here with a path separator or a ".." is
// a bug in the caller, and it is better caught before it is written to a row
// that a future download route might use as a path.
func checkDocumentFilename(name string) error {
	if name == "" {
		return errors.New("store: a document needs a filename")
	}
	if len(name) > 255 {
		return fmt.Errorf("store: document filename is %d bytes, longer than 255", len(name))
	}
	for _, r := range name {
		switch {
		case r == '/' || r == '\\':
			return fmt.Errorf("store: document filename %q contains a path separator", name)
		case r < 0x20 || r == 0x7F:
			return fmt.Errorf("store: document filename %q contains a control character", name)
		}
	}
	if name == "." || name == ".." || len(name) >= 3 && name[:3] == ".." {
		return fmt.Errorf("store: document filename %q starts with ..", name)
	}
	// Windows silently strips a trailing dot or space, so "doc.pdf." and "doc.pdf "
	// become the same file there while comparing unequal here. Refusing them keeps
	// one name meaning one file on every host that might receive the attachment.
	if last := name[len(name)-1]; last == '.' || last == ' ' {
		return fmt.Errorf("store: document filename %q ends with %q", name, last)
	}
	return nil
}

// sha256Hex is the hash in the stored form: lowercase hex, 64 characters, which
// is what the column's CHECK enforces so a different encoding cannot slip in.
func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}
