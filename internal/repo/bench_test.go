// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

package repo

import (
	"context"
	"crypto/rand"
	"testing"
	"time"

	"github.com/HakeemTheEmperor/pentymento/internal/backend/local"
	"github.com/HakeemTheEmperor/pentymento/internal/chunker"
	"github.com/HakeemTheEmperor/pentymento/internal/crypto"
	"github.com/HakeemTheEmperor/pentymento/internal/secrets"
)

// BenchmarkPackEncode builds a full pack (PRD 10.3, pack encoding): 16
// one-MiB chunks encrypted with the pack's data key, the key wrapped, and
// the sealed trailer and footer appended.
func BenchmarkPackEncode(b *testing.B) {
	be, err := local.New(b.TempDir())
	if err != nil {
		b.Fatal(err)
	}
	m, err := crypto.Generate()
	if err != nil {
		b.Fatal(err)
	}
	slot, err := crypto.NewPassphraseSlot("bench", m.Unlocked(), secrets.New([]byte("bench")), fastKDF)
	if err != nil {
		b.Fatal(err)
	}
	r, err := Create(context.Background(), be, NewConfig(false, true, time.Now()), m, []*crypto.Slot{slot})
	if err != nil {
		b.Fatal(err)
	}
	const n = 16
	chunks := make([][]byte, n)
	ids := make([]chunker.ID, n)
	for i := range chunks {
		chunks[i] = make([]byte, 1<<20)
		_, _ = rand.Read(chunks[i])
		_, _ = rand.Read(ids[i][:])
	}
	b.SetBytes(n << 20)
	b.ResetTimer()
	for b.Loop() {
		p := r.newPack()
		for i := range chunks {
			p.add(ids[i], chunks[i], len(chunks[i]))
		}
		if _, _, _, err := p.finish(); err != nil {
			b.Fatal(err)
		}
	}
}
