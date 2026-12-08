package credstore

import (
	"errors"
	"testing"
	"time"
)

func TestKeyAccountNamesTheEnvironmentTheAgentAndTheVariable(t *testing.T) {
	base := Key{
		URL:         "http://10.0.0.5:7710/",
		Project:     "todo",
		Environment: "dev",
		Variable:    "KEDGR_TODO_DEV_TOKEN",
	}
	want := "todo/dev@http://10.0.0.5:7710#KEDGR_TODO_DEV_TOKEN"
	if got := base.Account(); got != want {
		t.Fatalf("Account = %q, want %q", got, want)
	}
	other := base
	other.Variable = "KEDGR_TODO_DEV_SCRIPT_TOKEN"
	if other.Account() == base.Account() {
		t.Fatalf("keys that differ only in Variable share Account %q", base.Account())
	}
}

func TestNoneIsUnavailable(t *testing.T) {
	s := None()
	if s.Name() != "credential store" {
		t.Fatalf("Name = %q", s.Name())
	}
	key := Key{URL: "http://10.0.0.5:7710", Project: "todo", Environment: "dev", Variable: "KEDGR_TODO_DEV_TOKEN"}
	if _, err := s.Get(key); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("Get: %v", err)
	}
	if err := s.Set(key, "secret"); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("Set: %v", err)
	}
	if removed, err := s.Delete(key); removed || !errors.Is(err, ErrUnavailable) {
		t.Fatalf("Delete: removed=%v err=%v", removed, err)
	}
}

func TestFromEnvironment(t *testing.T) {
	s, err := FromEnvironment(func(string) string { return "" })
	if err != nil {
		t.Fatalf("empty: %v", err)
	}
	if got, want := s.Name(), OS(Service).Name(); got != want {
		t.Fatalf("empty: Name = %q, want %q", got, want)
	}
	s, err = FromEnvironment(func(string) string { return "none" })
	if err != nil {
		t.Fatalf("none: %v", err)
	}
	if s.Name() != "credential store" {
		t.Fatalf("none: Name = %q", s.Name())
	}
	if _, err := FromEnvironment(func(string) string { return "nonee" }); err == nil {
		t.Fatal("nonee: want an error")
	}
}

// Disabled names the store KEDGR_TOKEN_STORE=none selects, also behind Bounded, and no other (review S8-F11).
func TestDisabled(t *testing.T) {
	off, err := FromEnvironment(func(string) string { return "none" })
	if err != nil {
		t.Fatal(err)
	}
	on, err := FromEnvironment(func(string) string { return "" })
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		s    Store
		want bool
	}{
		{"none", off, true},
		{"bounded none", Bounded(t.Context(), off, time.Second), true},
		{"the OS store", on, false},
		{"the bounded OS store", Bounded(t.Context(), on, time.Second), false},
	} {
		if got := Disabled(tc.s); got != tc.want {
			t.Errorf("%s: Disabled = %v, want %v", tc.name, got, tc.want)
		}
	}
}
