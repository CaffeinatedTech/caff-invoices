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
// It scans every .go file in this directory, test files included, because a
// float that only appears in a test is still a float someone will copy. Comment
// lines are skipped (prose about the rule is not arithmetic), and the pattern is
// assembled from pieces so this file does not match itself.
func TestNoFloatInTheMoneyAndInvoicePackages(t *testing.T) {
	// Both packages compute money: internal/invoice multiplies quantities by
	// prices and sums totals, so a float there is the same blocking finding as
	// one in internal/money.
	banned := regexp.MustCompile("float" + `32|float` + `64|strconv\.Parse` + `Float|math\.Round`)
	checked := 0
	for _, dir := range []string{".", "../invoice"} {
		paths, err := filepath.Glob(filepath.Join(dir, "*.go"))
		if err != nil {
			t.Fatalf("glob in %s: %v", dir, err)
		}
		if len(paths) == 0 {
			t.Fatalf("no source files found in %s — the test is not looking at the package", dir)
		}
		for _, path := range paths {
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
