// Package apps stores Android APKs uploaded to the daemon and serves them
// back to authenticated clients. It backs /api/apps, which the dl-conn-mcp
// publisher uses to push a build to the host.
//
// Layout on disk, one directory per app id:
//
//	<dir>/<app>/<version>.apk
//	<dir>/<app>/<version>.json   metadata (sha256, size, notes, time)
//
// The app id and version come from the client and are restricted to a
// conservative charset so they can never escape <dir>.
package apps

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

// Release describes one stored APK.
type Release struct {
	App        string    `json:"app"`
	Version    string    `json:"version"`
	SHA256     string    `json:"sha256"`
	Size       int64     `json:"size"`
	Notes      string    `json:"notes,omitempty"`
	UploadedAt time.Time `json:"uploaded_at"`
}

var idRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)

// ErrInvalidID is returned for an app id or version outside the charset.
var ErrInvalidID = errors.New("app and version must match [A-Za-z0-9][A-Za-z0-9._-]{0,127}")

// ErrNotAPK is returned when the payload is not a zip archive.
var ErrNotAPK = errors.New("payload is not an APK (missing zip signature)")

// ErrTooLarge is returned when the payload exceeds the store's limit.
var ErrTooLarge = errors.New("payload exceeds the size limit")

// ErrNotFound is returned for an unknown release.
var ErrNotFound = errors.New("release not found")

// Store is a directory of releases.
type Store struct {
	dir     string
	maxSize int64
}

// NewStore creates dir if needed. maxSize bounds a single upload in bytes.
func NewStore(dir string, maxSize int64) (*Store, error) {
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return nil, fmt.Errorf("creating apps dir: %w", err)
	}
	return &Store{dir: dir, maxSize: maxSize}, nil
}

func validID(s string) bool {
	return idRe.MatchString(s) && !strings.Contains(s, "..")
}

// Put streams r into <app>/<version>.apk atomically and records metadata.
// An existing release with the same app and version is replaced.
func (s *Store) Put(app, version, notes string, r io.Reader) (Release, error) {
	if !validID(app) || !validID(version) {
		return Release{}, ErrInvalidID
	}
	appDir := filepath.Join(s.dir, app)
	if err := os.MkdirAll(appDir, 0o750); err != nil {
		return Release{}, err
	}
	tmp, err := os.CreateTemp(appDir, ".upload-*")
	if err != nil {
		return Release{}, err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()

	h := sha256.New()
	limited := io.LimitReader(r, s.maxSize+1)
	n, err := io.Copy(io.MultiWriter(tmp, h), limited)
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return Release{}, fmt.Errorf("writing upload: %w", err)
	}
	if n > s.maxSize {
		return Release{}, ErrTooLarge
	}
	if !hasZipMagic(tmp.Name()) {
		return Release{}, ErrNotAPK
	}

	rel := Release{
		App:        app,
		Version:    version,
		SHA256:     hex.EncodeToString(h.Sum(nil)),
		Size:       n,
		Notes:      notes,
		UploadedAt: time.Now().UTC(),
	}
	meta, err := json.MarshalIndent(rel, "", "  ")
	if err != nil {
		return Release{}, err
	}
	if err := os.Rename(tmp.Name(), filepath.Join(appDir, version+".apk")); err != nil {
		return Release{}, err
	}
	if err := os.WriteFile(filepath.Join(appDir, version+".json"), meta, 0o640); err != nil {
		return Release{}, err
	}
	return rel, nil
}

func hasZipMagic(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer func() { _ = f.Close() }()
	var b [4]byte
	if _, err := io.ReadFull(f, b[:]); err != nil {
		return false
	}
	return string(b[:]) == "PK\x03\x04"
}

// List returns every release, newest first.
func (s *Store) List() ([]Release, error) {
	metas, err := filepath.Glob(filepath.Join(s.dir, "*", "*.json"))
	if err != nil {
		return nil, err
	}
	out := make([]Release, 0, len(metas))
	for _, m := range metas {
		b, err := os.ReadFile(m)
		if err != nil {
			continue
		}
		var rel Release
		if json.Unmarshal(b, &rel) == nil {
			out = append(out, rel)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].UploadedAt.After(out[j].UploadedAt) })
	return out, nil
}

// Path returns the on-disk APK path of a release.
func (s *Store) Path(app, version string) (string, error) {
	if !validID(app) || !validID(version) {
		return "", ErrInvalidID
	}
	p := filepath.Join(s.dir, app, version+".apk")
	if _, err := os.Stat(p); err != nil {
		return "", ErrNotFound
	}
	return p, nil
}
