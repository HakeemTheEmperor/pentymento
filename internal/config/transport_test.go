// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

package config

import "testing"

func TestTransport(t *testing.T) {
	for _, tt := range []struct {
		target                     Target
		local, encrypted, verified bool
		setting                    string
	}{
		{Target{Engine: "postgres", Host: "/var/run/postgresql"}, true, false, false, "sslmode=prefer"},
		{Target{Engine: "postgres", Host: "127.0.0.1", SSLMode: "disable"}, true, false, false, "sslmode=disable"},
		{Target{Engine: "postgres", Host: "db.internal"}, false, false, false, "sslmode=prefer"},
		{Target{Engine: "postgres", Host: "db.internal", SSLMode: "require"}, false, true, false, "sslmode=require"},
		{Target{Engine: "postgres", Host: "db.internal", SSLMode: "verify-full"}, false, true, true, "sslmode=verify-full"},
		{Target{Engine: "postgres", Host: "localhost,db2", SSLMode: "verify-ca"}, false, true, true, "sslmode=verify-ca"},
		{Target{Engine: "postgres"}, true, false, false, "sslmode=prefer"},
		{Target{Engine: "mongodb"}, true, false, false, "tls=false"},
		{Target{Engine: "mongodb", URI: "mongodb://%2Ftmp%2Fmongodb-27017.sock"}, true, false, false, "tls=false"},
		{Target{Engine: "mongodb", URI: "mongodb://db1:27017,db2:27017/?replicaSet=rs0"}, false, false, false, "tls=false"},
		{Target{Engine: "mongodb", URI: "mongodb://db1:27017/?replicaSet=rs0&tls=true"}, false, true, true, "tls=true"},
		{Target{Engine: "mongodb", URI: "mongodb://db1/?tls=true&tlsInsecure=true"}, false, true, false, "tlsInsecure=true"},
		{Target{Engine: "mongodb", URI: "mongodb+srv://cluster.example.com/"}, false, true, true, "mongodb+srv"},
		{Target{Engine: "mongodb", URI: "mongodb+srv://cluster.example.com/?tls=false"}, false, false, false, "tls=false"},
		{Target{Engine: "mongodb", URI: "mongodb://[::1]:27017"}, true, false, false, "tls=false"},
	} {
		got := tt.target.Transport()
		if got.Local != tt.local || got.Encrypted != tt.encrypted || got.Verified != tt.verified || got.Setting != tt.setting {
			t.Errorf("%+v: %+v", tt.target, got)
		}
	}
}
