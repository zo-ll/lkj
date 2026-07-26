package output

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// HTTP posts transcripts to an agent endpoint.
//
// The body is transcribed speech, so the sink is deliberately strict about
// where it will send it: only http and https, no redirects, and plaintext only
// to loopback unless the user opts in.
type HTTP struct {
	URL    string
	Client *http.Client
	// Headers are sent with every request, so credentials need not be put in
	// the URL where they would end up in the config file.
	Headers map[string]string
	// AllowInsecure permits plaintext http to a non-loopback host. Off by
	// default: transcripts would cross the network in the clear.
	AllowInsecure bool
}

type httpPayload struct {
	Text string `json:"text"`
}

// CheckHTTPURL validates a sink URL at startup, so a bad endpoint fails before
// an utterance is recorded rather than after.
func CheckHTTPURL(raw string, allowInsecure bool) error {
	if raw == "" {
		return errors.New("http output requires a url")
	}
	parsed, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("http sink url: %w", err)
	}
	switch parsed.Scheme {
	case "https":
		return nil
	case "http":
		if allowInsecure || isLoopback(parsed.Hostname()) {
			return nil
		}
		return fmt.Errorf("http sink refuses plaintext to %q: transcripts would cross the network unencrypted; "+
			"use https or set http_allow_insecure", parsed.Host)
	default:
		return fmt.Errorf("http sink supports only http and https, not %q", parsed.Scheme)
	}
}

func isLoopback(host string) bool {
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func (h HTTP) Send(ctx context.Context, text string) error {
	if err := CheckHTTPURL(h.URL, h.AllowInsecure); err != nil {
		return err
	}

	client := h.Client
	if client == nil {
		client = &http.Client{Timeout: 15 * time.Second}
	}
	if client.CheckRedirect == nil {
		// A configured endpoint could answer 307/308 and have the transcript
		// re-sent to somewhere else entirely.
		client = &http.Client{
			Timeout:   client.Timeout,
			Transport: client.Transport,
			Jar:       client.Jar,
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				return fmt.Errorf("http sink refuses redirect to %s: the transcript would be sent to another destination", req.URL.Redacted())
			},
		}
	}

	body, err := json.Marshal(httpPayload{Text: text})
	if err != nil {
		return err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, h.URL, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("content-type", "application/json")
	for name, value := range h.Headers {
		req.Header.Set(name, value)
	}

	res, err := client.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()

	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return fmt.Errorf("http sink returned %s", res.Status)
	}
	return nil
}
