// Package passkey adds a WebAuthn check on top of the Nostr login: where
// passkeys are stored, the one-time enrollment links and recovery codes, and
// the HTTP ceremony. What a session may do before and after the check is
// decided in internal/auth/access.go.
package passkey

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base32"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/go-webauthn/webauthn/webauthn"
)

// recoveryCodeCount is how many single-use recovery codes a user gets.
const recoveryCodeCount = 10

// ErrInvalidCode is an unknown, spent or expired enrollment link.
var ErrInvalidCode = errors.New("invalid or expired enrollment link")

// Credential is one registered passkey.
type Credential struct {
	Name       string              `json:"name"`
	CreatedAt  time.Time           `json:"createdAt"`
	LastUsedAt time.Time           `json:"lastUsedAt"`
	Data       webauthn.Credential `json:"data"`
}

// ID is the credential ID in the form sessions and the CLI use.
func (c Credential) ID() string {
	return base64.RawURLEncoding.EncodeToString(c.Data.ID)
}

// User is everything registered for one Nostr pubkey.
type User struct {
	Credentials []Credential `json:"credentials"`
	// Recovery holds SHA-256 digests of the unused recovery codes. A plain
	// digest is enough: the codes are 80 random bits, not a password.
	Recovery []string `json:"recovery"`
}

// Enrollment is a pending one-time registration link.
type Enrollment struct {
	Hash      string    `json:"hash"`
	PubKey    string    `json:"pubKey"`
	Name      string    `json:"name"`
	ExpiresAt time.Time `json:"expiresAt"`
}

type data struct {
	Users       map[string]*User `json:"users"`
	Enrollments []Enrollment     `json:"enrollments"`
}

// Store is the passkey file. The daemon and the CLI both write it, so every
// change re-reads it under a file lock and replaces it atomically; nothing is
// cached in memory.
type Store struct {
	path string
}

// NewStore returns the store kept at path. The file is created on first write.
func NewStore(path string) *Store {
	return &Store{path: path}
}

// CreateEnrollment issues a one-time code that registers a passkey for pubKey.
func (s *Store) CreateEnrollment(pubKey, name string, ttl time.Duration) (string, error) {
	raw := make([]byte, 32)
	_, _ = rand.Read(raw)
	code := base64.RawURLEncoding.EncodeToString(raw)
	err := s.update(func(d *data) error {
		d.Enrollments = append(d.Enrollments, Enrollment{
			Hash: digest(code), PubKey: pubKey, Name: name, ExpiresAt: time.Now().Add(ttl),
		})
		return nil
	})
	return code, err
}

// Enrollment looks up a live enrollment code without spending it.
func (s *Store) Enrollment(code string) (Enrollment, error) {
	d, err := s.read()
	if err != nil {
		return Enrollment{}, err
	}
	i := findEnrollment(d, code)
	if i < 0 {
		return Enrollment{}, ErrInvalidCode
	}
	return d.Enrollments[i], nil
}

// CompleteEnrollment spends code and stores the passkey it was issued for.
// The user's first passkey also yields recovery codes, shown this once.
func (s *Store) CompleteEnrollment(code string, cred webauthn.Credential) (recovery []string, err error) {
	err = s.update(func(d *data) error {
		i := findEnrollment(d, code)
		if i < 0 {
			return ErrInvalidCode
		}
		e := d.Enrollments[i]
		d.Enrollments = append(d.Enrollments[:i], d.Enrollments[i+1:]...)
		for _, other := range d.Users {
			for _, c := range other.Credentials {
				if bytes.Equal(c.Data.ID, cred.ID) {
					return errors.New("this passkey is already registered")
				}
			}
		}
		u := d.Users[e.PubKey]
		if u == nil {
			u = &User{}
			d.Users[e.PubKey] = u
		}
		first := len(u.Credentials) == 0
		u.Credentials = append(u.Credentials, Credential{Name: e.Name, CreatedAt: time.Now(), Data: cred})
		if first {
			recovery, u.Recovery = newRecoveryCodes()
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return recovery, nil
}

// User returns what is registered for pubKey; the zero User if nothing is.
func (s *Store) User(pubKey string) (User, error) {
	d, err := s.read()
	if err != nil {
		return User{}, err
	}
	if u := d.Users[pubKey]; u != nil {
		return *u, nil
	}
	return User{}, nil
}

// Users returns every registered user by pubkey.
func (s *Store) Users() (map[string]*User, error) {
	d, err := s.read()
	if err != nil {
		return nil, err
	}
	return d.Users, nil
}

// RecordUse saves the state a login changes (signature counter, flags). It
// fails when the passkey was revoked while the ceremony was running.
func (s *Store) RecordUse(pubKey string, cred webauthn.Credential) error {
	return s.update(func(d *data) error {
		if u := d.Users[pubKey]; u != nil {
			for i := range u.Credentials {
				if bytes.Equal(u.Credentials[i].Data.ID, cred.ID) {
					u.Credentials[i].Data = cred
					u.Credentials[i].LastUsedAt = time.Now()
					return nil
				}
			}
		}
		return errors.New("passkey is no longer registered")
	})
}

// UseRecovery spends one recovery code and reports whether it was valid.
func (s *Store) UseRecovery(pubKey, code string) (bool, error) {
	want, ok := digest(normalizeRecovery(code)), false
	// Checked on a plain read first, so a wrong guess costs no disk write.
	u, err := s.User(pubKey)
	if err != nil || !contains(u.Recovery, want) {
		return false, err
	}
	err = s.update(func(d *data) error {
		u := d.Users[pubKey]
		if u == nil {
			return nil
		}
		for i, h := range u.Recovery {
			if h == want {
				u.Recovery = append(u.Recovery[:i], u.Recovery[i+1:]...)
				ok = true
				return nil
			}
		}
		return nil
	})
	return ok && err == nil, err
}

// ResetRecovery replaces a user's recovery codes.
func (s *Store) ResetRecovery(pubKey string) (codes []string, err error) {
	err = s.update(func(d *data) error {
		u := d.Users[pubKey]
		if u == nil || len(u.Credentials) == 0 {
			return errors.New("no passkey registered for this npub")
		}
		codes, u.Recovery = newRecoveryCodes()
		return nil
	})
	if err != nil {
		return nil, err
	}
	return codes, nil
}

// Revoke removes the one passkey whose ID starts with idPrefix. Removing a
// user's last passkey removes their recovery codes too.
func (s *Store) Revoke(idPrefix string) (removed Credential, err error) {
	err = s.update(func(d *data) error {
		var owner string
		index, matches := 0, 0
		for pub, u := range d.Users {
			for i, c := range u.Credentials {
				if idPrefix != "" && strings.HasPrefix(c.ID(), idPrefix) {
					owner, index, removed = pub, i, c
					matches++
				}
			}
		}
		if matches != 1 {
			return fmt.Errorf("%d passkeys match %q, want exactly one", matches, idPrefix)
		}
		u := d.Users[owner]
		u.Credentials = append(u.Credentials[:index], u.Credentials[index+1:]...)
		if len(u.Credentials) == 0 {
			delete(d.Users, owner)
		}
		return nil
	})
	return removed, err
}

func (s *Store) read() (*data, error) {
	d := &data{}
	raw, err := os.ReadFile(s.path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("reading passkey file: %w", err)
	}
	if err == nil {
		if err := json.Unmarshal(raw, d); err != nil {
			return nil, fmt.Errorf("parsing passkey file %s: %w", s.path, err)
		}
	}
	if d.Users == nil {
		d.Users = map[string]*User{}
	}
	return d, nil
}

// update applies fn to the current contents and saves them, unless fn fails.
func (s *Store) update(fn func(*data) error) error {
	dir := filepath.Dir(s.path)
	lock, err := os.OpenFile(s.path+".lock", os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return fmt.Errorf("locking passkey file: %w", err)
	}
	defer func() { _ = lock.Close() }() // releases the lock
	if err := matchOwner(lock, dir); err != nil {
		return err
	}
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		return fmt.Errorf("locking passkey file: %w", err)
	}

	d, err := s.read()
	if err != nil {
		return err
	}
	now := time.Now()
	live := d.Enrollments[:0]
	for _, e := range d.Enrollments {
		if now.Before(e.ExpiresAt) {
			live = append(live, e)
		}
	}
	d.Enrollments = live
	if err := fn(d); err != nil {
		return err
	}

	raw, err := json.MarshalIndent(d, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".passkeys-*") // created 0600
	if err != nil {
		return fmt.Errorf("writing passkey file: %w", err)
	}
	defer func() { _ = os.Remove(tmp.Name()) }() // no-op once renamed
	_, err = tmp.Write(raw)
	if err == nil {
		err = matchOwner(tmp, dir)
	}
	if err == nil {
		err = tmp.Sync()
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp.Name(), s.path)
	}
	if err != nil {
		return fmt.Errorf("writing passkey file: %w", err)
	}
	return nil
}

// matchOwner gives f the owner of dir when running as root, so a file the
// CLI writes with sudo stays readable by the daemon's own user.
func matchOwner(f *os.File, dir string) error {
	if os.Geteuid() != 0 {
		return nil
	}
	st, err := os.Stat(dir)
	if err != nil {
		return err
	}
	if sys, ok := st.Sys().(*syscall.Stat_t); ok {
		return f.Chown(int(sys.Uid), int(sys.Gid))
	}
	return nil
}

func findEnrollment(d *data, code string) int {
	h, now := digest(code), time.Now()
	for i, e := range d.Enrollments {
		if e.Hash == h && now.Before(e.ExpiresAt) {
			return i
		}
	}
	return -1
}

func newRecoveryCodes() (codes, digests []string) {
	for range recoveryCodeCount {
		raw := make([]byte, 10)
		_, _ = rand.Read(raw)
		c := strings.ToLower(base32.StdEncoding.EncodeToString(raw)) // 16 characters
		digests = append(digests, digest(c))
		codes = append(codes, c[:4]+"-"+c[4:8]+"-"+c[8:12]+"-"+c[12:])
	}
	return codes, digests
}

// normalizeRecovery undoes what a person typing a code may add to it.
func normalizeRecovery(code string) string {
	return strings.ToLower(strings.NewReplacer("-", "", " ", "").Replace(strings.TrimSpace(code)))
}

func digest(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func contains(list []string, want string) bool {
	for _, v := range list {
		if v == want {
			return true
		}
	}
	return false
}
