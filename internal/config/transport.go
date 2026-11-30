// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

package config

import (
	"net"
	"net/url"
	"runtime"
	"strings"
)

// Transport is how a target's connections travel, as its settings say,
// for doctor (PRD 4.3): a separate database host needs TLS.
type Transport struct {
	// Local is a Unix socket or the loopback interface, where TLS is not
	// needed.
	Local bool
	// Encrypted means TLS is required; Verified that the server's
	// certificate is checked too.
	Encrypted, Verified bool
	// Setting is the setting that decides it, such as sslmode=prefer or
	// tls=true, for messages.
	Setting string
}

// Transport reports how the target's connections travel.
func (t Target) Transport() Transport {
	if t.Engine == "mongodb" {
		return mongoTransport(t.URI)
	}
	return postgresTransport(t.Host, t.SSLMode)
}

func postgresTransport(hosts, sslmode string) Transport {
	if sslmode == "" {
		sslmode = "prefer"
	}
	tr := Transport{Local: true, Setting: "sslmode=" + sslmode}
	if hosts == "" {
		// libpq's default: the Unix socket, or localhost on Windows.
		hosts = map[bool]string{true: "localhost", false: "/tmp"}[runtime.GOOS == "windows"]
	}
	for _, h := range strings.Split(hosts, ",") {
		h = strings.TrimSpace(h)
		if !strings.HasPrefix(h, "/") && !strings.HasPrefix(h, "@") && !loopback(h) {
			tr.Local = false
		}
	}
	switch sslmode {
	case "require":
		tr.Encrypted = true
	case "verify-ca", "verify-full":
		tr.Encrypted, tr.Verified = true, true
	}
	return tr
}

func mongoTransport(uri string) Transport {
	if uri == "" {
		uri = "mongodb://localhost:27017"
	}
	srv := strings.HasPrefix(uri, "mongodb+srv://")
	rest := strings.TrimPrefix(strings.TrimPrefix(uri, "mongodb+srv://"), "mongodb://")
	authority, query := rest, ""
	if i := strings.IndexAny(rest, "/?"); i >= 0 {
		authority = rest[:i]
		_, query, _ = strings.Cut(rest[i:], "?")
	}
	tr := Transport{Local: !srv, Encrypted: srv, Verified: srv, Setting: "tls=false"}
	if srv {
		tr.Setting = "mongodb+srv"
	}
	for _, h := range strings.Split(authority, ",") {
		if u, err := url.PathUnescape(h); err == nil {
			h = u
		}
		if strings.HasSuffix(h, ".sock") {
			continue
		}
		host, _, err := net.SplitHostPort(h)
		if err != nil {
			host = strings.Trim(h, "[]")
		}
		if !loopback(host) {
			tr.Local = false
		}
	}
	insecure := false
	for _, kv := range strings.Split(query, "&") {
		k, v, _ := strings.Cut(kv, "=")
		on := strings.EqualFold(v, "true")
		switch strings.ToLower(k) {
		case "tls", "ssl":
			tr.Encrypted, tr.Setting = on, strings.ToLower(k)+"="+strings.ToLower(v)
		case "tlsinsecure", "tlsallowinvalidcertificates", "tlsallowinvalidhostnames", "sslallowinvalidcertificates", "sslallowinvalidhostnames":
			if on {
				insecure = true
				tr.Setting = k + "=true"
			}
		}
	}
	tr.Verified = tr.Encrypted && !insecure
	return tr
}
