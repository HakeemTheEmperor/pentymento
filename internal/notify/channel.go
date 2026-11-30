// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

package notify

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/HakeemTheEmperor/pentymento/internal/config"
	"github.com/HakeemTheEmperor/pentymento/internal/secrets"
)

// Schema names the webhook payload's version (PRD 7.12): fields are only
// ever added within a version.
const Schema = "pentym.alert/v1"

// SignatureHeader carries a webhook payload's HMAC.
const SignatureHeader = "X-Pentym-Signature"

// requestTimeout bounds one delivery attempt.
const requestTimeout = 10 * time.Second

// Payload is a webhook's JSON body.
type Payload struct {
	Schema string `json:"schema"`
	// ID names the delivery: retries of one message keep it, so receivers
	// can drop duplicates.
	ID string `json:"id"`
	Alert
	// Text is the alert as pentym prints it.
	Text    string `json:"text"`
	Version string `json:"pentym_version,omitempty"`
}

// Sign returns the X-Pentym-Signature value for a body sent at t:
// t=<unix seconds>,v1=<hex HMAC-SHA256 of "<t>.<body>">. Receivers
// recompute it and reject old timestamps, so a request cannot be
// replayed later.
func Sign(key []byte, t time.Time, body []byte) string {
	ts := strconv.FormatInt(t.Unix(), 10)
	m := hmac.New(sha256.New, key)
	m.Write([]byte(ts + "."))
	m.Write(body)
	return "t=" + ts + ",v1=" + hex.EncodeToString(m.Sum(nil))
}

// Verify checks a signature header against a body, accepting timestamps
// within tolerance of now. Receivers written in Go can use it.
func Verify(key []byte, header string, body []byte, now time.Time, tolerance time.Duration) error {
	var ts, sig string
	for _, part := range strings.Split(header, ",") {
		k, v, _ := strings.Cut(strings.TrimSpace(part), "=")
		switch k {
		case "t":
			ts = v
		case "v1":
			sig = v
		}
	}
	n, err := strconv.ParseInt(ts, 10, 64)
	if err != nil || sig == "" {
		return errors.New("malformed signature header")
	}
	t := time.Unix(n, 0)
	if d := now.Sub(t); d > tolerance || d < -tolerance {
		return errors.New("signature timestamp outside the tolerance")
	}
	want := Sign(key, t, body)
	if !hmac.Equal([]byte(want), []byte("t="+ts+",v1="+sig)) {
		return errors.New("signature does not match")
	}
	return nil
}

// sender delivers to channels.
type sender struct {
	client   *http.Client
	resolver secrets.Resolver
	version  string
	now      func() time.Time
}

// send delivers one message to its channel. Its error never holds the
// channel's URL or secret.
func (s sender) send(ctx context.Context, name string, ch config.Channel, m message) error {
	u, err := s.resolver.Resolve(ctx, "", ch.URL)
	if err != nil {
		return fmt.Errorf("resolve the URL of channel %s: %w", name, err)
	}
	defer u.Clear()
	raw := string(u.Expose())
	if err := checkURL(raw); err != nil {
		return fmt.Errorf("channel %s: %w", name, err)
	}
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	var req *http.Request
	switch ch.Type {
	case config.ChannelHeartbeat:
		req, err = http.NewRequestWithContext(ctx, http.MethodGet, raw, nil)
	case config.ChannelSlack:
		body, _ := json.Marshal(map[string]string{"text": slackText(m.Alert)})
		req, err = http.NewRequestWithContext(ctx, http.MethodPost, raw, bytes.NewReader(body))
		if req != nil {
			req.Header.Set("Content-Type", "application/json")
		}
	default:
		var body []byte
		body, err = json.Marshal(Payload{Schema: Schema, ID: m.ID, Alert: m.Alert, Text: m.Alert.Text(), Version: s.version})
		if err != nil {
			return err
		}
		req, err = http.NewRequestWithContext(ctx, http.MethodPost, raw, bytes.NewReader(body))
		if err == nil {
			req.Header.Set("Content-Type", "application/json")
			if !ch.Secret.IsZero() {
				key, kerr := s.resolver.Resolve(ctx, "", ch.Secret)
				if kerr != nil {
					return fmt.Errorf("resolve the signing secret of channel %s: %w", name, kerr)
				}
				req.Header.Set(SignatureHeader, Sign(key.Expose(), s.now(), body))
				key.Clear()
			}
		}
	}
	if err != nil {
		return fmt.Errorf("channel %s: the URL is not valid", name)
	}
	req.Header.Set("User-Agent", "pentym/"+s.version)
	resp, err := s.client.Do(req)
	if err != nil {
		// A url.Error quotes the URL, which is the secret: keep only the
		// cause.
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return fmt.Errorf("channel %s: %w", name, secrets.ScrubError(err, u))
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	_ = resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return fmt.Errorf("channel %s answered %s", name, resp.Status)
	}
	return nil
}

// checkURL allows https, and http only on the loopback interface.
func checkURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return errors.New("the URL is not valid")
	}
	switch u.Scheme {
	case "https":
		return nil
	case "http":
		host := u.Hostname()
		if ip := net.ParseIP(host); host == "localhost" || (ip != nil && ip.IsLoopback()) {
			return nil
		}
	}
	return errors.New("the URL must use https (plain http only on the loopback interface)")
}

// slackText formats an alert for Slack's mrkdwn.
func slackText(a Alert) string {
	icon := map[string]string{"critical": ":red_circle:", "warning": ":large_orange_circle:", "info": ":large_blue_circle:"}[a.Severity]
	fact := a.Fact
	switch a.Kind {
	case KindResolved:
		icon = ":white_check_mark:"
		fact = "resolved: " + fact
	case KindTest:
		fact = "test: " + fact
	}
	var b strings.Builder
	b.WriteString(icon + " ")
	if a.Target != "" {
		b.WriteString("*" + slackEscape(a.Target) + "*: ")
	}
	b.WriteString(slackEscape(fact))
	if a.Repeats > 0 {
		fmt.Fprintf(&b, " (and %d more %s in the last hour)", a.Repeats, plural(a.Repeats, "time", "times"))
	}
	if a.Impact != "" && a.Kind != KindResolved {
		b.WriteString("\n_" + slackEscape(a.Impact) + "_")
	}
	if a.Next != "" && a.Kind != KindResolved {
		b.WriteString("\n→ " + slackEscape(a.Next))
	}
	return b.String()
}

// slackEscape escapes the characters Slack gives meaning to.
func slackEscape(s string) string {
	return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;").Replace(s)
}
