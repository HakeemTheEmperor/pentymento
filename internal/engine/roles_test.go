// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

package engine

import "testing"

func TestAllowNetwork(t *testing.T) {
	for in, want := range map[string]string{
		"10.0.0.5": "10.0.0.5/32", "10.0.0.7/24": "10.0.0.0/24", "2001:db8::1": "2001:db8::1/128", " 192.168.1.2 ": "192.168.1.2/32",
	} {
		if got, err := AllowNetwork(in); err != nil || got != want {
			t.Errorf("AllowNetwork(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, in := range []string{"", "db.internal", "10.0.0.300"} {
		if _, err := AllowNetwork(in); err == nil {
			t.Errorf("AllowNetwork(%q) passed", in)
		}
	}
}
