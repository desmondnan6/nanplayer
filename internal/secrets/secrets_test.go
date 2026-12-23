package secrets

import (
	"errors"
	"testing"
)

func TestMemoryRoundtrip(t *testing.T) {
	m := NewMemory()
	if _, found, err := m.Get("pan.quark.cookie"); err != nil || found {
		t.Fatalf("empty Get = found %v, err %v", found, err)
	}
	if err := m.Set("pan.quark.cookie", "fake-value"); err != nil {
		t.Fatal(err)
	}
	value, found, err := m.Get("pan.quark.cookie")
	if err != nil || !found || value != "fake-value" {
		t.Fatalf("Get = %q, %v, %v", value, found, err)
	}
	if err := m.Set("pan.quark.cookie", "fake-value-2"); err != nil {
		t.Fatal(err)
	}
	if value, _, _ := m.Get("pan.quark.cookie"); value != "fake-value-2" {
		t.Fatalf("replaced Get = %q", value)
	}
	if err := m.Delete("pan.quark.cookie"); err != nil {
		t.Fatal(err)
	}
	if _, found, _ := m.Get("pan.quark.cookie"); found {
		t.Fatal("Get after Delete still found")
	}
	if err := m.Delete("pan.quark.cookie"); err != nil {
		t.Fatalf("Delete of missing key = %v", err)
	}
}

func TestUnavailable(t *testing.T) {
	var u Unavailable
	if _, _, err := u.Get("k"); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("Get err = %v", err)
	}
	if err := u.Set("k", "v"); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("Set err = %v", err)
	}
	if err := u.Delete("k"); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("Delete err = %v", err)
	}
}

func TestPlatformRegistration(t *testing.T) {
	RegisterPlatform(nil)
	if _, ok := Platform().(Unavailable); !ok {
		t.Fatalf("unregistered Platform = %T, want Unavailable", Platform())
	}
	mem := NewMemory()
	RegisterPlatform(func() Store { return mem })
	t.Cleanup(func() { RegisterPlatform(nil) })
	if got := Platform(); got != Store(mem) {
		t.Fatalf("registered Platform = %T, want the memory store", got)
	}
	RegisterPlatform(func() Store { return nil })
	if _, ok := Platform().(Unavailable); !ok {
		t.Fatalf("nil-factory Platform = %T, want Unavailable", Platform())
	}
}
