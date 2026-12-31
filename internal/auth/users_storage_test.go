package auth

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/bcrypt"
)

func openStoredUsers(t *testing.T, path string) *Users {
	t.Helper()
	users, err := OpenUsers(path, time.Second)
	require.NoError(t, err)
	t.Cleanup(func() { _ = users.Close() })
	return users
}

// TestAuthenticateReturnsCurrentVersion checks the role and version returned
// for valid credentials before and after a password change.
func TestAuthenticateReturnsCurrentVersion(t *testing.T) {
	users := openStoredUsers(t, filepath.Join(t.TempDir(), "users.db"))
	require.NoError(t, users.BootstrapAdmin("alice", "original-password"))
	role, version, ok := users.Authenticate("alice", "original-password")
	require.True(t, ok)
	assert.Equal(t, RoleAdmin, role)
	assert.Equal(t, uint64(1), version)

	require.NoError(t, users.ChangePassword("alice", "original-password", "new-password"))
	role, version, ok = users.Authenticate("alice", "original-password")
	assert.False(t, ok)
	assert.Empty(t, role)
	assert.Zero(t, version)

	role, version, ok = users.Authenticate("alice", "new-password")
	require.True(t, ok)
	assert.Equal(t, RoleAdmin, role)
	assert.Equal(t, uint64(2), version)
}

// TestChangePasswordPersistsVersion checks that only a successful password
// change replaces the credentials and advances the stored account version.
func TestChangePasswordPersistsVersion(t *testing.T) {
	path := filepath.Join(t.TempDir(), "users.db")
	users := openStoredUsers(t, path)
	require.NoError(t, users.BootstrapAdmin("alice", "original-password"))
	before, found, err := users.storedUserByName("alice")
	require.NoError(t, err)
	require.True(t, found)

	require.Error(t, users.ChangePassword("alice", "wrong-password", "replacement-password"))
	afterFailure, found, err := users.storedUserByName("alice")
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, before, afterFailure)

	require.NoError(t, users.ChangePassword("alice", "original-password", "replacement-password"))
	require.NoError(t, users.Close())
	reopened := openStoredUsers(t, path)
	role, ok := reopened.Check("alice", "replacement-password")
	require.True(t, ok)
	assert.Equal(t, RoleAdmin, role)
	_, ok = reopened.Check("alice", "original-password")
	assert.False(t, ok)
	after, found, err := reopened.storedUserByName("alice")
	require.NoError(t, err)
	require.True(t, found)
	assert.Equal(t, before.AuthVersion+1, after.AuthVersion)
}

// TestStoredAdminSurvivesReopening checks that an initialized admin can log
// in after reopening the database and that the file contains no plain password.
func TestStoredAdminSurvivesReopening(t *testing.T) {
	path := filepath.Join(t.TempDir(), ".auth", "users.db")
	password := "initial-admin-password-for-storage-test"
	users := openStoredUsers(t, path)
	require.NoError(t, users.BootstrapAdmin("admin", password))
	require.NoError(t, users.Close())

	contents, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.NotContains(t, string(contents), password)

	users = openStoredUsers(t, path)
	role, ok := users.Check("admin", password)
	assert.True(t, ok)
	assert.Equal(t, RoleAdmin, role)

	role, ok = users.Check("admin", "wrong-password")
	assert.False(t, ok)
	assert.Empty(t, role)
}

// TestStoredViewerSurvivesReopening checks that a viewer added to a database
// can log in after the database is reopened.
func TestStoredViewerSurvivesReopening(t *testing.T) {
	path := filepath.Join(t.TempDir(), "users.db")
	users := openStoredUsers(t, path)
	require.NoError(t, users.Add("reader", "viewer-password", RoleViewer))
	require.NoError(t, users.Close())

	reopened := openStoredUsers(t, path)
	role, ok := reopened.Check("reader", "viewer-password")
	require.True(t, ok, "stored viewer should be able to log in")
	assert.Equal(t, RoleViewer, role)
}

// TestAddPreservesStoredViewerPassword checks that repeated startup with a
// different configured password preserves the viewer's saved credentials.
func TestAddPreservesStoredViewerPassword(t *testing.T) {
	path := filepath.Join(t.TempDir(), "users.db")
	users := openStoredUsers(t, path)
	require.NoError(t, users.Add("bob", "original-password", RoleViewer))
	require.NoError(t, users.Close())

	reopened := openStoredUsers(t, path)
	require.NoError(t, reopened.Add("bob", "replacement-password", RoleViewer))
	role, ok := reopened.Check("bob", "original-password")
	assert.True(t, ok, "the original password must still work")
	assert.Equal(t, RoleViewer, role)
	_, ok = reopened.Check("bob", "replacement-password")
	assert.False(t, ok)
}

// TestAddRejectsStoredRoleConflict checks that adding a viewer under an admin's
// login returns an error and preserves the admin's credentials and role.
func TestAddRejectsStoredRoleConflict(t *testing.T) {
	path := filepath.Join(t.TempDir(), "users.db")
	users := openStoredUsers(t, path)
	require.NoError(t, users.BootstrapAdmin("alice", "admin-password"))
	assert.Error(t, users.Add("alice", "viewer-password", RoleViewer))
	require.NoError(t, users.Close())

	reopened := openStoredUsers(t, path)
	role, ok := reopened.Check("alice", "admin-password")
	require.True(t, ok)
	assert.Equal(t, RoleAdmin, role)
	_, ok = reopened.Check("alice", "viewer-password")
	assert.False(t, ok)
}

// TestStoredRoleSurvivesReopening checks that Role finds the saved admin by login.
func TestStoredRoleSurvivesReopening(t *testing.T) {
	path := filepath.Join(t.TempDir(), "users.db")
	users := openStoredUsers(t, path)
	require.NoError(t, users.BootstrapAdmin("alice", "initial-password"))
	require.NoError(t, users.Close())

	reopened := openStoredUsers(t, path)
	role, found := reopened.Role("alice")
	assert.True(t, found)
	assert.Equal(t, RoleAdmin, role)
}

// TestBootstrapAdminPreservesExistingAccount checks that later startup
// configuration cannot replace an existing admin or create a second one.
func TestBootstrapAdminPreservesExistingAccount(t *testing.T) {
	tests := []struct {
		name     string
		username string
		password string
	}{
		{"different initial password", "admin", "replacement-password"},
		{"different initial username", "replacement-admin", "replacement-password"},
		{"initial credentials removed", "", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "users.db")
			users := openStoredUsers(t, path)
			require.NoError(t, users.BootstrapAdmin("admin", "original-password"))
			require.NoError(t, users.Close())

			users = openStoredUsers(t, path)
			require.NoError(t, users.BootstrapAdmin(tt.username, tt.password))
			require.NoError(t, users.Close())

			users = openStoredUsers(t, path)
			role, ok := users.Check("admin", "original-password")
			assert.True(t, ok)
			assert.Equal(t, RoleAdmin, role)

			role, ok = users.Check("admin", "replacement-password")
			assert.False(t, ok)
			assert.Empty(t, role)

			role, ok = users.Role("replacement-admin")
			assert.False(t, ok)
			assert.Empty(t, role)
		})
	}
}

// TestBootstrapAdminAcceptsConfiguredHash checks that a bcrypt hash supplied
// at initialization survives reopening and accepts only the original password.
func TestBootstrapAdminAcceptsConfiguredHash(t *testing.T) {
	path := filepath.Join(t.TempDir(), "users.db")
	hash, err := bcrypt.GenerateFromPassword([]byte("admin-password"), bcrypt.MinCost)
	require.NoError(t, err)
	users := openStoredUsers(t, path)
	require.NoError(t, users.BootstrapAdmin("admin", string(hash)))
	require.NoError(t, users.Close())

	users = openStoredUsers(t, path)
	role, ok := users.Check("admin", "admin-password")
	assert.True(t, ok)
	assert.Equal(t, RoleAdmin, role)

	role, ok = users.Check("admin", string(hash))
	assert.False(t, ok)
	assert.Empty(t, role)
}

// TestBootstrapAdminRequiresInitialCredentials checks that an empty database
// cannot be initialized without an admin name and a usable password.
func TestBootstrapAdminRequiresInitialCredentials(t *testing.T) {
	tests := []struct {
		name     string
		username string
		password string
	}{
		{"missing name", "", "admin-password"},
		{"missing password", "admin", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "users.db")
			users := openStoredUsers(t, path)
			require.Error(t, users.BootstrapAdmin(tt.username, tt.password))
			require.NoError(t, users.Close())

			users = openStoredUsers(t, path)
			require.NoError(t, users.BootstrapAdmin("admin", "valid-password"))
			role, ok := users.Check("admin", "valid-password")
			assert.True(t, ok)
			assert.Equal(t, RoleAdmin, role)
		})
	}
}

// TestRoleAndVersion checks the account state used to validate signed tokens.
func TestRoleAndVersion(t *testing.T) {
	memory := newTestUsers(t)
	stored := openStoredUsers(t, filepath.Join(t.TempDir(), "users.db"))
	for name, users := range map[string]*Users{"memory": memory, "stored": stored} {
		t.Run(name, func(t *testing.T) {
			require.NoError(t, users.Add("alice", "original-password", RoleViewer))
			role, version, ok := users.RoleAndVersion("alice")
			require.True(t, ok)
			assert.Equal(t, RoleViewer, role)
			assert.Equal(t, uint64(1), version)

			role, version, ok = users.RoleAndVersion("missing")
			assert.False(t, ok)
			assert.Empty(t, role)
			assert.Zero(t, version)
		})
	}

	require.NoError(t, stored.ChangePassword("alice", "original-password", "new-password"))
	role, version, ok := stored.RoleAndVersion("alice")
	require.True(t, ok)
	assert.Equal(t, RoleViewer, role)
	assert.Equal(t, uint64(2), version)
}

// TestChangePasswordInvalidCredentials distinguishes rejected credentials from storage failures.
func TestChangePasswordInvalidCredentials(t *testing.T) {
	users := openStoredUsers(t, filepath.Join(t.TempDir(), "users.db"))
	require.NoError(t, users.BootstrapAdmin("alice", "original-password"))

	assert.ErrorIs(t, users.ChangePassword("alice", "wrong-password", "replacement"), ErrInvalidCredentials)
	assert.ErrorIs(t, users.ChangePassword("missing", "original-password", "replacement"), ErrInvalidCredentials)

	require.NoError(t, users.Close())
	err := users.ChangePassword("alice", "original-password", "replacement")
	require.Error(t, err)
	assert.NotErrorIs(t, err, ErrInvalidCredentials)
}
