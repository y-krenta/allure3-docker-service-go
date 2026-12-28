package auth

import (
	"encoding/json/v2"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"go.etcd.io/bbolt"
	"golang.org/x/crypto/bcrypt"
)

// TestChangePasswordLength checks the byte limit and preserves the account on rejection.
func TestChangePasswordLength(t *testing.T) {
	users := openStoredUsers(t, filepath.Join(t.TempDir(), "users.db"))
	require.NoError(t, users.BootstrapAdmin("alice", "original"))
	before, found, err := users.storedUserByName("alice")
	require.NoError(t, err)
	require.True(t, found)
	limit := strings.Repeat("я", 36)

	for _, tc := range []struct {
		name     string
		password string
	}{
		{"empty", ""},
		{"73 bytes", limit + "a"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := users.ChangePassword("alice", "original", tc.password)
			require.ErrorIs(t, err, ErrInvalidNewPassword)
			after, found, err := users.storedUserByName("alice")
			require.NoError(t, err)
			require.True(t, found)
			require.Equal(t, before, after)
		})
	}

	require.NoError(t, users.ChangePassword("alice", "original", limit))
	_, version, ok := users.Authenticate("alice", limit)
	require.True(t, ok)
	require.Equal(t, before.AuthVersion+1, version)
}

// TestChangePasswordMalformedHash checks that an unreadable hash remains a storage error.
func TestChangePasswordMalformedHash(t *testing.T) {
	users := openStoredUsers(t, filepath.Join(t.TempDir(), "users.db"))
	account := storedUser{Role: RoleAdmin, PasswordHash: "broken", AuthVersion: 3}
	data, err := json.Marshal(account)
	require.NoError(t, err)
	require.NoError(t, users.db.Update(func(tx *bbolt.Tx) error {
		return tx.Bucket(usersBucket).Put([]byte("alice"), data)
	}))

	err = users.ChangePassword("alice", "original", "replacement")
	require.NotErrorIs(t, err, ErrInvalidCredentials)
	require.ErrorIs(t, err, bcrypt.ErrHashTooShort)
	after, found, err := users.storedUserByName("alice")
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, account, after)
}
