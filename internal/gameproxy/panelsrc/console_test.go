package panelsrc

import "testing"

func TestOpUUID(t *testing.T) {
	raw := `[
	  {"uuid":"069a79f4-44e9-4726-a5be-fca90e38aaf5","name":"Notch","level":4,"bypassesPlayerLimit":false},
	  {"uuid":"853c80ef-3c37-49fd-aa49-938b674adae6","name":"jeb_","level":2,"bypassesPlayerLimit":false}
	]`
	u, ok := opUUID(raw, "notch")
	if !ok || u[0] != 0x06 || u[15] != 0xf5 {
		t.Fatalf("Notch: %x %v", u, ok)
	}
	if _, ok := opUUID(raw, "jeb_"); ok {
		t.Error("a level 2 op sees the console")
	}
	if _, ok := opUUID(raw, "Steve"); ok {
		t.Error("not an op")
	}
	if _, ok := opUUID("not json", "Notch"); ok {
		t.Error("broken ops.json")
	}
}
