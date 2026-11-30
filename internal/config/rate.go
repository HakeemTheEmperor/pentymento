// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

package config

import (
	"fmt"
	"strconv"
	"strings"
)

// Rate limits, as Postgres's BASE_BACKUP MAX_RATE allows them: 32 kB/s to
// 1 GB/s.
const (
	MinRate int64 = 32 << 10
	MaxRate int64 = 1 << 30
)

// rateUnits are the units ParseRate accepts. As in postgresql.conf, a kB
// is 1024 bytes and each unit is 1024 of the one before.
var rateUnits = []struct {
	suffix string
	bytes  int64
}{{"GB/s", 1 << 30}, {"MB/s", 1 << 20}, {"kB/s", 1 << 10}}

// ParseRate parses a rate such as 50MB/s, 512kB/s or 1GB/s into bytes per
// second. An empty rate is 0: no cap.
func ParseRate(s string) (int64, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, nil
	}
	for _, u := range rateUnits {
		num, ok := strings.CutSuffix(s, u.suffix)
		if !ok {
			continue
		}
		n, err := strconv.ParseInt(strings.TrimSpace(num), 10, 64)
		if err != nil || n <= 0 {
			break
		}
		if n > MaxRate/u.bytes {
			return 0, fmt.Errorf("%q is more than the most allowed, 1GB/s", s)
		}
		b := n * u.bytes
		if b < MinRate {
			return 0, fmt.Errorf("%q is less than the least allowed, 32kB/s", s)
		}
		return b, nil
	}
	return 0, fmt.Errorf("%q is not a rate; write a whole number and kB/s, MB/s or GB/s, such as 50MB/s", s)
}

// Rate is the target's max_rate in bytes per second; 0 means no cap. The
// config was validated on load, so it parses.
func (t Target) Rate() int64 {
	r, _ := ParseRate(t.MaxRate)
	return r
}
