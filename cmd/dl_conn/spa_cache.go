package main

import (
	"crypto/sha256"
	"encoding/hex"
	"io"
	"io/fs"
	"net/http"
	"path"
	"strings"
	"sync"
	"time"
)

// spaFileServer is http.FileServer with validators that work for files served
// from the Nix store, where every mtime is 1. A Last-Modified that never
// changes makes browsers treat the frontend as fresh for years and makes the
// daemon answer 304 for content that did change, so validation here is by
// content only: a strong ETag, revalidated on every load.
func spaFileServer(root http.FileSystem) http.Handler {
	files := http.FileServer(noModTime{root})
	tags := &etagCache{root: root, entries: map[string]etagEntry{}}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-cache")
		if tag := tags.lookup(r.URL.Path); tag != "" {
			w.Header().Set("Etag", tag)
		}
		files.ServeHTTP(w, r)
	})
}

// clearStaleCache frees clients that cached the frontend under the constant
// Last-Modified: they would keep running the old modules that the document
// imports. Only such a copy can produce If-Modified-Since, since no response
// carries Last-Modified anymore. The value must stay "cache" alone: "storage"
// or "*" would destroy the user's encrypted key vault in localStorage.
func clearStaleCache(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/" && r.Header.Get("If-Modified-Since") != "" {
			w.Header().Set("Clear-Site-Data", `"cache"`)
		}
		next.ServeHTTP(w, r)
	})
}

// noModTime hides modification times from http.FileServer, which then neither
// sends Last-Modified nor honours the date-based conditional headers.
type noModTime struct{ fs http.FileSystem }

func (n noModTime) Open(name string) (http.File, error) {
	f, err := n.fs.Open(name)
	if err != nil {
		return nil, err
	}
	return noModTimeFile{f}, nil
}

type noModTimeFile struct{ http.File }

func (f noModTimeFile) Stat() (fs.FileInfo, error) {
	st, err := f.File.Stat()
	if err != nil {
		return nil, err
	}
	return noModTimeInfo{st}, nil
}

type noModTimeInfo struct{ fs.FileInfo }

func (noModTimeInfo) ModTime() time.Time { return time.Time{} }

// etagCache holds one content hash per existing file, so request paths chosen
// by a client cannot grow it. Size and mtime detect in-place edits during
// development without hashing on every request.
type etagCache struct {
	root    http.FileSystem
	mu      sync.Mutex
	entries map[string]etagEntry
}

type etagEntry struct {
	size  int64
	mtime time.Time
	tag   string
}

// lookup returns the ETag of the file http.FileServer will serve for urlPath,
// or "" when it will answer with a redirect or an error instead.
func (c *etagCache) lookup(urlPath string) string {
	if !strings.HasPrefix(urlPath, "/") {
		urlPath = "/" + urlPath
	}
	// FileServer redirects these rather than serving them.
	if strings.HasSuffix(urlPath, "/index.html") {
		return ""
	}
	wantDir := strings.HasSuffix(urlPath, "/")
	name := path.Clean(urlPath)

	f, err := c.root.Open(name)
	if err != nil {
		return ""
	}
	defer func() { _ = f.Close() }()
	st, err := f.Stat()
	if err != nil || st.IsDir() != wantDir {
		return ""
	}
	if wantDir {
		name = path.Join(name, "index.html")
		index, err := c.root.Open(name)
		if err != nil {
			return ""
		}
		defer func() { _ = index.Close() }()
		if st, err = index.Stat(); err != nil || st.IsDir() {
			return ""
		}
		f = index
	}
	if !st.Mode().IsRegular() {
		return ""
	}

	c.mu.Lock()
	e, ok := c.entries[name]
	c.mu.Unlock()
	if ok && e.size == st.Size() && e.mtime.Equal(st.ModTime()) {
		return e.tag
	}

	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return ""
	}
	e = etagEntry{size: st.Size(), mtime: st.ModTime(), tag: `"` + hex.EncodeToString(h.Sum(nil)[:16]) + `"`}
	c.mu.Lock()
	c.entries[name] = e
	c.mu.Unlock()
	return e.tag
}
