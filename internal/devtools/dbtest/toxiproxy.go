// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

//go:build integration

package dbtest

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"
)

const (
	toxiproxyImage = "ghcr.io/shopify/toxiproxy:2.12.0"
	toxiproxyAPI   = "8474/tcp"
	// maxProxies is how many proxies one server may have: their ports are
	// published when its container starts.
	maxProxies = 4
)

// Toxiproxy is a running toxiproxy server: TCP proxies whose connections
// tests can slow down, cut and block.
type Toxiproxy struct {
	container testcontainers.Container
	api       string
	proxies   int
}

// Proxy is one proxy of a Toxiproxy.
type Proxy struct {
	// Addr is the host:port that reaches the upstream through the proxy.
	Addr string
	url  string
}

// Toxic is a fault toxiproxy applies: its type, such as latency or
// reset_peer, the direction it acts on (upstream or downstream) and its
// settings. See https://github.com/Shopify/toxiproxy#toxics.
type Toxic struct {
	Type       string         `json:"type"`
	Stream     string         `json:"stream"`
	Attributes map[string]any `json:"attributes"`
}

// StartToxiproxy starts toxiproxy and stops it when the test finishes.
func StartToxiproxy(t testing.TB) *Toxiproxy {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), startTimeout)
	defer cancel()
	ports := []string{toxiproxyAPI}
	for i := range maxProxies {
		ports = append(ports, proxyPort(i)+"/tcp")
	}
	c, err := testcontainers.Run(ctx, toxiproxyImage, testcontainers.WithExposedPorts(ports...),
		testcontainers.WithWaitStrategy(wait.ForHTTP("/version").WithPort(toxiproxyAPI)))
	testcontainers.CleanupContainer(t, c)
	if err != nil {
		t.Fatalf("start toxiproxy: %v", err)
	}
	api, err := c.PortEndpoint(ctx, toxiproxyAPI, "http")
	if err != nil {
		t.Fatalf("toxiproxy address: %v", err)
	}
	return &Toxiproxy{container: c, api: api}
}

func proxyPort(i int) string { return strconv.Itoa(8600 + i) }

// Proxy adds a proxy to upstream, the host:port of another container
// (InternalAddr).
func (x *Toxiproxy) Proxy(t testing.TB, upstream string) *Proxy {
	t.Helper()
	if x.proxies == maxProxies {
		t.Fatalf("a Toxiproxy has at most %d proxies", maxProxies)
	}
	port := proxyPort(x.proxies)
	name := "p" + strconv.Itoa(x.proxies)
	x.proxies++
	if err := call(http.MethodPost, x.api+"/proxies", map[string]any{
		"name": name, "listen": "0.0.0.0:" + port, "upstream": upstream, "enabled": true,
	}); err != nil {
		t.Fatalf("add a proxy to %s: %v", upstream, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	addr, err := x.container.PortEndpoint(ctx, port+"/tcp", "")
	if err != nil {
		t.Fatalf("proxy address: %v", err)
	}
	return &Proxy{Addr: addr, url: x.api + "/proxies/" + name}
}

// Add applies a fault to the proxy's connections until Clear.
func (p *Proxy) Add(x Toxic) error { return call(http.MethodPost, p.url+"/toxics", x) }

// Down closes the proxy's connections and refuses new ones until Clear.
func (p *Proxy) Down() error { return call(http.MethodPost, p.url, map[string]any{"enabled": false}) }

// Clear removes every fault.
func (p *Proxy) Clear() error {
	resp, err := http.Get(p.url + "/toxics")
	if err != nil {
		return err
	}
	var toxics []struct {
		Name string `json:"name"`
	}
	err = json.NewDecoder(resp.Body).Decode(&toxics)
	_ = resp.Body.Close()
	if err != nil {
		return err
	}
	for _, x := range toxics {
		if err := call(http.MethodDelete, p.url+"/toxics/"+x.Name, nil); err != nil {
			return err
		}
	}
	return call(http.MethodPost, p.url, map[string]any{"enabled": true})
}

// call makes one request of toxiproxy's API.
func call(method, url string, body any) error {
	var r io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		r = bytes.NewReader(b)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, url, r)
	if err != nil {
		return err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode >= 300 {
		msg, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("toxiproxy: %s: %s", resp.Status, msg)
	}
	return nil
}

// internalAddr is a container's address on the Docker network every test
// container shares, with one of its own ports.
func internalAddr(t testing.TB, c testcontainers.Container, port string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	ip, err := c.ContainerIP(ctx)
	if err != nil || ip == "" {
		t.Fatalf("container address: %q, %v", ip, err)
	}
	return net.JoinHostPort(ip, port)
}
