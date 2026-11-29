package main

import (
	"slices"
	"testing"
)

func TestDetect(t *testing.T) {
	cases := []struct {
		text string
		want []string
	}{
		{"Permission is hereby granted, free of charge, to any person obtaining a copy of this software", []string{"MIT"}},
		{"This Font Software is licensed under the SIL Open Font License, Version 1.1.\nPermission is hereby granted, free of charge, to any person obtaining a copy of the Font Software", []string{"OFL-1.1"}},
		{"Mozilla Public License Version 2.0\n\"Secondary License\" means either the GNU General Public License, Version 2.0, the GNU Lesser General Public License, Version 2.1, the GNU Affero General Public License, Version 3.0, or any later versions of those licenses.", []string{"MPL-2.0"}},
		{"GNU GENERAL PUBLIC LICENSE\nVersion 2, June 1991", []string{"GPL/LGPL/AGPL (check version)"}},
		{"The Software shall be used for Good, not Evil.", []string{"JSON (good, not evil)"}},
		{"Redistribution and use in source and binary forms, with or without modification, are permitted", []string{"BSD-2-Clause"}},
	}
	for _, c := range cases {
		if got := detect(c.text); !slices.Equal(got, c.want) {
			t.Errorf("detect(%.40q) = %v, want %v", c.text, got, c.want)
		}
	}
}

func TestClassifyRejects(t *testing.T) {
	gpl := []licenseText{{"LICENSE", "GNU GENERAL PUBLIC LICENSE Version 2"}}
	if _, bad := classify(&component{name: "x@v1"}, gpl); bad == "" {
		t.Error("GPL text was accepted")
	}
	if _, bad := classify(&component{name: "x@v1"}, []licenseText{{"LICENSE", "all rights reserved"}}); bad == "" {
		t.Error("unrecognised license was accepted")
	}
	if _, bad := classify(&component{name: "x@v1"}, []licenseText{{"NOTICE", "Copyright Foo"}, {"LICENSE", "Apache License\nVersion 2.0"}}); bad != "" {
		t.Errorf("NOTICE without a license text was rejected: %s", bad)
	}
}

func TestSPDX(t *testing.T) {
	for expr, ok := range map[string]bool{
		"MIT":                      true,
		"(MPL-2.0 OR Apache-2.0)":  true,
		"(GPL-2.0-only OR MIT)":    true,
		"GPL-2.0-only":             false,
		"MIT AND CC-BY-NC-4.0":     false,
		"(MIT OR (BSD-3 AND GPL))": false,
	} {
		if _, bad := spdxCheck(expr); (bad == "") != ok {
			t.Errorf("spdxCheck(%q): ok=%v, want %v (%s)", expr, bad == "", ok, bad)
		}
	}
}
