package federation

import "testing"

func TestCodeRoundTrip(t *testing.T) {
	c := Code{URL: "https://panel.example.com", ShareID: "abcdefghij234567", Secret: NewSecret()}
	got, err := ParseCode("  " + c.String()[:20] + "\n" + c.String()[20:] + " ")
	if err != nil || got != c {
		t.Fatalf("round trip: %+v %v", got, err)
	}
	for _, bad := range []string{
		"", "crt_abc", CodePrefix, CodePrefix + "a.b",
		CodePrefix + "aHR0cHM6Ly94.abcdefghij234567.short",
		CodePrefix + "aHR0cHM6Ly94.ABCDEFGHIJ234567." + NewSecret(), // id not lowercase base32
		Code{URL: "ftp://x", ShareID: "abcdefghij234567", Secret: NewSecret()}.String(),
		Code{URL: "https://", ShareID: "abcdefghij234567", Secret: NewSecret()}.String(),
	} {
		if _, err := ParseCode(bad); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}

func TestCredential(t *testing.T) {
	cred, prefix, hash := NewCredential()
	if !LooksLikeCredential(cred) || len(prefix) != len(CredentialPrefix)+6 || string(hash) != string(Hash(cred)) {
		t.Fatalf("credential %q %q", cred, prefix)
	}
	if LooksLikeCredential("crt_"+cred[5:]) || LooksLikeCredential(cred+"x") {
		t.Fatal("accepted a non-credential")
	}
}

func TestAllowed(t *testing.T) {
	for _, ok := range [][2]string{{"GET", ""}, {"HEAD", "files"}, {"POST", "power"}, {"PUT", "files/content"}} {
		if !Allowed(ok[0], ok[1]) {
			t.Errorf("%v refused", ok)
		}
	}
	for _, no := range [][2]string{{"DELETE", ""}, {"PATCH", ""}, {"GET", "access"}, {"GET", "backups"}, {"POST", "files/upload"},
		{"GET", "files/../access"}, {"GET", "sftp"}, {"GET", "database"}, {"POST", "logs/share"}} {
		if Allowed(no[0], no[1]) {
			t.Errorf("%v allowed", no)
		}
	}
	if !Supports(Version) || Supports(MinVersion-1) || Supports(Version+1) {
		t.Fatal("Supports")
	}
}
