package money

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// TestNoFloatInTheMoneyAndInvoicePackages is non-negotiable 2 enforced
// mechanically. A float in
// a money path is a blocking review finding, and a review is only a safeguard if
// someone remembers to look; this test reads the package's own source and fails
// on the tokens.
//
// It scans every .go file in the packages that touch money, test files included,
// because a float that only appears in a test is still a float someone will copy.
// Comment lines are skipped (prose about the rule is not arithmetic), and the pattern
// is assembled from pieces so this file does not match itself.
//
// The package list is the claim. The M9 review's N1 found that banking.go*s own comment
// said this test covered it while the glob was only "." and "../invoice", so the safety
// net the comment promised did not span the packages that parse statement amounts. It
// does now, and the packages that legitimately use float64 for glyph geometry are
// excluded by name with the reason: geometry is not money, and a scan that cannot tell
// them apart would be turned off within a week.
func TestNoFloatInTheMoneyAndInvoicePackages(t *testing.T) {
	// Both packages compute money: internal/invoice multiplies quantities by
	// prices and sums totals, so a float there is the same blocking finding as
	// one in internal/money.
	banned := regexp.MustCompile("float" + `32|float` + `64|strconv\.Parse` + `Float|math\.Round`)
	// Every package that computes or parses a money amount. internal/banking and
	// internal/store are here because they parse and persist amounts; internal/web is
	// here because it parses form input.
	//
	// internal/banking's *pdfdoc.go*, *pdfwrite.go* and *fixture_pdf.go* are excluded by
	// the allow-list below: their float64 is a glyph coordinate, and money never touches
	// it (amounts are parsed from digits into money.Cents). internal/pdf is not scanned
	// at all for the same reason — its float64 is a point size or a page coordinate, and
	// the amounts it prints arrive as money.Cents. internal/web's humanBytes is the one
	// exception and is listed by name.
	checked := 0
	for _, dir := range []string{".", "../invoice", "../banking", "../store", "../web"} {
		paths, err := filepath.Glob(filepath.Join(dir, "*.go"))
		if err != nil {
			t.Fatalf("glob in %s: %v", dir, err)
		}
		if len(paths) == 0 {
			t.Fatalf("no source files found in %s — the test is not looking at the package", dir)
		}
		for _, path := range paths {
			if geometryFiles[filepath.Base(path)] {
				continue
			}
			src, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("read %s: %v", path, err)
			}
			checked++
			for i, line := range strings.Split(string(src), "\n") {
				code := strings.TrimSpace(line)
				if code == "" || strings.HasPrefix(code, "//") {
					continue
				}
				if banned.MatchString(code) {
					t.Errorf("%s:%d uses a float in a money path: %s", path, i+1, code)
				}
			}
		}
	}
	t.Logf("scanned %d files for float tokens", checked)
}

// geometryFiles are the files whose float64 is a drawn coordinate, not an amount. The
// list is by name and short on purpose: adding a file here is a claim that it does no
// money arithmetic, and that claim is what a reviewer checks.
var geometryFiles = map[string]bool{
	"pdfdoc.go":           true, // glyph positions and column edges
	"pdfwrite.go":         true, // glyph placement when generating a fixture
	"fixture_pdf.go":      true, // fixture layout
	"invoice_document.go": true, // humanBytes: a file size, never an amount
}
