package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func shortDataDir(t *testing.T) string {
	t.Helper()
	// macOS test directories can exceed the Unix socket address limit.
	dir, err := os.MkdirTemp("/tmp", "fresh-test-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return dir
}

func openTestStore(t *testing.T, dir string) *store {
	t.Helper()
	s, err := openStore(dir, "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func createRequest(t *testing.T, name string) *http.Request {
	t.Helper()
	var b bytes.Buffer
	form := multipart.NewWriter(&b)
	if err := form.WriteField("name", name); err != nil {
		t.Fatal(err)
	}
	f, err := form.CreateFormFile("photos", "缝纫盒.png")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.Write(makePhoto(t)); err != nil {
		t.Fatal(err)
	}
	if err = form.Close(); err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest("POST", "http://fresh.test/api/items", &b)
	r.Header.Set("Content-Type", form.FormDataContentType())
	r.SetBasicAuth("fresh", "secret")
	r.Header.Set("Origin", "http://fresh.test")
	return r
}

func doWeb(t *testing.T, h http.Handler, method, path, body string, want int) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(method, "http://fresh.test"+path, strings.NewReader(body))
	r.SetBasicAuth("fresh", "secret")
	r.Header.Set("Origin", "http://fresh.test")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != want {
		t.Fatalf("%s %s: got %d, want %d: %s", method, path, w.Code, want, w.Body.String())
	}
	return w
}

func TestSharedStoreRestartAndRecipients(t *testing.T) {
	dir := shortDataDir(t)
	t.Setenv("FRESH_WEB_USER", "fresh")
	t.Setenv("FRESH_WEB_PASSWORD", "secret")
	t.Setenv("FRESH_WEB_PASSWORD_FILE", "")
	auth, err := readCredentials()
	if err != nil {
		t.Fatal(err)
	}
	socket := filepath.Join(dir, "web-bridge", "backend.sock")
	newBridge := func(user string) http.Handler {
		t.Helper()
		proxy, err := socketProxy(socket, user)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(proxy.Transport.(*http.Transport).CloseIdleConnections)
		return webHandler(auth, "", "", "", proxy)
	}
	bridge := newBridge("")
	doWeb(t, bridge, "GET", "/api/items", "", 503)
	start := func() (*store, func()) {
		t.Helper()
		s := openTestStore(t, dir)
		l, err := listenBridge(dir)
		if err != nil {
			s.lock.Close()
			t.Fatal(err)
		}
		server := newHTTPServer(s.webAPI(true))
		go server.Serve(l)
		return s, func() { server.Close(); s.lock.Close() }
	}
	s, stop := start()
	defer func() { stop() }()
	d, err := os.Stat(filepath.Dir(socket))
	if err != nil || d.Mode().Perm() != 0700 {
		t.Fatal(d, err)
	}
	so, err := os.Stat(socket)
	if err != nil || so.Mode().Perm() != 0600 || so.Mode()&os.ModeSocket == 0 {
		t.Fatal(so, err)
	}

	create := func(h http.Handler, name string) item {
		t.Helper()
		r := createRequest(t, name)
		r.Header.Set("Ugreen-User-Name", "伪造用户")
		r.Header.Set("Ugreen-User-Id", "0")
		r.Header.Set(recipientHeader, url.PathEscape("伪造收件人"))
		r.Header.Set("X-Forwarded-User", "伪造用户")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return savedItem(t, w, 201)
	}
	shared := create(bridge, "共享棉签")
	if shared.Recorder != "" || len(shared.Photos) != 1 {
		t.Fatal(shared)
	}
	// No recipient from the authorized browser is stored, even if it supplies
	// otherwise valid gateway or private-socket headers.
	configured := newBridge("家人")
	withRecipient := create(configured, "新毛巾")
	if withRecipient.Recorder != "家人" {
		t.Fatal(withRecipient)
	}
	native := savedItem(t, saveForm(t, s, "POST", "/api/items", stockFields()), 201)
	if native.Recorder != "other" {
		t.Fatal(native)
	}
	view := doWeb(t, bridge, "GET", "/api/items", "", 200)
	if !strings.Contains(view.Body.String(), native.ID) {
		t.Fatal(view.Body.String())
	}
	if view = call(s, "GET", "/api/items", "", "42"); !strings.Contains(view.Body.String(), shared.ID) {
		t.Fatal(view.Body.String())
	}
	if photo := doWeb(t, bridge, "GET", "/"+shared.Photos[0], "", 200); !bytes.Equal(photo.Body.Bytes(), makePhoto(t)) {
		t.Fatal("bridge returned different photo")
	}
	doWeb(t, configured, "POST", "/api/items/"+native.ID+"/consume", `{"usedPercent":73}`, 200)
	if got := s.items[native.ID]; got.UsedPercent != 73 || got.Recorder != "other" {
		t.Fatal(got)
	}
	if _, err := openStore(dir, "", "", ""); err == nil {
		t.Fatal("second store was opened")
	}
	stop()
	stop = func() {}
	doWeb(t, bridge, "GET", "/api/items", "", 503)
	s, stop = start()
	d2, err := os.Stat(filepath.Dir(socket))
	if err != nil || !os.SameFile(d, d2) {
		t.Fatal("bridge bind mount directory replaced", err)
	}
	view = doWeb(t, bridge, "GET", "/api/items", "", 200)
	var records struct{ Items []item }
	if err = json.Unmarshal(view.Body.Bytes(), &records); err != nil || len(records.Items) != 3 || s.items[native.ID].UsedPercent != 73 {
		t.Fatal(records, err)
	}
	// A password-authenticated standalone server uses a separate store even on
	// a machine that has the same environment and a running native instance.
	standalone := openTestStore(t, t.TempDir())
	defer standalone.lock.Close()
	web := webHandler(auth, "", "", "", standalone.webAPI(false))
	onlyWeb := create(web, "独立物品")
	if onlyWeb.Recorder != "" || len(standalone.items) != 1 || len(s.items) != 3 {
		t.Fatal(onlyWeb)
	}
}

func TestPrivateSocketPathFailuresAndStaleSocket(t *testing.T) {
	dir := shortDataDir(t)
	const filename = "backend.sock"
	bridgeDir := filepath.Join(dir, "web-bridge")
	if err := os.Mkdir(bridgeDir, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(bridgeDir, filename)
	if err := os.WriteFile(path, []byte("preserve"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := listenBridge(dir); err == nil {
		t.Fatal("unexpectedly replaced regular file")
	}
	b, err := os.ReadFile(path)
	if err != nil || string(b) != "preserve" {
		t.Fatal("regular file modified", err)
	}
	if err = os.Remove(path); err != nil {
		t.Fatal(err)
	}
	l, err := listenBridge(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = listenBridge(dir); err == nil {
		t.Fatal("unexpectedly replaced active socket")
	}
	l.SetUnlinkOnClose(false)
	if err = l.Close(); err != nil {
		t.Fatal(err)
	}
	l, err = listenBridge(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err = l.Close(); err != nil {
		t.Fatal(err)
	}
	if err = os.Remove(bridgeDir); err != nil {
		t.Fatal(err)
	}
	if err = os.Symlink(t.TempDir(), bridgeDir); err != nil {
		t.Fatal(err)
	}
	if _, err = listenBridge(dir); err == nil {
		t.Fatal("unexpectedly followed directory symlink")
	}
}

func TestBridgeRunNeverOpensStore(t *testing.T) {
	t.Setenv("FRESH_WEB_PASSWORD", "secret")
	t.Setenv("FRESH_WEB_PASSWORD_FILE", "")
	t.Setenv("FRESH_NAS_NOTIFY_USER", "")
	dir := shortDataDir(t)
	invalid := filepath.Join(dir, "not-a-store")
	if err := os.WriteFile(invalid, []byte("intact"), 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := run(ctx, config{mode: "bridge", host: "127.0.0.1", port: "0", data: invalid, socket: filepath.Join(dir, "missing.sock")}); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(invalid)
	if err != nil || string(data) != "intact" {
		t.Fatal(err)
	}
}

func TestNativeSurvivesUnavailableSocket(t *testing.T) {
	dir := shortDataDir(t)
	if err := os.WriteFile(filepath.Join(dir, "web-bridge"), []byte("preserve"), 0600); err != nil {
		t.Fatal(err)
	}
	// Reserve an available loopback port for the native HTTP listener.
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	host, port, err := net.SplitHostPort(l.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	l.Close()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- run(ctx, config{mode: "native", host: host, port: port, data: dir}) }()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()
	client := &http.Client{Timeout: time.Second}
	req, _ := http.NewRequest("GET", "http://"+net.JoinHostPort(host, port)+"/api/health", nil)
	req.Header.Set("Ugreen-User-Id", "42")
	for deadline := time.Now().Add(4 * time.Second); time.Now().Before(deadline); {
		if resp, err := client.Do(req); err == nil {
			io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
			if resp.StatusCode != 200 {
				t.Fatal(resp.StatusCode)
			}
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("native unavailable")
}
