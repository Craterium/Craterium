package panelsrc

import "testing"

func TestListed(t *testing.T) {
	const list = `[{"uuid":"069a79f4-44e9-4726-a5be-fca90e38aaf5","name":"Notch"},{"uuid":"00000000-0000-0000-0009-01f0a1b2c3d4","name":".Some_Tag"}]`
	notch := [16]byte{0x06, 0x9a, 0x79, 0xf4, 0x44, 0xe9, 0x47, 0x26, 0xa5, 0xbe, 0xfc, 0xa9, 0x0e, 0x38, 0xaa, 0xf5}
	for _, c := range []struct {
		names []string
		uuid  [16]byte
		want  bool
	}{
		{[]string{"notch"}, [16]byte{}, true},   // by name, any case
		{[]string{"Notch"}, notch, true},        // verified: by UUID
		{[]string{"Notch"}, [16]byte{1}, false}, // verified as someone else: the name does not count
		{[]string{"Renamed"}, notch, true},      // a renamed account keeps its UUID
		{[]string{"Steve"}, [16]byte{}, false},
		{[]string{"Some Tag", ".Some_Tag"}, [16]byte{}, true}, // Bedrock with Floodgate's prefix
		{[]string{""}, [16]byte{}, false},
	} {
		if got := listed(list, c.names, c.uuid); got != c.want {
			t.Errorf("listed(%v, %x) = %v, want %v", c.names, c.uuid, got, c.want)
		}
	}
	if listed("not json", []string{"Notch"}, [16]byte{}) {
		t.Error("broken list matched")
	}
}
