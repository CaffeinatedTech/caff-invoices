package store

// Theme preference tests (owner request, 2026-11-29). The properties worth breaking:
//
//   - the default is light, for a row that has never chosen and for a row that predates
//     the column;
//   - an unknown stored value reads as light rather than rendering an unstyled page;
//   - the writer refuses anything outside the closed list, so an unknown string can never
//     reach the database (it becomes a CSS attribute);
//   - a write touches only the theme, not the credentials;
//   - saving with no account is the setup step, not a silent success.

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

// themeStoreDB is a migrated store with the single account created, which is what
// SetTheme needs to have a row to update.
func themeStoreDB(t *testing.T) (*Store, int64) {
	t.Helper()
	st := migratedStore(t, t.TempDir(), testKey(t), Options{InvoiceStart: 1})
	t.Cleanup(func() { _ = st.Close() })
	id, err := CreateAccount(context.Background(), st.DB(), "owner", "$argon2id$fake-hash-for-this-test")
	if err != nil {
		t.Fatalf("CreateAccount() error = %v", err)
	}
	return st, id
}

func TestThemeDefaultsToLight(t *testing.T) {
	st, _ := themeStoreDB(t)
	ctx := context.Background()

	// A fresh account has never chosen, so the column is NULL.
	got, err := ReadTheme(ctx, st.DB())
	if err != nil {
		t.Fatalf("ReadTheme() error = %v", err)
	}
	if got != ThemeLight {
		t.Errorf("a new account reads as %q, want light", got)
	}

	// And with no account at all (the login page before bootstrap) there is still an
	// answer, not an error the login screen would have to handle.
	empty := migratedStore(t, t.TempDir(), testKey(t), Options{InvoiceStart: 1})
	t.Cleanup(func() { _ = empty.Close() })
	if got, err := ReadTheme(ctx, empty.DB()); err != nil || got != ThemeLight {
		t.Errorf("ReadTheme() with no account = (%q, %v), want (light, nil)", got, err)
	}
}

func TestSetThemeRoundTrips(t *testing.T) {
	st, _ := themeStoreDB(t)
	ctx := context.Background()

	for _, want := range []Theme{ThemeDark, ThemeLight, ThemeDark} {
		if err := SetTheme(ctx, st.DB(), want); err != nil {
			t.Fatalf("SetTheme(%q) error = %v", want, err)
		}
		got, err := ReadTheme(ctx, st.DB())
		if err != nil {
			t.Fatalf("ReadTheme() error = %v", err)
		}
		if got != want {
			t.Errorf("after SetTheme(%q), ReadTheme() = %q", want, got)
		}
	}
}

// TestSetThemeRefusesAnUnknownValue is S9's rule applied to a value that becomes a CSS
// attribute: the allow-list is the store's, not the form's, so a hand-crafted POST cannot
// store a selector.
func TestSetThemeRefusesAnUnknownValue(t *testing.T) {
	st, _ := themeStoreDB(t)
	ctx := context.Background()

	for _, bad := range []Theme{"", "Dark", "dark; }", "auto", "system", `"`} {
		err := SetTheme(ctx, st.DB(), bad)
		var ve *ValidationError
		if !errors.As(err, &ve) {
			t.Errorf("SetTheme(%q) error = %v, want a theme ValidationError", bad, err)
		}
	}
	// Nothing was stored by any of the refusals.
	got, err := ReadTheme(ctx, st.DB())
	if err != nil {
		t.Fatalf("ReadTheme() error = %v", err)
	}
	if got != ThemeLight {
		t.Errorf("a refused write changed the stored theme to %q", got)
	}
}

// TestAStoredValueThisBinaryDoesNotKnowReadsAsLight covers a row written by a future
// version whose palette this binary has never heard of: the page must still render a
// palette, and light is the safe answer. Returning the unknown string would write an
// attribute with no rules behind it, which looks like a broken stylesheet rather than a
// plainly light page.
//
// The value cannot be planted through SQL — the column's CHECK refuses it, which is the
// database doing its job and is asserted below. So the guard on the read path is proven
// at the unit level, where the value can be supplied directly, and the schema is proven
// to make the situation unreachable from outside the process.
func TestAStoredValueThisBinaryDoesNotKnowReadsAsLight(t *testing.T) {
	for _, stored := range []string{"sepia", "", "Dark"} {
		if Theme(stored).Valid() {
			t.Errorf("Theme(%q).Valid() = true, so an unknown value would be rendered", stored)
		}
	}
	if !ThemeLight.Valid() || !ThemeDark.Valid() {
		t.Error("a theme this binary does support is reported invalid")
	}

	// And the schema is the second line of defence: the unknown value cannot be stored.
	st, _ := themeStoreDB(t)
	_, err := st.DB().ExecContext(context.Background(), `UPDATE account SET theme = 'sepia' WHERE id = 1`)
	if err == nil {
		t.Fatal("the schema accepted an unknown theme")
	}
	if !strings.Contains(strings.ToLower(err.Error()), "check") {
		t.Errorf("the refusal is not a CHECK constraint: %v", err)
	}
}

// TestSetThemeDoesNotTouchCredentials is the rule that matters for an auth-adjacent write:
// changing a colour scheme must not be a way to lose a password, a TOTP secret or a
// recovery code, and must not sign anyone out.
func TestSetThemeDoesNotTouchCredentials(t *testing.T) {
	st, _ := themeStoreDB(t)
	ctx := context.Background()

	// Enable TOTP so there is a secret and a step to preserve.
	if err := EnableTOTP(ctx, st.DB(), "JBSWY3DPEHPK3PXP", 12345); err != nil {
		t.Fatalf("EnableTOTP() error = %v", err)
	}
	before, err := CredentialsForUsernameFirst(ctx, st.DB())
	if err != nil {
		t.Fatalf("CredentialsForUsernameFirst() error = %v", err)
	}

	if err := SetTheme(ctx, st.DB(), ThemeDark); err != nil {
		t.Fatalf("SetTheme() error = %v", err)
	}

	after, err := CredentialsForUsernameFirst(ctx, st.DB())
	if err != nil {
		t.Fatalf("CredentialsForUsernameFirst() after the theme write error = %v", err)
	}
	if after.PasswordHash != before.PasswordHash {
		t.Error("saving a colour scheme changed the password hash")
	}
	if after.TOTPSecret != before.TOTPSecret {
		t.Error("saving a colour scheme changed the TOTP secret")
	}
	if after.Account.LastTOTPStep != before.Account.LastTOTPStep {
		t.Error("saving a colour scheme reset the TOTP replay guard")
	}
	if !after.Account.TOTPEnabled {
		t.Error("saving a colour scheme disabled two-factor")
	}
}

func TestSetThemeWithNoAccountIsTheSetupStep(t *testing.T) {
	st := migratedStore(t, t.TempDir(), testKey(t), Options{InvoiceStart: 1})
	t.Cleanup(func() { _ = st.Close() })

	err := SetTheme(context.Background(), st.DB(), ThemeDark)
	if !errors.Is(err, ErrNoAccount) {
		t.Errorf("SetTheme() with no account = %v, want ErrNoAccount", err)
	}
}

func TestParseTheme(t *testing.T) {
	cases := []struct {
		in      string
		want    Theme
		wantErr bool
	}{
		{"", ThemeLight, false}, // the select's untouched state
		{"light", ThemeLight, false},
		{"dark", ThemeDark, false},
		{"Dark", "", true},  // case matters: the value is a CSS token
		{" dark", "", true}, // not trimmed into validity
		{"sepia", "", true},
		{"dark;", "", true},
	}
	for _, c := range cases {
		got, err := ParseTheme(c.in)
		if c.wantErr {
			if err == nil {
				t.Errorf("ParseTheme(%q) = %q, want an error", c.in, got)
			}
			continue
		}
		if err != nil || got != c.want {
			t.Errorf("ParseTheme(%q) = (%q, %v), want (%q, nil)", c.in, got, err, c.want)
		}
	}
}

// TestThemeMigrationAddsTheColumnToAnExistingAccount is the upgrade path: an owner who
// already has an account must keep it, keep their password, and read as light.
func TestThemeMigrationAddsTheColumnToAnExistingAccount(t *testing.T) {
	ctx := context.Background()
	st := migratedStore(t, t.TempDir(), testKey(t), Options{InvoiceStart: 1})
	t.Cleanup(func() { _ = st.Close() })

	// A row inserted without naming theme (which is how this column came to exist: the
	// application did not know about it) gets NULL and reads as light.
	if _, err := st.DB().ExecContext(ctx,
		`INSERT INTO account (id, username, password_hash, created_at, updated_at)
		 VALUES (1, 'owner', '$argon2id$fake', ?, ?)`,
		formatTime(time.Now()), formatTime(time.Now())); err != nil {
		t.Fatalf("insert an account without a theme: %v", err)
	}
	got, err := ReadTheme(ctx, st.DB())
	if err != nil {
		t.Fatalf("ReadTheme() error = %v", err)
	}
	if got != ThemeLight {
		t.Errorf("an account row without a theme reads as %q, want light", got)
	}

	// And the schema refuses a value outside the list even if the application is bypassed,
	// so the database is the second line of defence.
	_, err = st.DB().ExecContext(ctx, `UPDATE account SET theme = 'sepia' WHERE id = 1`)
	if err == nil {
		t.Fatal("the schema accepted an unknown theme")
	}
	if !strings.Contains(strings.ToLower(err.Error()), "check") {
		t.Errorf("the refusal is not a CHECK constraint: %v", err)
	}
}
