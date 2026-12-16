package vault

import (
	"bytes"
	"fmt"
	"io/ioutil"
	"net/http"
	"os"
	"strings"
	"testing"
)

type testTransport func(*http.Request) (*http.Response, error)

func (f testTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func testHosts(t *testing.T) string {
	t.Helper()
	f, err := ioutil.TempFile("", "vault-hosts-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Remove(f.Name()) })
	_, err = f.WriteString("192.0.2.10 Vault.example.test\n192.0.2.20 vault.example.test\n192.0.2.10 vault.example.test\n#192.0.2.30 vault.example.test\ninvalid vault.example.test\n")
	if err != nil {
		f.Close()
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	return f.Name()
}

func TestHostsMultipleIPs(t *testing.T) {
	c := New(WithHostsPath(testHosts(t)))
	endpoints := c.Endpoints()
	if len(endpoints) != 2 || endpoints[0].IP != "192.0.2.10" || endpoints[1].IP != "192.0.2.20" {
		t.Fatalf("unexpected endpoints: %+v", endpoints)
	}
	if c.clientFor(endpoints[0]) == c.clientFor(endpoints[1]) {
		t.Fatal("different IPs must have independent HTTP clients")
	}
	client := c.clientFor(endpoints[0])
	if client.Transport.(*http.Transport).Proxy != nil {
		t.Fatal("Vault endpoint must use direct routing")
	}
	if client.CheckRedirect(nil, nil) != http.ErrUseLastResponse {
		t.Fatal("redirect must be handled by endpoint failover")
	}
}

func TestEndpointFailover(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
	}{
		{"network", 0, ""},
		{"redirect", 307, ""},
		{"bad request", 400, ""},
		{"not found", 404, ""},
		{"rate limit", 429, ""},
		{"unavailable", 503, ""},
		{"malformed", 200, "not JSON"},
		{"empty", 200, "{\"data\":{}}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var log bytes.Buffer
			calls := 0
			httpClient := &http.Client{Transport: testTransport(func(req *http.Request) (*http.Response, error) {
				calls++
				if calls == 1 {
					if tc.status == 0 {
						return nil, fmt.Errorf("simulated network failure")
					}
					return &http.Response{StatusCode: tc.status, Body: ioutil.NopCloser(strings.NewReader(tc.body)), Header: make(http.Header)}, nil
				}
				return &http.Response{StatusCode: 200, Body: ioutil.NopCloser(strings.NewReader("{\"data\":{\"data\":{\"key\":\"test-value\"}}}")), Header: make(http.Header)}, nil
			})}
			c := New(WithHostsPath(testHosts(t)), WithHTTPClient(httpClient), WithDiagnostics(&log))
			data, err := c.Get("example", "test")
			if err != nil || data["key"] != "test-value" || calls != 2 {
				t.Fatalf("expected successful failover: calls=%d err=%v", calls, err)
			}
			if !strings.Contains(log.String(), "192.0.2.10") || !strings.Contains(log.String(), "192.0.2.20") || strings.Contains(log.String(), "test-value") {
				t.Fatalf("unexpected endpoint diagnostics: %s", log.String())
			}
		})
	}
}

func TestAuthorizationDenialStopsFailover(t *testing.T) {
	for _, status := range []int{401, 403} {
		calls := 0
		httpClient := &http.Client{Transport: testTransport(func(req *http.Request) (*http.Response, error) {
			calls++
			return &http.Response{StatusCode: status, Body: ioutil.NopCloser(strings.NewReader("private response body")), Header: make(http.Header)}, nil
		})}
		c := New(WithHostsPath(testHosts(t)), WithHTTPClient(httpClient))
		_, err := c.Get("example", "test")
		if err == nil || calls != 1 || !strings.Contains(err.Error(), fmt.Sprint(status)) || strings.Contains(err.Error(), "private response body") {
			t.Fatalf("unexpected authorization handling: calls=%d err=%v", calls, err)
		}
	}
}

func TestAllEndpointsFailedIncludesIPs(t *testing.T) {
	httpClient := &http.Client{Transport: testTransport(func(req *http.Request) (*http.Response, error) {
		return nil, fmt.Errorf("simulated network failure")
	})}
	c := New(WithHostsPath(testHosts(t)), WithHTTPClient(httpClient))
	_, err := c.Get("example", "test")
	if err == nil || !strings.Contains(err.Error(), "192.0.2.10") || !strings.Contains(err.Error(), "192.0.2.20") {
		t.Fatalf("missing endpoint failures: %v", err)
	}
}
