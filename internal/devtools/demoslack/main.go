// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

// Command demoslack stands in for a Slack incoming webhook when the demo
// is recorded (docs/demo/README.md): it accepts what pentym posts to Slack
// and appends each message's text to a file, so the recording can show
// the alert as Slack received it.
//
// Usage:
//
//	go run ./internal/devtools/demoslack -listen 127.0.0.1:8099 -out /tmp/slack.txt
//
// Point a slack channel's url at http://127.0.0.1:8099/.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"sync"
	"time"
)

func main() {
	listen := flag.String("listen", "127.0.0.1:8099", "the `address` to listen on")
	out := flag.String("out", "slack.txt", "the `file` each message's text is appended to")
	flag.Parse()
	srv := &http.Server{Addr: *listen, Handler: handler(*out), ReadHeaderTimeout: 10 * time.Second}
	log.Printf("demoslack: listening on http://%s, writing to %s", *listen, *out)
	log.Fatal(srv.ListenAndServe())
}

// handler appends the text of each Slack message posted to path.
func handler(path string) http.Handler {
	var mu sync.Mutex
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var m struct {
			Text string `json:"text"`
		}
		b, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		if err != nil || json.Unmarshal(b, &m) != nil || r.Method != http.MethodPost {
			http.Error(w, "post a Slack message as JSON", http.StatusBadRequest)
			return
		}
		mu.Lock()
		defer mu.Unlock()
		f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600) // #nosec G304 -- the file named on the command line
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		_, err = fmt.Fprintf(f, "%s\n\n", m.Text)
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		_, _ = io.WriteString(w, "ok")
	})
}
