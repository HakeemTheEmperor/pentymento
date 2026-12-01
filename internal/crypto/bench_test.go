// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

package crypto

import (
	"crypto/rand"
	"testing"
)

// Microbenchmarks for the encryption on the backup path (PRD 10.3),
// compared between base and head in CI with benchstat.

func BenchmarkEncryptChunk(b *testing.B) {
	key := NewKey()
	var id [32]byte
	chunk := make([]byte, 1<<20)
	_, _ = rand.Read(chunk)
	b.SetBytes(int64(len(chunk)))
	b.ResetTimer()
	for b.Loop() {
		_ = EncryptChunk(key, id, chunk)
	}
}

func BenchmarkDecryptChunk(b *testing.B) {
	key := NewKey()
	var id [32]byte
	chunk := make([]byte, 1<<20)
	_, _ = rand.Read(chunk)
	sealed := EncryptChunk(key, id, chunk)
	b.SetBytes(int64(len(chunk)))
	b.ResetTimer()
	for b.Loop() {
		if _, err := DecryptChunk(key, id, sealed); err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkWrapKey wraps one pack's data key to the public key, as each
// pack and log segment does.
func BenchmarkWrapKey(b *testing.B) {
	m, err := Generate()
	if err != nil {
		b.Fatal(err)
	}
	pub := m.Public()
	dk := NewKey()
	b.ResetTimer()
	for b.Loop() {
		if _, err := WrapKey(pub, dk); err != nil {
			b.Fatal(err)
		}
	}
}
