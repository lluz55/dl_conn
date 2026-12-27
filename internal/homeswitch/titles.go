package homeswitch

import (
	"errors"
	"fmt"
	"log"
	"strings"
	"unicode"
	"unicode/utf8"
)

const maxTitleRunes = 64

var (
	ErrBadTitle          = errors.New("invalid title")
	ErrTitlesUnavailable = errors.New("switch titles cannot be saved on this host")
	ErrTitleNotSaved     = errors.New("the title could not be saved")
)

// TitleStore persists the titles users give to switches, keyed by switch id.
type TitleStore interface {
	SwitchTitles() (map[string]string, error)
	SetSwitchTitle(id, title string) error
	DeleteSwitchTitle(id string) error
}

// WithTitles loads the stored titles and enables editing them. A title only
// changes what the dashboard shows: zigbee2mqtt never hears of it. It must be
// called before the client is shared between goroutines.
func (c *Client) WithTitles(store TitleStore) *Client {
	titles, err := store.SwitchTitles()
	if err != nil {
		log.Printf("home switches: titles unavailable: %v", err)
		return c
	}
	if titles == nil {
		titles = make(map[string]string)
	}
	c.store, c.titles = store, titles
	return c
}

// SetTitle gives a switch a display title; an empty one, or one equal to the
// default name, restores the default.
func (c *Client) SetTitle(id, title string) (Switch, error) {
	title = strings.TrimSpace(title)
	if utf8.RuneCountInString(title) > maxTitleRunes || strings.IndexFunc(title, unicode.IsControl) >= 0 {
		return Switch{}, ErrBadTitle
	}
	if c.store == nil {
		return Switch{}, ErrTitlesUnavailable
	}
	// Serializes writers so memory ends up matching the store, without
	// holding mu across the I/O.
	c.titleMu.Lock()
	defer c.titleMu.Unlock()

	c.mu.Lock()
	ctl, ok := c.findLocked(id)
	c.mu.Unlock()
	if !ok {
		return Switch{}, ErrUnknown
	}
	if title == ctl.name {
		title = ""
	}

	var err error
	if title == "" {
		err = c.store.DeleteSwitchTitle(id)
	} else {
		err = c.store.SetSwitchTitle(id, title)
	}
	if err != nil {
		return Switch{}, fmt.Errorf("%w: %w", ErrTitleNotSaved, err)
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	if title == "" {
		delete(c.titles, id)
	} else {
		c.titles[id] = title
	}
	// The device list may have changed while writing.
	if current, ok := c.findLocked(id); ok {
		ctl = current
	}
	return c.viewLocked(ctl), nil
}
