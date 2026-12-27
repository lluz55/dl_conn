package store

// Display titles the user gave to home switches, keyed by the switch id.

// SwitchTitles returns every stored title.
func (s *Store) SwitchTitles() (map[string]string, error) {
	rows, err := s.db.Query(`SELECT id, title FROM switch_titles`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	titles := make(map[string]string)
	for rows.Next() {
		var id, title string
		if err := rows.Scan(&id, &title); err != nil {
			return nil, err
		}
		titles[id] = title
	}
	return titles, rows.Err()
}

// SetSwitchTitle stores or replaces a switch's title.
func (s *Store) SetSwitchTitle(id, title string) error {
	_, err := s.db.Exec(`INSERT INTO switch_titles (id, title) VALUES (?, ?)
		ON CONFLICT(id) DO UPDATE SET title = excluded.title`, id, title)
	return err
}

// DeleteSwitchTitle forgets a switch's title; a missing one is not an error.
func (s *Store) DeleteSwitchTitle(id string) error {
	_, err := s.db.Exec(`DELETE FROM switch_titles WHERE id = ?`, id)
	return err
}
