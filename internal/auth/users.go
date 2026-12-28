package auth

import (
	"crypto/rand"
	"encoding/json/v2"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"go.etcd.io/bbolt"
	"golang.org/x/crypto/bcrypt"
)

// ErrInvalidCredentials indicates an unknown user or an incorrect password.
var ErrInvalidCredentials = errors.New("invalid credentials")

// ErrInvalidNewPassword indicates an empty password or one exceeding bcrypt's limit.
var ErrInvalidNewPassword = errors.New("invalid new password")

// user is one account as Users keeps it: never the password, only its hash.
type user struct {
	role Role
	hash []byte
}

// Users checks login credentials using accounts held in memory by [NewUsers]
// or stored in the database opened by [OpenUsers].
type Users struct {
	db     *bbolt.DB
	byName map[string]user
	dummy  []byte
}

type storedUser struct {
	Role         Role   `json:"role"`
	PasswordHash string `json:"password_hash"`
	AuthVersion  uint64 `json:"auth_version"`
}

// Close releases the database and file lock acquired by [OpenUsers].
func (u *Users) Close() error {
	return u.db.Close()
}

// NewUsers returns an empty Users. It hashes a random string at the cost Add
// uses, so that Check on an unknown name spends as long in bcrypt as on a
// known one; that costs one bcrypt hash at startup.
func NewUsers() (*Users, error) {
	dummy, err := bcrypt.GenerateFromPassword([]byte(rand.Text()), bcrypt.DefaultCost)
	if err != nil {
		return nil, fmt.Errorf("dummy password hash: %w", err)
	}
	return &Users{byName: make(map[string]user), dummy: dummy}, nil
}

// Add adds the account name with role. password is either plain text, hashed
// here, or a bcrypt hash ("$2..."), kept as it is, so an operator need not
// put the password itself in the environment. A password over bcrypt's 72
// bytes or a malformed hash is an error; the error never quotes the value.
func (u *Users) Add(name, password string, role Role) error {
	if u.db == nil {
		hash, err := configuredPasswordHash(name, password)
		if err != nil {
			return err
		}
		u.byName[name] = user{role: role, hash: hash}
		return nil
	}

	return u.db.Update(func(tx *bbolt.Tx) error {
		bucket := tx.Bucket(usersBucket)
		key := []byte(name)

		if data := bucket.Get(key); data != nil {
			var existing storedUser
			if err := json.Unmarshal(data, &existing); err != nil {
				return fmt.Errorf("decode user %q: %w", name, err)
			}
			if existing.Role != role {
				return fmt.Errorf("user %q already has role %q", name, existing.Role)
			}
			return nil
		}

		hash, err := configuredPasswordHash(name, password)
		if err != nil {
			return err
		}
		account := storedUser{
			Role:         role,
			PasswordHash: string(hash),
			AuthVersion:  1,
		}
		data, err := json.Marshal(account)
		if err != nil {
			return fmt.Errorf("encode user %q: %w", name, err)
		}
		return bucket.Put(key, data)
	})
}

// configuredPasswordHash prepares a bcrypt hash from the configured password.
// A value starting with "$2" is treated as an existing hash.
func configuredPasswordHash(name, password string) ([]byte, error) {
	if strings.HasPrefix(password, "$2") {
		hash := []byte(password)
		if _, err := bcrypt.Cost(hash); err != nil {
			return nil, fmt.Errorf("password of %s: %w", name, err)
		}
		return hash, nil
	}

	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		return nil, fmt.Errorf("password of %s: %w", name, err)
	}
	return hash, nil
}

// Check returns the user's role if the password matches.
func (u *Users) Check(name, password string) (Role, bool) {
	role, _, ok := u.Authenticate(name, password)
	return role, ok
}

// Authenticate verifies the password and returns the role and auth version
// from the same account record. On failure it returns an empty role and version zero.
func (u *Users) Authenticate(name, password string) (Role, uint64, bool) {
	var entry user
	var found bool
	var version uint64

	if u.db == nil {
		entry, found = u.byName[name]
		version = 1
	} else {
		account, ok, err := u.storedUserByName(name)
		if err != nil {
			return "", 0, false
		}
		found = ok
		entry = user{role: account.Role, hash: []byte(account.PasswordHash)}
		version = account.AuthVersion
	}

	if !found {
		_ = bcrypt.CompareHashAndPassword(u.dummy, []byte(password))
		return "", 0, false
	}

	if bcrypt.CompareHashAndPassword(entry.hash, []byte(password)) != nil {
		return "", 0, false
	}
	return entry.role, version, true
}

// Role returns the current role for name. It reports false if the account
// is missing or cannot be read.
func (u *Users) Role(name string) (Role, bool) {
	role, _, found := u.RoleAndVersion(name)
	return role, found
}

// RoleAndVersion returns the account's current role and auth version.
// It reports false if the account is missing or cannot be read.
func (u *Users) RoleAndVersion(name string) (Role, uint64, bool) {
	if u.db == nil {
		entry, found := u.byName[name]
		if !found {
			return "", 0, false
		}
		return entry.role, 1, true
	}

	account, found, err := u.storedUserByName(name)
	if err != nil || !found {
		return "", 0, false
	}
	return account.Role, account.AuthVersion, true
}

var usersBucket = []byte("users")

// OpenUsers opens or creates the account database at path and initializes its
// users bucket. Pass a positive timeout to bound the wait for the file lock.
// The caller releases the lock with [Users.Close].
func OpenUsers(path string, timeout time.Duration) (*Users, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, fmt.Errorf("create users database directory: %w", err)
	}

	db, err := bbolt.Open(path, 0o600, &bbolt.Options{Timeout: timeout})
	if err != nil {
		return nil, fmt.Errorf("open users database: %w", err)
	}

	err = db.Update(func(tx *bbolt.Tx) error {
		_, err := tx.CreateBucketIfNotExists(usersBucket)
		return err
	})
	if err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("create users bucket: %w", err)
	}

	users, err := NewUsers()
	if err != nil {
		_ = db.Close()
		return nil, err
	}

	users.db = db
	return users, nil
}

// hasAdmin scans records in the caller's transaction until it finds an admin
// or encounters a record it cannot decode.
func hasAdmin(bucket *bbolt.Bucket) (bool, error) {
	cursor := bucket.Cursor()

	for key, value := cursor.First(); key != nil; key, value = cursor.Next() {
		var account storedUser
		if err := json.Unmarshal(value, &account); err != nil {
			return false, fmt.Errorf("decode user %q: %w", key, err)
		}

		if account.Role == RoleAdmin {
			return true, nil
		}
	}

	return false, nil
}

// BootstrapAdmin creates the first admin in a database opened by [OpenUsers].
// If an admin already exists, it ignores the supplied credentials. Otherwise
// it requires an unused login and a password or bcrypt hash. The lookup and
// insertion share one write transaction.
func (u *Users) BootstrapAdmin(name, password string) error {
	return u.db.Update(func(tx *bbolt.Tx) error {
		bucket := tx.Bucket(usersBucket)
		exists, err := hasAdmin(bucket)
		if err != nil {
			return err
		}
		if exists {
			return nil
		}

		if name == "" || password == "" {
			return fmt.Errorf("initial admin name and password are required")
		}
		if bucket.Get([]byte(name)) != nil {
			return fmt.Errorf("initial admin name %q is already in use", name)
		}

		hash, err := configuredPasswordHash(name, password)
		if err != nil {
			return err
		}

		account := storedUser{
			Role:         RoleAdmin,
			PasswordHash: string(hash),
			AuthVersion:  1,
		}
		data, err := json.Marshal(account)
		if err != nil {
			return fmt.Errorf("encode initial admin: %w", err)
		}
		return bucket.Put([]byte(name), data)
	})
}

// storedUserByName looks up a login and decodes its record inside a read
// transaction. A missing login returns a zero record, false, and a nil error.
func (u *Users) storedUserByName(name string) (storedUser, bool, error) {
	var account storedUser
	var found bool

	err := u.db.View(func(tx *bbolt.Tx) error {
		bucket := tx.Bucket(usersBucket)
		data := bucket.Get([]byte(name))
		if data == nil {
			return nil
		}

		if err := json.Unmarshal(data, &account); err != nil {
			return fmt.Errorf("decode user %q: %w", name, err)
		}

		found = true
		return nil
	})
	if err != nil {
		return storedUser{}, false, err
	}
	return account, found, nil
}

// ChangePassword verifies the current password and atomically updates the
// bcrypt hash and auth version in a database opened by OpenUsers.
// It returns ErrInvalidCredentials for an unknown user or a password mismatch
// and ErrInvalidNewPassword for an empty new password or one exceeding 72 bytes.
// Other bcrypt errors are wrapped so callers can inspect the cause.
func (u *Users) ChangePassword(name, currentPassword, newPassword string) error {
	return u.db.Update(func(tx *bbolt.Tx) error {
		bucket := tx.Bucket(usersBucket)
		key := []byte(name)
		data := bucket.Get(key)

		if data == nil {
			return ErrInvalidCredentials
		}

		var account storedUser

		if err := json.Unmarshal(data, &account); err != nil {
			return fmt.Errorf("decode user %q: %w", name, err)
		}

		err := bcrypt.CompareHashAndPassword(
			[]byte(account.PasswordHash),
			[]byte(currentPassword),
		)

		if errors.Is(err, bcrypt.ErrMismatchedHashAndPassword) {
			return ErrInvalidCredentials
		}

		if err != nil {
			return fmt.Errorf("verify current password: %w", err)
		}

		if newPassword == "" {
			return ErrInvalidNewPassword
		}

		hash, err := bcrypt.GenerateFromPassword(
			[]byte(newPassword),
			bcrypt.DefaultCost,
		)

		if errors.Is(err, bcrypt.ErrPasswordTooLong) {
			return ErrInvalidNewPassword
		}

		if err != nil {
			return fmt.Errorf("hash new password: %w", err)
		}

		account.PasswordHash = string(hash)
		account.AuthVersion++
		updated, err := json.Marshal(account)

		if err != nil {
			return fmt.Errorf("encode user %q: %w", name, err)
		}

		return bucket.Put(key, updated)
	})
}
