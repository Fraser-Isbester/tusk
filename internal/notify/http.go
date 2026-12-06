package notify

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// transport POSTs a JSON body to one configured endpoint. The URL and headers
// are secrets: nothing in this file may put them in an error or a log line.
type transport struct {
	url     string
	headers map[string]string
	client  *http.Client
	now     func() time.Time // for the HTTP-date form of Retry-After
}

// newClient copies tmpl (or a default client) with redirects disabled and the
// notifier's timeout. A redirect target is not operator-configured, so it is
// never followed: following one could carry the request (and its credential
// headers) to a host the operator never named.
func newClient(tmpl *http.Client, timeout time.Duration) *http.Client {
	c := &http.Client{}
	if tmpl != nil {
		cp := *tmpl
		c = &cp
	}
	c.Timeout = timeout
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return c
}

func (t *transport) post(ctx context.Context, body []byte) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, t.url, bytes.NewReader(body))
	if err != nil {
		return &DeliveryError{Err: fmt.Errorf("building request: %s", t.scrub(err))}
	}
	req.Header.Set("User-Agent", "tuskd")
	for k, v := range t.headers {
		req.Header.Set(k, v)
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := t.client.Do(req) //nolint:gosec // SSRF: the URL is operator-configured and validated at config load; redirects are disabled
	if err != nil {
		return &DeliveryError{
			Err: fmt.Errorf("request failed: %s", t.scrub(err)),
			// Our own context ending means shutdown, not a flaky endpoint.
			Retryable: !errors.Is(err, context.Canceled),
		}
	}
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))

	code := resp.StatusCode
	switch {
	case code >= 200 && code < 300:
		return nil
	case code == http.StatusTooManyRequests || code >= 500:
		return &DeliveryError{
			Err:        fmt.Errorf("endpoint returned status %d", code),
			Retryable:  true,
			RetryAfter: parseRetryAfter(resp.Header.Get("Retry-After"), t.now()),
		}
	case code >= 300 && code < 400:
		return &DeliveryError{Err: fmt.Errorf("endpoint returned redirect status %d; redirects are not followed", code)}
	default:
		return &DeliveryError{Err: fmt.Errorf("endpoint returned status %d", code)}
	}
}

// scrub renders err without the request URL. *url.Error quotes the full URL,
// which for a webhook is the credential.
func (t *transport) scrub(err error) string {
	var ue *url.Error
	if errors.As(err, &ue) {
		err = ue.Err
	}
	s := err.Error()
	if t.url != "" {
		s = strings.ReplaceAll(s, t.url, "[redacted]")
	}
	return s
}

// parseRetryAfter understands both delta-seconds and HTTP-date forms.
func parseRetryAfter(v string, now time.Time) time.Duration {
	v = strings.TrimSpace(v)
	if v == "" {
		return 0
	}
	if secs, err := strconv.Atoi(v); err == nil {
		if secs < 0 {
			return 0
		}
		return time.Duration(secs) * time.Second
	}
	if t, err := http.ParseTime(v); err == nil {
		return max(0, t.Sub(now))
	}
	return 0
}
