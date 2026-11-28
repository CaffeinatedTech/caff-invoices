package pdf

// Font embedding.
//
// The two faces are committed rather than fetched at build time, because the
// deployment artefact is a single binary and a font that is missing on one host
// is an invoice that cannot be rendered at the moment it is due. They are
// //go:embed-ed from internal/pdf/fonts.
//
// License: DejaVu Sans Condensed is under the Bitstream Vera license, which
// permits redistribution and embedding; the full text is committed beside the
// faces in fonts/LICENSE, which is the condition it attaches.
//
// Size: the two subsets gofpdf writes are ~9 KB each, so a one-page invoice is
// ~25 KB rather than the ~1.3 MB the source TTFs would suggest. Measured in the
// M6 spike.

import (
	_ "embed"
	"fmt"

	"github.com/phpdave11/gofpdf"
)

//go:embed fonts/DejaVuSansCondensed.ttf
var regularFont []byte

//go:embed fonts/DejaVuSansCondensed-Bold.ttf
var boldFont []byte

// addFonts registers both faces on the document. gofpdf takes them as bytes, so
// there is no font directory to configure and no lookup that could fail at run
// time on a host without the system fonts installed.
func addFonts(f *gofpdf.Fpdf) error {
	if len(regularFont) == 0 || len(boldFont) == 0 {
		return fmt.Errorf("pdf: the embedded fonts are empty; this binary was built without them")
	}
	f.AddUTF8FontFromBytes(fontFamily, "", regularFont)
	f.AddUTF8FontFromBytes(fontFamily, "B", boldFont)
	// AddUTF8FontFromBytes records a failure on the document rather than
	// returning it, so the error surfaces at Output unless it is checked here,
	// where it names the font.
	if err := f.Error(); err != nil {
		return fmt.Errorf("pdf: load the embedded fonts: %w", err)
	}
	return nil
}
