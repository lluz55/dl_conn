package config

// Edits of the configuration file, made by the command line and the admin tui.

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"gopkg.in/yaml.v3"
)

// lockEdits keeps two editors of the file at path from losing each other's
// change. It locks its directory, so it leaves no lock file behind.
func lockEdits(path string) (func(), error) {
	dir, err := os.Open(filepath.Dir(path))
	if err != nil {
		return nil, fmt.Errorf("locking config: %w", err)
	}
	if err := syscall.Flock(int(dir.Fd()), syscall.LOCK_EX); err != nil {
		_ = dir.Close()
		return nil, fmt.Errorf("locking config: %w", err)
	}
	return func() { _ = dir.Close() }, nil
}

// Create writes a first configuration with one service, listening on loopback.
// It never replaces a file.
func Create(path, nsecFile string, service ServiceConfig) error {
	if err := service.Validate(); err != nil {
		return fmt.Errorf("service %q: %w", service.ID, err)
	}
	doc := map[string]any{
		"nostr":    map[string]any{"nsecFile": nsecFile, "authorizedNpubs": []string{}},
		"tunnel":   map[string]any{"listenAddress": "127.0.0.1"},
		"services": []ServiceConfig{service},
	}
	data, err := yaml.Marshal(doc)
	if err != nil {
		return err
	}
	if err := validateConfigBytes(data); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	return errors.Join(err, f.Sync(), f.Close())
}

// SetNsecFile names the key file in a configuration that has none, keeping the
// rest of the file.
func SetNsecFile(path, nsecFile string) error {
	unlock, err := lockEdits(path)
	if err != nil {
		return err
	}
	defer unlock()
	data, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("reading config: %w", err)
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return fmt.Errorf("parsing config: %w", err)
	}
	if len(doc.Content) == 0 || doc.Content[0].Kind != yaml.MappingNode {
		return errors.New("config is not a mapping")
	}
	root := doc.Content[0]
	_, nostrNode := findMapKey(root, "nostr")
	if nostrNode == nil {
		nostrNode = &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
		root.Content = append(root.Content, &yaml.Node{Kind: yaml.ScalarNode, Value: "nostr"}, nostrNode)
	}
	if key, value := findMapKey(nostrNode, "nsecFile"); key != nil {
		if strings.TrimSpace(value.Value) != "" {
			return errors.New("config already names a key file")
		}
		value.Value, value.Tag = nsecFile, "!!str"
	} else {
		nostrNode.Content = append(nostrNode.Content, &yaml.Node{Kind: yaml.ScalarNode, Value: "nsecFile"},
			&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: nsecFile})
	}
	out, err := yaml.Marshal(&doc)
	if err != nil {
		return fmt.Errorf("marshalling config: %w", err)
	}
	return replaceConfig(path, out)
}

// keepOwner gives a replacement the owner of the file it replaces, so that an
// edit by root leaves the daemon able to read it. Only root can, and failing is
// no reason to stop.
func keepOwner(f *os.File, info fs.FileInfo) {
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		_ = f.Chown(int(st.Uid), int(st.Gid))
	}
}
