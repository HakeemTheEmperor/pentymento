// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

package mongodb

import (
	"strings"
	"testing"

	"github.com/HakeemTheEmperor/pentymento/internal/engine"
)

func TestRoleScript(t *testing.T) {
	e := &Engine{}
	s, err := e.RoleScript(engine.RoleOptions{})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`admin.createUser({user: "pentym_backup", pwd: passwordPrompt(), roles: [{role: "backup", db: "admin"}, {role: "read", db: "local"}]});`,
		`admin.createUser({user: "pentym_restore", pwd: passwordPrompt(), roles: [{role: "restore", db: "admin"}]});`,
	} {
		if !strings.Contains(s, want) {
			t.Errorf("script lacks %q:\n%s", want, s)
		}
	}
	s, _ = e.RoleScript(engine.RoleOptions{AllowFrom: "10.0.0.0/24", Passwords: map[string]string{"pentym_backup": `a"b`}})
	if !strings.Contains(s, `pwd: "a\"b"`) || !strings.Contains(s, `authenticationRestrictions: [{clientSource: ["10.0.0.0/24"]}]`) {
		t.Errorf("options:\n%s", s)
	}
	if _, err := e.RoleScript(engine.RoleOptions{AllowFrom: "nowhere"}); err == nil {
		t.Error("a bad address passed")
	}
}

func TestAccessRules(t *testing.T) {
	e := &Engine{}
	r, _ := e.AccessRules(engine.RoleOptions{AllowFrom: "10.0.0.5"})
	if !strings.Contains(r, "mode: requireTLS") || !strings.Contains(r, "10.0.0.5/32") {
		t.Errorf("rules:\n%s", r)
	}
	r, _ = e.AccessRules(engine.RoleOptions{Peer: true})
	if !strings.Contains(r, "no peer authentication") {
		t.Errorf("same host:\n%s", r)
	}
}
