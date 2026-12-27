package store

import (
	"path/filepath"
	"testing"
)

func TestSwitchTitlesSurviveReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "t.db")
	s, err := New(path)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := s.SwitchTitles(); err != nil || len(got) != 0 {
		t.Fatalf("empty: %v, %v", got, err)
	}
	for _, kv := range [][2]string{{"a/state", "One"}, {"a/state", "Two"}, {"b/state_l1", "Sala / teto"}, {"c/state", "Gone"}} {
		if err := s.SetSwitchTitle(kv[0], kv[1]); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []string{"c/state", "never"} {
		if err := s.DeleteSwitchTitle(id); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	s, err = New(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	got, err := s.SwitchTitles()
	if err != nil || len(got) != 2 || got["a/state"] != "Two" || got["b/state_l1"] != "Sala / teto" {
		t.Fatalf("reopened: %v, %v", got, err)
	}
}
