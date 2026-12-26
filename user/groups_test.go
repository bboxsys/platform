package user

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/jwt/v2"
	"github.com/nats-io/nkeys"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCleanGroups(t *testing.T) {
	many := make([]string, 0, MaxGroups+3)
	many = append(many, "", "g00") // neither an empty name nor a repeat counts
	for i := range MaxGroups + 1 {
		many = append(many, fmt.Sprintf("g%02d", i))
	}
	longest := strings.Repeat("x", MaxGroupBytes)
	for _, c := range []struct {
		name     string
		in, want []string
	}{
		{"none", nil, nil},
		{"an empty list", []string{}, nil},
		{"as written", []string{"family", "Freedom Admins", "familia-ñ"}, []string{"family", "Freedom Admins", "familia-ñ"}},
		{"trimmed", []string{" family\t", "\nstaff "}, []string{"family", "staff"}},
		{"empty names", []string{"", "  ", "family"}, []string{"family"}},
		{"nothing left", []string{"", " "}, nil},
		{"repeats, the first wins", []string{"b", "a", " b ", "a", "c"}, []string{"b", "a", "c"}},
		{"case is kept apart", []string{"Family", "family"}, []string{"Family", "family"}},
		{"the longest name", []string{longest, longest + "x"}, []string{longest}},
		{"length is of the trimmed name", []string{" " + longest + " "}, []string{longest}},
		{"length is in bytes", []string{strings.Repeat("ñ", MaxGroupBytes/2+1), "family"}, []string{"family"}},
		{"not printable", []string{"a\x00b", "a\nb", "a\u200bb", "family"}, []string{"family"}},
		{"not UTF-8", []string{"a\xffb", "a\ufffdb", "family"}, []string{"family"}},
		{"too many", many, many[2 : 2+MaxGroups]},
	} {
		t.Run(c.name, func(t *testing.T) {
			in := append([]string(nil), c.in...)
			got := CleanGroups(c.in)
			assert.Equal(t, c.want, got)
			assert.LessOrEqual(t, len(got), MaxGroups)
			assert.Equal(t, in, append([]string(nil), c.in...), "the argument is unchanged")
			assert.Equal(t, got, CleanGroups(got), "clean groups stay as they are")
		})
	}
}

// TestNoTokenCarriesTheGroups: every JWT made for a user has the same
// claims with groups as without them.
func TestNoTokenCarriesTheGroups(t *testing.T) {
	kp, err := nkeys.CreateAccount()
	require.NoError(t, err)
	u, err := NewOAuthUser(&OAuthUserConfig{Email: "pat@example.com", AccountID: "ACC", Roles: []string{RoleUser}, Groups: []string{" kin-group ", "kin-group"}}, kp)
	require.NoError(t, err)
	require.Equal(t, []string{"kin-group"}, u.Groups)

	expires := time.Now().Add(time.Hour)
	for name, mint := range map[string]func(u *User) (string, error){
		"MintToken":  func(u *User) (string, error) { return u.MintToken(kp, time.Until(expires)) },
		"IssueToken": func(u *User) (string, error) { return u.IssueToken(kp, nil, expires) },
		"Reissue": func(u *User) (string, error) {
			if err := u.Reissue(kp); err != nil {
				return "", err
			}
			return u.Claims.Encode(kp)
		},
		"NewUserToken": func(u *User) (string, error) {
			tok, err := NewUserToken(u, 60, kp)
			return tok.Token, err
		},
	} {
		t.Run(name, func(t *testing.T) {
			claimsOf := func(groups []string) *jwt.UserClaims {
				copied := *u
				claims := *u.Claims
				copied.Claims, copied.Groups = &claims, groups
				tok, err := mint(&copied)
				require.NoError(t, err)
				payload, err := base64.RawURLEncoding.DecodeString(strings.Split(tok, ".")[1])
				require.NoError(t, err)
				assert.NotContains(t, string(payload), "group")
				c, err := jwt.DecodeUserClaims(tok)
				require.NoError(t, err)
				// What differs between any two tokens.
				c.ID, c.IssuedAt, c.Expires = "", 0, 0
				return c
			}
			assert.Equal(t, claimsOf(nil), claimsOf(u.Groups))
		})
	}
}

// TestUserWithoutGroupsReads: a record of an earlier version has none, and
// a user with none writes no field.
func TestUserWithoutGroupsReads(t *testing.T) {
	var u User
	require.NoError(t, json.Unmarshal([]byte(`{"id":"ACC:pat@example.com","email":"pat@example.com"}`), &u))
	assert.Nil(t, u.Groups)
	raw, err := json.Marshal(u)
	require.NoError(t, err)
	assert.NotContains(t, string(raw), `"groups"`)
}
