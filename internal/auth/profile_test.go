package auth

import (
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"strings"
	"testing"
)

func TestProfileDefaultsOff(t *testing.T) {
	s, _, _ := newStore(t)
	toAccounts(t, s)
	id, err := s.CreateUser(bg, "second", "longenough")
	if err != nil {
		t.Fatal(err)
	}
	for _, uid := range []int64{1, id} {
		p, err := s.Profile(bg, uid)
		if err != nil || p.Accounts || p.Link != "" || p.UserID != uid {
			t.Errorf("Profile(%d) = %+v, %v", uid, p, err)
		}
	}
}

func profileRow(t *testing.T, s *Store, id int64) (hash, plain *string) {
	t.Helper()
	if err := s.db.QueryRow(`SELECT profile_link_hash, profile_link_token FROM users WHERE id = ?`, id).Scan(&hash, &plain); err != nil {
		t.Fatal(err)
	}
	return hash, plain
}

func TestProfileLinkLifecycle(t *testing.T) {
	s, _, _ := newStore(t)
	toAccounts(t, s)
	id, err := s.CreateUser(bg, "second", "longenough")
	if err != nil {
		t.Fatal(err)
	}
	tok1, err := s.NewProfileLink(bg, id)
	if err != nil || len(tok1) != 43 {
		t.Fatalf("NewProfileLink = %q, %v", tok1, err)
	}
	if p, ok := s.ProfileByLink(bg, tok1); !ok || p.UserID != id || p.Username != "second" || p.Link != tok1 {
		t.Errorf("ProfileByLink(tok1) = %+v, %v", p, ok)
	}
	if p, err := s.Profile(bg, id); err != nil || p.Link != tok1 {
		t.Errorf("Profile.Link = %q, %v", p.Link, err)
	}
	h, pl := profileRow(t, s, id)
	if h == nil || *h != HashToken(tok1) || pl == nil || *pl != tok1 {
		t.Errorf("stored hash/plain = %v / %v", h, pl)
	}

	tok2, err := s.NewProfileLink(bg, id)
	if err != nil || tok2 == tok1 {
		t.Fatalf("second link = %q, %v", tok2, err)
	}
	if _, ok := s.ProfileByLink(bg, tok1); ok {
		t.Error("the replaced link still works")
	}
	if _, ok := s.ProfileByLink(bg, tok2); !ok {
		t.Error("the new link does not work")
	}

	if err := s.DisableProfileLink(bg, id); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.ProfileByLink(bg, tok2); ok {
		t.Error("the link works after switching off")
	}
	if h, pl := profileRow(t, s, id); h != nil || pl != nil {
		t.Errorf("columns after off = %v / %v, want both NULL", h, pl)
	}
	tok3, err := s.NewProfileLink(bg, id)
	if err != nil {
		t.Fatal(err)
	}
	if tok3 == tok1 || tok3 == tok2 {
		t.Error("a new link repeated an old token")
	}
	for _, old := range []string{tok1, tok2} {
		if _, ok := s.ProfileByLink(bg, old); ok {
			t.Error("an old link came back after off and on")
		}
	}
	if err := s.DeleteUser(bg, id); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.ProfileByLink(bg, tok3); ok {
		t.Error("the link works after the user is deleted")
	}
	if _, err := s.NewProfileLink(bg, id); !errors.Is(err, ErrNoUser) {
		t.Errorf("NewProfileLink of a deleted user = %v", err)
	}
	if err := s.DisableProfileLink(bg, 0); !errors.Is(err, ErrNoUser) {
		t.Errorf("DisableProfileLink(0) = %v", err)
	}
}

func TestProfileByLinkIsConstantTimeAndHashed(t *testing.T) {
	s, _, _ := newStore(t)
	toAccounts(t, s)
	id, err := s.CreateUser(bg, "second", "longenough")
	if err != nil {
		t.Fatal(err)
	}
	tok, err := s.NewProfileLink(bg, id)
	if err != nil {
		t.Fatal(err)
	}
	last := tok[len(tok)-1]
	other := byte('A')
	if last == other {
		other = 'B'
	}
	for _, bad := range []string{"", tok[:42], tok + "A", tok[:42] + string(other), strings.ToUpper(tok)} {
		if _, ok := s.ProfileByLink(bg, bad); ok && bad != tok {
			t.Errorf("ProfileByLink(%q) matched", bad)
		}
	}
	// the hash matches but the stored plain differs: refused by the second check
	if _, err := s.db.Exec(`UPDATE users SET profile_link_token = ? WHERE id = ?`, tok[:42]+string(other), id); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.ProfileByLink(bg, tok); ok {
		t.Error("a row whose plain differs from the presented token matched")
	}
	// a closed database answers false without a panic, and no query is made
	// for a wrong length
	s.db.Close()
	for _, bad := range []string{"", "short", tok} {
		if _, ok := s.ProfileByLink(bg, bad); ok {
			t.Errorf("ProfileByLink(%q) on a closed db = true", bad)
		}
	}

	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "profile.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	var src string
	ast.Inspect(f, func(n ast.Node) bool {
		if fn, ok := n.(*ast.FuncDecl); ok && fn.Name.Name == "ProfileByLink" {
			var b strings.Builder
			ast.Inspect(fn.Body, func(m ast.Node) bool {
				if sel, ok := m.(*ast.SelectorExpr); ok {
					if x, ok := sel.X.(*ast.Ident); ok {
						b.WriteString(x.Name + "." + sel.Sel.Name + " ")
					}
				}
				return true
			})
			src = b.String()
		}
		return true
	})
	if !strings.Contains(src, "subtle.ConstantTimeCompare") || strings.Contains(src, "strings.EqualFold") {
		t.Errorf("ProfileByLink does not use subtle.ConstantTimeCompare: %s", src)
	}
}

func TestProfileByUsername(t *testing.T) {
	s, _, _ := newStore(t)
	toAccounts(t, s)
	for _, n := range []string{"admin", "ADMIN", "Admin"} {
		if p, err := s.ProfileByUsername(bg, n); err != nil || p.UserID != 1 || p.Username != "Admin" {
			t.Errorf("ProfileByUsername(%q) = %+v, %v", n, p, err)
		}
	}
	for _, n := range []string{"nobody", "../x", "", "ad", "admin "} {
		if _, err := s.ProfileByUsername(bg, n); !errors.Is(err, ErrNoUser) {
			t.Errorf("ProfileByUsername(%q) = %v, want ErrNoUser", n, err)
		}
	}
	// a user without a username (Open mode) never matches
	if _, err := s.db.Exec(`UPDATE users SET username = NULL WHERE id = 1`); err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"", "admin"} {
		if _, err := s.ProfileByUsername(bg, n); !errors.Is(err, ErrNoUser) {
			t.Errorf("nameless user matched %q: %v", n, err)
		}
	}
	if p, err := s.Profile(bg, 1); err != nil || p.Username != "" {
		t.Errorf("Profile of a nameless user = %+v, %v", p, err)
	}
}

func TestSetProfileAccounts(t *testing.T) {
	s, _, _ := newStore(t)
	toAccounts(t, s)
	id, err := s.CreateUser(bg, "second", "longenough")
	if err != nil {
		t.Fatal(err)
	}
	for _, on := range []bool{true, false} {
		if err := s.SetProfileAccounts(bg, id, on); err != nil {
			t.Fatal(err)
		}
		if p, err := s.Profile(bg, id); err != nil || p.Accounts != on {
			t.Errorf("Accounts = %v, %v; want %v", p.Accounts, err, on)
		}
	}
	for _, uid := range []int64{0, -1, 99} {
		if err := s.SetProfileAccounts(bg, uid, true); !errors.Is(err, ErrNoUser) {
			t.Errorf("SetProfileAccounts(%d) = %v", uid, err)
		}
		if _, err := s.Profile(bg, uid); !errors.Is(err, ErrNoUser) {
			t.Errorf("Profile(%d) = %v", uid, err)
		}
	}
}

// TestProfileLinkSurvivesModeSwitches: an ordinary access-mode switch keeps
// the owner's profile link (docs/usage.md: the link works in every mode),
// including Reset as the undo of a failed switch; only ResetAccess (the
// reset variable) revokes links.
func TestProfileLinkSurvivesModeSwitches(t *testing.T) {
	s, _, _ := newStore(t)
	tok, err := s.NewProfileLink(bg, OwnerID)
	if err != nil {
		t.Fatal(err)
	}
	const pw = "a long password"
	steps := []struct {
		name string
		do   func() error
	}{
		{"Open to Password", func() error { return s.EnablePassword(bg, pw) }},
		{"Password to Open", func() error { return s.Disable(bg, pw) }},
		{"Open to Accounts", func() error { return s.EnableAccounts(bg, "Admin", adminPW, "") }},
		{"Accounts to Password", func() error { return s.DisableAccounts(bg, adminPW, ModePassword, "") }},
		{"Password to Accounts", func() error { return s.EnableAccounts(bg, "Admin", adminPW, "") }},
		{"Accounts to Open", func() error { return s.DisableAccounts(bg, adminPW, ModeOpen, "") }},
		{"Open to Accounts again", func() error { return s.EnableAccounts(bg, "Admin", adminPW, "") }},
		{"Accounts to Open via Disable", func() error { return s.Disable(bg, adminPW) }},
		{"Reset (undo of a failed switch)", func() error { return s.Reset(bg) }},
	}
	for _, st := range steps {
		if err := st.do(); err != nil {
			t.Fatalf("%s: %v", st.name, err)
		}
		if p, ok := s.ProfileByLink(bg, tok); !ok || p.UserID != OwnerID {
			t.Fatalf("%s: link lost (%+v, %v)", st.name, p, ok)
		}
		if p, err := s.Profile(bg, OwnerID); err != nil || p.Link != tok {
			t.Fatalf("%s: Profile.Link = %q, %v", st.name, p.Link, err)
		}
	}
}

// TestResetAccessClearsProfileLinks: the reset variable (lockout recovery)
// revokes every user's link; the profile switches stay.
func TestResetAccessClearsProfileLinks(t *testing.T) {
	s, _, _ := newStore(t)
	toAccounts(t, s)
	id, err := s.CreateUser(bg, "second", "longenough")
	if err != nil {
		t.Fatal(err)
	}
	var toks []string
	for _, uid := range []int64{1, id} {
		tok, err := s.NewProfileLink(bg, uid)
		if err != nil {
			t.Fatal(err)
		}
		toks = append(toks, tok)
		if err := s.SetProfileAccounts(bg, uid, true); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.ResetAccess(bg); err != nil {
		t.Fatal(err)
	}
	if m := modeOf(t, s); m != ModeOpen {
		t.Errorf("mode after ResetAccess = %q", m)
	}
	for i, tok := range toks {
		if _, ok := s.ProfileByLink(bg, tok); ok {
			t.Errorf("link %d survived ResetAccess", i)
		}
	}
	for _, uid := range []int64{1, id} {
		if p, err := s.Profile(bg, uid); err != nil || !p.Accounts || p.Link != "" {
			t.Errorf("after ResetAccess Profile(%d) = %+v, %v", uid, p, err)
		}
	}
}
