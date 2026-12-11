package main

import (
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

const testToken = "registration-test-key"

func TestRegistrationRejectsWrongKeyAndInvalidPrefix(t *testing.T) {
	handler := newServer(t.TempDir(), t.TempDir(), testToken)

	requireStatus(t, registerPrefix(handler, "demo", ""), http.StatusUnauthorized)
	requireStatus(t, registerPrefix(handler, "demo", "wrong-key"), http.StatusUnauthorized)
	requireStatus(t, registerPrefix(handler, "../demo", testToken), http.StatusBadRequest)
	requireStatus(t, getPath(handler, "/demo/"), http.StatusNotFound)
}

func TestRegistrationExpires24HoursAfterLastRenewal(t *testing.T) {
	dataDir, tunnelsDir := t.TempDir(), t.TempDir()
	synctest.Test(t, func(t *testing.T) {
		handler := newServer(dataDir, tunnelsDir, testToken)
		registeredAt := time.Now()
		first := registerPrefix(handler, "demo", testToken)
		requireStatus(t, first, http.StatusOK)
		requireExpiry(t, first, registeredAt.Add(24*time.Hour))

		time.Sleep(23 * time.Hour)
		renewedAt := time.Now()
		renewal := registerPrefix(handler, "demo", testToken)
		requireStatus(t, renewal, http.StatusOK)
		requireExpiry(t, renewal, renewedAt.Add(24*time.Hour))

		time.Sleep(time.Hour)
		requireStatus(t, getPath(handler, "/demo/"), http.StatusServiceUnavailable)
		time.Sleep(23 * time.Hour)
		requireStatus(t, getPath(handler, "/demo/"), http.StatusNotFound)
	})
}

func TestRoutingUsesActiveRegistrationAndReachableTunnel(t *testing.T) {
	dataDir := t.TempDir()
	// Unix socket paths have a short length limit on macOS.
	tunnelsDir, err := os.MkdirTemp("/tmp", "puppet-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(tunnelsDir) })
	serveTunnel(t, filepath.Join(tunnelsDir, "root.sock"), "root")
	stopDemo := serveTunnel(t, filepath.Join(tunnelsDir, "route-demo.sock"), "demo")
	handler := newServer(dataDir, tunnelsDir, testToken)

	requireStatus(t, getPath(handler, "/demo/api?limit=1"), http.StatusNotFound)
	requireStatus(t, registerPrefix(handler, "", testToken), http.StatusOK)
	requireBody(t, getPath(handler, "/demo/api?limit=1"), "root /demo/api?limit=1\n")
	requireStatus(t, registerPrefix(handler, "demo", testToken), http.StatusOK)
	// A new handler represents a restart with the same registration volume.
	handler = newServer(dataDir, tunnelsDir, testToken)
	requireBody(t, getPath(handler, "/demo/api?limit=1"), "demo /api?limit=1\n")
	requireBody(t, getPath(handler, "/assets/app.js"), "root /assets/app.js\n")

	stopDemo()
	requireStatus(t, getPath(handler, "/demo/"), http.StatusServiceUnavailable)
	requireBody(t, getPath(handler, "/assets/app.js"), "root /assets/app.js\n")
}

func registerPrefix(handler http.Handler, prefix, token string) *httptest.ResponseRecorder {
	form := url.Values{"prefix": {prefix}}
	req := httptest.NewRequest(http.MethodPost, "/_puppet/register", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, req)
	return response
}

func getPath(handler http.Handler, path string) *httptest.ResponseRecorder {
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, path, nil))
	return response
}

func requireStatus(t *testing.T, response *httptest.ResponseRecorder, want int) {
	t.Helper()
	if response.Code != want {
		t.Fatalf("HTTP status %d, want %d. Body: %s", response.Code, want, response.Body)
	}
}

func requireBody(t *testing.T, response *httptest.ResponseRecorder, want string) {
	t.Helper()
	requireStatus(t, response, http.StatusOK)
	if got := response.Body.String(); got != want {
		t.Fatalf("response body %q, want %q", got, want)
	}
}

func requireExpiry(t *testing.T, response *httptest.ResponseRecorder, want time.Time) {
	t.Helper()
	var result struct {
		ExpiresAt time.Time `json:"expiresAt"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if !result.ExpiresAt.Equal(want) {
		t.Fatalf("expiration %v, want %v", result.ExpiresAt, want)
	}
}

func serveTunnel(t *testing.T, socketPath, name string) func() {
	t.Helper()
	listener, err := net.Listen("unix", socketPath)
	if err != nil {
		t.Fatal(err)
	}
	origin := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, "%s %s\n", name, r.URL.RequestURI())
	})}
	go func() { _ = origin.Serve(listener) }()
	stop := func() { _ = origin.Close() }
	t.Cleanup(stop)
	return stop
}
