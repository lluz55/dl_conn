package main

import (
	"net/http"
	"os"
	"path"
)

// noDirListing wraps the SPA filesystem so http.FileServer never renders a
// directory index. A directory is served only through its index.html (which
// is how "/" works); any other directory answers 404. The listing exposed
// the shipped tree (/js/, /tests/, /vendor/) to anyone reaching the public
// front, which tells a scanner exactly which file versions to look at.
type noDirListing struct {
	fs http.FileSystem
}

func (n noDirListing) Open(name string) (http.File, error) {
	f, err := n.fs.Open(name)
	if err != nil {
		return nil, err
	}
	st, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	if !st.IsDir() {
		return f, nil
	}
	index, err := n.fs.Open(path.Join(name, "index.html"))
	if err != nil {
		_ = f.Close()
		return nil, os.ErrNotExist
	}
	_ = index.Close()
	return f, nil
}
