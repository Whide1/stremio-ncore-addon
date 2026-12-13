package dbtest

import "testing"

func TestFixture(t *testing.T) {
	d := Fixture(t)
	var n int
	if err := d.QueryRow(`SELECT count(*) FROM users`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Fatalf("users = %d", n)
	}
}

func TestMemory(t *testing.T) {
	d := Memory(t)
	var n int
	if err := d.QueryRow(`SELECT count(*) FROM users`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("users = %d", n)
	}
}
