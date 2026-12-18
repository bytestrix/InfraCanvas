package cmd

import (
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type failingBody struct{}

func (failingBody) Read([]byte) (int, error) { return 0, errors.New("read failed") }
func (failingBody) Close() error             { return nil }

// TestPublicIPHelpersStubsTransport redirects every HTTP call made by the
// metadata/echo helpers to an in-memory transport. No external network is used.
func TestPublicIPHelpersStubsTransport(t *testing.T) {
	oldTransport := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = oldTransport })

	const goodIP = "203.0.113.5"
	mode := "good"
	http.DefaultTransport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		resp := &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{},
			Body:       io.NopCloser(strings.NewReader(goodIP)),
			Request:    req,
		}
		switch {
		case mode == "bad":
			resp.StatusCode = http.StatusServiceUnavailable
		case mode == "broken-body":
			resp.Body = failingBody{}
		case req.URL.Path == "/latest/api/token":
			if mode == "no-aws-token" {
				resp.Body = io.NopCloser(strings.NewReader(""))
			} else {
				resp.Body = io.NopCloser(strings.NewReader("aws-token"))
			}
		case req.URL.Host == "api.ipify.org" && mode == "bad-ip":
			resp.Body = io.NopCloser(strings.NewReader("not-an-ip"))
		}
		return resp, nil
	})

	if got := azurePublicIP(); got != goodIP {
		t.Errorf("azurePublicIP() = %q, want %q", got, goodIP)
	}
	if got := awsPublicIP(); got != goodIP {
		t.Errorf("awsPublicIP() = %q, want %q", got, goodIP)
	}
	if got := gcpPublicIP(); got != goodIP {
		t.Errorf("gcpPublicIP() = %q, want %q", got, goodIP)
	}
	if got := echoServicePublicIP(); got != goodIP {
		t.Errorf("echoServicePublicIP() = %q, want %q", got, goodIP)
	}
	if got := detectPublicIP(); got != goodIP {
		t.Errorf("detectPublicIP() = %q, want %q", got, goodIP)
	}

	mode = "no-aws-token"
	if got := awsPublicIP(); got != "" {
		t.Errorf("awsPublicIP without token = %q", got)
	}

	mode = "bad-ip"
	if got := echoServicePublicIP(); got != "" {
		t.Errorf("echoServicePublicIP with garbage = %q", got)
	}

	mode = "bad"
	if got := detectPublicIP(); got != "" {
		t.Errorf("detectPublicIP when metadata fails = %q", got)
	}

	// A response body that fails while being read produces an empty result.
	mode = "broken-body"
	req, err := http.NewRequest(http.MethodGet, "http://example.test", nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := httpGetWithTimeout(req, time.Second); got != "" {
		t.Errorf("httpGetWithTimeout with failing body = %q", got)
	}
}
