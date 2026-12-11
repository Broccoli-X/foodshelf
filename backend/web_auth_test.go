package main

import (
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWebCredentialSources(t *testing.T) {
	const password = " local:test 密码 "
	t.Setenv("FRESH_WEB_USER", "")
	t.Setenv("FRESH_WEB_PASSWORD", "")
	t.Setenv("FRESH_WEB_PASSWORD_FILE", "")
	if _, err := readCredentials(); err == nil {
		t.Fatal("empty password accepted")
	}

	file := filepath.Join(t.TempDir(), "secret")
	if err := os.WriteFile(file, []byte(password+"\r\n"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FRESH_WEB_PASSWORD_FILE", file)
	auth, err := readCredentials()
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest("GET", "/", nil)
	r.SetBasicAuth("fresh", password)
	if !auth.accepts(r) {
		t.Fatal("file secret or default username did not round-trip")
	}
	r.SetBasicAuth("fresh", strings.TrimSpace(password))
	if auth.accepts(r) {
		t.Fatal("significant password spaces were trimmed")
	}

	t.Setenv("FRESH_WEB_PASSWORD", "environment-value")
	if _, err := readCredentials(); err == nil {
		t.Fatal("ambiguous password source accepted")
	}
	t.Setenv("FRESH_WEB_PASSWORD_FILE", "")
	t.Setenv("FRESH_WEB_USER", "family")
	auth, err = readCredentials()
	if err != nil {
		t.Fatal(err)
	}
	r.SetBasicAuth("family", "environment-value")
	if !auth.accepts(r) {
		t.Fatal("configured credentials did not round-trip")
	}
	t.Setenv("FRESH_WEB_USER", "one:two")
	if _, err := readCredentials(); err == nil {
		t.Fatal("ambiguous Basic username accepted")
	}
}

func TestWebLoginAndSameOrigin(t *testing.T) {
	t.Setenv("FRESH_WEB_USER", "family")
	t.Setenv("FRESH_WEB_PASSWORD", "test-only")
	t.Setenv("FRESH_WEB_PASSWORD_FILE", "")
	auth, err := readCredentials()
	if err != nil {
		t.Fatal(err)
	}
	static := t.TempDir()
	if err = os.WriteFile(filepath.Join(static, "index.html"), []byte("home"), 0600); err != nil {
		t.Fatal(err)
	}
	s, err := openStore(t.TempDir(), "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	defer s.lock.Close()
	handler := webHandler(auth, "/fresh", static, "", s.webAPI(false))
	for _, path := range []string{"/", "/fresh", "/fresh/", "/fresh/api/health", "/api/items", "/api/items/id/photos/0", "/missing"} {
		for _, basic := range [][2]string{{"", ""}, {"wrong", "test-only"}, {"family", "wrong"}} {
			r := httptest.NewRequest("GET", "http://nas.test"+path, nil)
			r.Header.Set("Ugreen-User-Id", "0")
			if basic[0] != "" {
				r.SetBasicAuth(basic[0], basic[1])
			}
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, r)
			if w.Code != 401 || !strings.HasPrefix(w.Header().Get("WWW-Authenticate"), "Basic ") {
				t.Fatalf("unchallenged route %s: status %d", path, w.Code)
			}
		}
	}
	for _, tc := range []struct{ path, want string }{{"/fresh/", "home"}, {"/fresh/api/health", `"status":"ok"`}} {
		r := httptest.NewRequest("GET", "http://nas.test"+tc.path, nil)
		r.SetBasicAuth("family", "test-only")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != 200 || !strings.Contains(w.Body.String(), tc.want) {
			t.Fatal(tc.path, w)
		}
	}

	for _, tc := range []struct {
		origin, referer, site, public string
		allow                         bool
	}{
		{"http://nas.test", "", "same-origin", "", true},
		{"http://other.test", "", "", "", false},
		{"https://nas.test", "", "", "", false},
		{"null", "", "", "", false},
		{"", "http://nas.test/list", "", "", true},
		{"", "http://other.test/list", "", "", false},
		{"", "", "cross-site", "", false}, {"", "", "same-site", "", false},
		{"https://public.test", "", "same-origin", "https://public.test", true},
		{"https://self-declared.test", "", "", "", false},
	} {
		r := httptest.NewRequest("PUT", "http://nas.test/api/categories/snacks", strings.NewReader(`{"name":"零食"}`))
		r.SetBasicAuth("family", "test-only")
		r.Header.Set("Origin", tc.origin)
		r.Header.Set("Referer", tc.referer)
		r.Header.Set("Sec-Fetch-Site", tc.site)
		r.Header.Set("X-Forwarded-Host", "self-declared.test")
		r.Header.Set("X-Forwarded-Proto", "https")
		w := httptest.NewRecorder()
		webHandler(auth, "", static, tc.public, s.webAPI(false)).ServeHTTP(w, r)
		want := http.StatusForbidden
		if tc.allow {
			want = http.StatusOK
		}
		if w.Code != want {
			t.Errorf("write %v returned %d, want %d", tc, w.Code, want)
		}
	}
}

func TestPrivateRecipientAndProxyHeaders(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "fresh-auth-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	socket := filepath.Join(dir, "backend.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	seen := make(chan *http.Request, 2)
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/redirect-target" {
			w.WriteHeader(http.StatusOK)
			return
		}
		seen <- r
		w.Header().Set("Location", "/api/redirect-target")
		w.WriteHeader(http.StatusTemporaryRedirect)
	})}
	done := make(chan error, 1)
	go func() { done <- server.Serve(listener) }()
	t.Cleanup(func() {
		server.Close()
		if err := <-done; err != nil && !errors.Is(err, http.ErrServerClosed) {
			t.Error(err)
		}
	})

	for _, recipient := range []string{"", "小林"} {
		proxy, err := socketProxy(socket, recipient)
		if err != nil {
			t.Fatal(err)
		}
		r := httptest.NewRequest("GET", "http://web.test/api/items?id=3", nil)
		r.SetBasicAuth("web-account", "test-password")
		r.AddCookie(&http.Cookie{Name: "session", Value: "test-session"})
		r.Header.Set(recipientHeader, "stranger")
		r.Header.Set("Ugreen-User-Name", "stranger")
		r.Header.Set("Ugreen-User-Id", "99")
		r.Header.Set("X-Forwarded-User", "stranger")
		r.Header.Set("Forwarded", "for=client")
		r.Header.Set("Range", "bytes=0-99")
		w := httptest.NewRecorder()
		proxy.ServeHTTP(w, r)
		proxy.Transport.(*http.Transport).CloseIdleConnections()
		if w.Code != 307 || w.Header().Get("Location") != "/api/redirect-target" {
			t.Fatal("upstream redirect changed", w)
		}
		got := <-seen
		if got.URL.RequestURI() != "/api/items?id=3" || got.Host != "localhost" || got.Header.Get("Range") != "bytes=0-99" {
			t.Fatal("upstream request", got.URL, got.Host)
		}
		for _, key := range []string{"Authorization", "Cookie", "Ugreen-User-Id", "Ugreen-User-Name", "X-Forwarded-User", "X-Forwarded-For", "Forwarded"} {
			if len(got.Header.Values(key)) != 0 {
				t.Errorf("unexpected forwarded header %s", key)
			}
		}
		if got.Header.Get(recipientHeader) != url.PathEscape(recipient) {
			t.Errorf("recipient is not the configured account for %q", recipient)
		}
	}

	s := &store{}
	for _, target := range []string{"@all", "@admins", "one,two", "two\nusers"} {
		if _, err := socketProxy(socket, target); err == nil {
			t.Errorf("invalid bridge recipient accepted: %q", target)
		}
		r := httptest.NewRequest("GET", "/api/health", nil)
		r.Header.Set(recipientHeader, url.PathEscape(target))
		w := httptest.NewRecorder()
		s.webAPI(true).ServeHTTP(w, r)
		if w.Code != 400 {
			t.Errorf("invalid private recipient accepted: %q", target)
		}
		w = httptest.NewRecorder()
		s.webAPI(false).ServeHTTP(w, r)
		if w.Code != 200 {
			t.Errorf("standalone mode consulted client recipient, status %d", w.Code)
		}
	}
}
