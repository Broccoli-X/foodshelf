package main

import (
	"bytes"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
)

func TestExpiry(t *testing.T) {
	for _, v := range []struct {
		start      string
		count      int
		unit, want string
	}{
		{"2024-01-31", 1, "months", "2024-02-29"}, {"2023-01-31", 1, "months", "2023-02-28"},
		{"2024-02-29", 1, "years", "2025-02-28"}, {"2024-02-28", 1, "days", "2024-02-29"},
		{"2026-12-31", 1, "days", "2027-01-01"}, {"2026-10-31", 3, "months", "2027-01-31"},
		{"2025-02-29", 1, "years", ""}, {"0000-01-01", 1, "days", ""}, {"9999-12-31", 1, "days", ""},
		{"2026-01-01", -1, "months", ""}, {"2026-01-01", 1, "weeks", ""},
	} {
		got, err := dateAfter(v.start, v.count, v.unit)
		if got != v.want || (err == nil) != (v.want != "") {
			t.Errorf("%+v: got %q, err %v", v, got, err)
		}
	}
	if date, err := dateAfter("2026-01-01", 0, "months"); err != nil || date != "" {
		t.Fatalf("no shelf life: got %q, %v", date, err)
	}
}

func makePhoto(t *testing.T) []byte {
	t.Helper()
	im := image.NewRGBA(image.Rect(0, 0, 3, 2))
	im.Set(0, 0, color.RGBA{R: 211, A: 255})
	var b bytes.Buffer
	if err := png.Encode(&b, im); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func upload(t *testing.T, s *store, photos ...[]byte) *httptest.ResponseRecorder {
	t.Helper()
	var body bytes.Buffer
	m := multipart.NewWriter(&body)
	for name, value := range map[string]string{"name": "牛奶", "productionDate": "2024-01-31", "shelfLife": "1", "unit": "months"} {
		if err := m.WriteField(name, value); err != nil {
			t.Fatal(err)
		}
	}
	for _, data := range photos {
		p, err := m.CreateFormFile("photos", "../../unsafe-name")
		if err != nil {
			t.Fatal(err)
		}
		if _, err = p.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	if err := m.Close(); err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest("POST", "http://nas.test/app/api/items", &body)
	r.Header.Set("Content-Type", m.FormDataContentType())
	r.Header.Set("Ugreen-User-Id", "0")
	r.Header.Set("Ugreen-User-Name", url.PathEscape("家人"))
	r.Header.Set("Origin", "http://nas.test")
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	return w
}

func call(s *store, method, path, body, uid string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, "http://nas.test"+path, strings.NewReader(body))
	if uid != "" {
		r.Header.Set("Ugreen-User-Id", uid)
	}
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	return w
}

func TestStoreLifecycle(t *testing.T) {
	data, static := t.TempDir(), t.TempDir()
	s, err := openStore(data, static, "/app", "")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { s.lock.Close() }()
	if _, err := openStore(data, static, "/app", ""); err == nil {
		t.Fatal("second writer opened the same directory")
	}
	photo := makePhoto(t)
	w := upload(t, s, photo, photo)
	if w.Code != 201 {
		t.Fatal(w.Code, w.Body.String())
	}
	var saved struct {
		Item item `json:"item"`
	}
	if err := json.NewDecoder(w.Body).Decode(&saved); err != nil {
		t.Fatal(err)
	}
	i := saved.Item
	if i.Recorder != "家人" || i.Name != "牛奶" || i.ExpiryDate != "2024-02-29" || len(i.Photos) != 2 || i.Consumed || !validID(i.ID) {
		t.Fatal(i)
	}
	if got := call(s, "GET", "/app/"+i.Photos[0], "", ""); got.Code != 401 {
		t.Fatal(got)
	}
	for _, p := range i.Photos {
		got := call(s, "GET", "/app/"+p, "", "42")
		if got.Code != 200 || !bytes.Equal(got.Body.Bytes(), photo) || got.Header().Get("Content-Type") != "image/png" {
			t.Fatal(got)
		}
	}
	endpoint := "/app/api/items/" + i.ID + "/consume"
	if got := call(s, "POST", endpoint, "", "42"); got.Code != 200 || !strings.Contains(got.Body.String(), `"consumed":true`) {
		t.Fatal(got)
	}
	s.lock.Close()
	s, err = openStore(data, static, "/app", "")
	if err != nil {
		t.Fatal(err)
	}
	if got := call(s, "GET", "/api/items", "", "0"); got.Code != 200 || !strings.Contains(got.Body.String(), `"consumed":true`) {
		t.Fatal(got)
	}
	if got := call(s, "POST", endpoint, `{"consumed":false}`, "0"); got.Code != 200 || !strings.Contains(got.Body.String(), `"consumed":false`) {
		t.Fatal(got)
	}
	if got := upload(t, s, photo, photo, photo); got.Code != 400 {
		t.Fatal(got)
	}
	if got := upload(t, s, []byte("<svg onload='alert(1)'></svg>")); got.Code != 400 {
		t.Fatal(got)
	}
	if got := upload(t, s, photo[:30]); got.Code != 400 {
		t.Fatal(got)
	}
	if len(s.items) != 1 {
		t.Fatal("Failed upload created a partial item")
	}
	var wait sync.WaitGroup
	for n := 0; n < 4; n++ {
		wait.Add(1)
		go func() {
			defer wait.Done()
			for n := 0; n < 3; n++ {
				if got := call(s, "GET", "/api/items", "", "0"); got.Code != 200 {
					t.Error(got)
				}
				if got := call(s, "POST", endpoint, `{"consumed":true}`, "0"); got.Code != 200 {
					t.Error(got)
				}
			}
		}()
	}
	wait.Wait()
}

func TestGatewayAuth(t *testing.T) {
	s, err := openStore(t.TempDir(), t.TempDir(), "", "")
	if err != nil {
		t.Fatal(err)
	}
	defer s.lock.Close()
	if w := call(s, "GET", "/api/health", "", ""); w.Code != http.StatusUnauthorized {
		t.Fatal(w)
	}
	for _, origin := range []string{"null", "http://foreign.test", "https://evil.nas.test"} {
		r := httptest.NewRequest("POST", "http://nas.test/api/items", nil)
		r.Header.Set("Origin", origin)
		r.Header.Set("Ugreen-User-Id", "0")
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		if w.Code != 403 {
			t.Error(origin, w)
		}
	}
	s.dev = true
	r := httptest.NewRequest("GET", "http://127.0.0.1:8080/api/health", nil)
	for _, peer := range []string{"127.0.0.1:1234", "192.168.1.9:1234"} {
		r.RemoteAddr = peer
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		if (w.Code == 200) != (peer == "127.0.0.1:1234") {
			t.Fatal(peer, w)
		}
	}
}

func TestGatewayRecipient(t *testing.T) {
	full := strings.Repeat("中", 64)
	for _, c := range []struct{ raw, want string }{
		{"user1", "user1"}, {"家人", "家人"}, {url.PathEscape("家人"), "家人"},
		{"", ""}, {url.PathEscape(full), full}, {strings.Repeat("中", 65), ""},
		{"%40admins", ""}, {"%2540admins", ""}, {"two%2Cnames", ""},
		{"alice%0abob", ""}, {"%FF", ""}, {"-user", ""},
	} {
		r := httptest.NewRequest("POST", "http://nas.test/api/items", nil)
		r.Header.Set("Ugreen-User-Id", "0")
		r.Header.Set("Ugreen-User-Name", c.raw)
		if got := recorder(r); got != c.want {
			t.Errorf("recipient %q = %q, want %q", c.raw, got, c.want)
		}
	}
	s, e := openStore(t.TempDir(), "", "", "")
	if e != nil {
		t.Fatal(e)
	}
	defer s.lock.Close()
	for _, name := range []string{"", "@users", "%40admins"} {
		r := httptest.NewRequest("POST", "http://nas.test/api/items", nil)
		r.Header.Set("Ugreen-User-Id", "0")
		r.Header.Set("Ugreen-User-Name", name)
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		if w.Code != 401 || !strings.Contains(w.Body.String(), "NAS 桌面") {
			t.Fatal(w)
		}
	}
}
