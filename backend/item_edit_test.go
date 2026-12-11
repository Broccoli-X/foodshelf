package main

import (
	"bytes"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"mime/multipart"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func saveForm(t *testing.T, s *store, method, route string, fields map[string]string, photos ...[]byte) *httptest.ResponseRecorder {
	t.Helper()
	var body bytes.Buffer
	m := multipart.NewWriter(&body)
	for key, value := range fields {
		if err := m.WriteField(key, value); err != nil {
			t.Fatal(err)
		}
	}
	for _, data := range photos {
		p, err := m.CreateFormFile("photos", "photo.png")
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
	r := httptest.NewRequest(method, "http://nas.test"+route, &body)
	r.Header.Set("Content-Type", m.FormDataContentType())
	r.Header.Set("Ugreen-User-Id", "43")
	r.Header.Set("Ugreen-User-Name", "other")
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	return w
}
func savedItem(t *testing.T, w *httptest.ResponseRecorder, code int) item {
	t.Helper()
	if w.Code != code {
		t.Fatalf("want %d, got %d: %s", code, w.Code, w.Body.String())
	}
	var wrap struct{ Item item }
	if err := json.Unmarshal(w.Body.Bytes(), &wrap); err != nil {
		t.Fatal(err)
	}
	return wrap.Item
}
func stockFields() map[string]string {
	return map[string]string{"name": "洗衣液", "productionDate": "2024-02-29", "shelfLife": "1", "unit": "years"}
}

func TestPutOriginInPreviewAndBehindGateway(t *testing.T) {
	s, err := openStore(t.TempDir(), "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	defer s.lock.Close()
	for _, tc := range []struct {
		dev                bool
		host, origin, site string
		expected           int
	}{
		{true, "127.0.0.1:8090", "https://127.0.0.1:8090", "", 403},
		{true, "127.0.0.1:8090", "http://127.0.0.1:8090", "", 404},
		{false, "nas.test", "https://nas.test", "", 404},
		{false, "127.0.0.1:8090", "https://nas.test", "same-origin", 404},
	} {
		s.dev = tc.dev
		r := httptest.NewRequest("PUT", "http://"+tc.host+"/api/items/"+strings.Repeat("a", 32), nil)
		r.Header.Set("Origin", tc.origin)
		r.Header.Set("Sec-Fetch-Site", tc.site)
		r.Header.Set("Ugreen-User-Id", "0")
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		if w.Code != tc.expected {
			t.Errorf("dev=%v host=%s origin=%s fetch=%s: got %d, want %d", tc.dev, tc.host, tc.origin, tc.site, w.Code, tc.expected)
		}
	}
}

func TestCategoriesPersistAndValidate(t *testing.T) {
	data := t.TempDir()
	s, err := openStore(data, "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.lock.Close() }()
	read := func() []category {
		w := call(s, "GET", "/api/categories", "", "42")
		if w.Code != 200 {
			t.Fatal(w)
		}
		var wrap struct{ Categories []category }
		if err := json.Unmarshal(w.Body.Bytes(), &wrap); err != nil {
			t.Fatal(err)
		}
		return wrap.Categories
	}
	defaults := read()
	if len(defaults) != 4 || defaults[0] != (category{uncategorized, "未分类"}) || defaults[1].Name != "零食" || defaults[2].Name != "调料" || defaults[3].Name != "生活用品" {
		t.Fatal(defaults)
	}
	w := call(s, "POST", "/api/categories", `{"name":"  日化用品  "}`, "0")
	if w.Code != 201 {
		t.Fatal(w)
	}
	var wrap struct{ Category category }
	if err := json.Unmarshal(w.Body.Bytes(), &wrap); err != nil {
		t.Fatal(err)
	}
	c := wrap.Category
	if !validID(c.ID) || c.Name != "日化用品" {
		t.Fatal(c)
	}
	if got := call(s, "POST", "/api/categories", `{"name":"日化用品"}`, "0"); got.Code != 409 {
		t.Fatal(got)
	}
	if got := call(s, "PUT", "/api/categories/"+c.ID, `{"name":"零食"}`, "0"); got.Code != 409 {
		t.Fatal(got)
	}
	if got := call(s, "PUT", "/api/categories/uncategorized", `{"name":"其他"}`, "0"); got.Code != 400 {
		t.Fatal(got)
	}
	if got := call(s, "POST", "/api/categories", `{"name":" "}`, "0"); got.Code != 400 {
		t.Fatal(got)
	}
	if got := call(s, "PUT", "/api/categories/"+c.ID, `{"name":"洗护用品"}`, "0"); got.Code != 200 {
		t.Fatal(got)
	}
	s.lock.Close()
	s, err = openStore(data, "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	again := read()
	if len(again) != 5 || again[4] != (category{c.ID, "洗护用品"}) {
		t.Fatal(again)
	}
	for _, route := range []string{"/api/categories/snacks", "/api/items/" + strings.Repeat("a", 32)} {
		r := httptest.NewRequest("PUT", "http://nas.test"+route, nil)
		r.Header.Set("Origin", "http://foreign.test")
		r.Header.Set("Ugreen-User-Id", "0")
		w = httptest.NewRecorder()
		s.ServeHTTP(w, r)
		if w.Code != 403 {
			t.Fatal(route, w)
		}
	}
}

func TestOldBatchEditRetainsMetadataAndReplacesPhotos(t *testing.T) {
	data := t.TempDir()
	id := strings.Repeat("a", 32)
	dest := filepath.Join(data, id)
	if err := os.Mkdir(dest, 0700); err != nil {
		t.Fatal(err)
	}
	old := `{"id":"` + id + `","name":"零食","productionDate":"2025-01-01","shelfLife":1,"unit":"years","expiryDate":"2026-01-01","photos":["api/items/` + id + `/photos/0","api/items/` + id + `/photos/1"],"consumed":true,"createdAt":"2025-01-01T01:00:00Z","recordedBy":"家人"}`
	if err := os.WriteFile(filepath.Join(dest, "item.json"), []byte(old), 0600); err != nil {
		t.Fatal(err)
	}
	a := makePhoto(t)
	var buffer bytes.Buffer
	im := image.NewRGBA(image.Rect(0, 0, 2, 1))
	im.Set(0, 0, color.White)
	if err := png.Encode(&buffer, im); err != nil {
		t.Fatal(err)
	}
	b := buffer.Bytes()
	for n, photo := range [][]byte{a, b} {
		if err := os.WriteFile(filepath.Join(dest, "photo-"+strconv.Itoa(n)), photo, 0600); err != nil {
			t.Fatal(err)
		}
	}
	s, err := openStore(data, "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.lock.Close() }()
	got := s.items[id]
	if got.Revision != 0 || got.CategoryID != uncategorized || got.UsedPercent != 100 || got.PurchaseAmount != "" || got.Source != "" {
		t.Fatal(got)
	}
	if w := call(s, "GET", "/api/items", "", "0"); !strings.Contains(w.Body.String(), `"categoryId":"uncategorized"`) {
		t.Fatal(w)
	}
	fields := stockFields()
	fields["categoryId"] = "household"
	fields["revision"] = "0"
	fields["keepPhotos"] = "[1]"
	endpoint := "/api/items/" + id
	i := savedItem(t, saveForm(t, s, "PUT", endpoint, fields, a), 200)
	if i.Revision != 1 || i.Recorder != "家人" || !i.Consumed || i.UsedPercent != 100 || i.CreatedAt != got.CreatedAt || i.ExpiryDate != "2025-02-28" || i.CategoryID != "household" || i.Name != fields["name"] || len(i.Photos) != 2 {
		t.Fatal(i)
	}
	if _, err := os.Stat(filepath.Join(dest, "photo-0")); !os.IsNotExist(err) {
		t.Fatalf("removed photo still present: %v", err)
	}
	for n, expect := range [][]byte{b, a} {
		p := i.Photos[n]
		if !strings.Contains(p, "?v=1") {
			t.Fatal(p)
		}
		res := call(s, "GET", "/"+p, "", "0")
		if res.Code != 200 || !bytes.Equal(res.Body.Bytes(), expect) || !strings.Contains(res.Header().Get("Cache-Control"), "no-store") {
			t.Fatal(res)
		}
	}
	if w := saveForm(t, s, "PUT", endpoint, fields); w.Code != 409 {
		t.Fatal(w)
	}
	fields["revision"] = "1"
	delete(fields, "keepPhotos")
	if w := saveForm(t, s, "PUT", endpoint, fields, b); w.Code != 400 {
		t.Fatal(w)
	}
	fields["keepPhotos"] = "[0,0]"
	if w := saveForm(t, s, "PUT", endpoint, fields); w.Code != 400 {
		t.Fatal(w)
	}
	fields["keepPhotos"] = "[2]"
	if w := saveForm(t, s, "PUT", endpoint, fields); w.Code != 400 {
		t.Fatal(w)
	}
	fields["keepPhotos"] = "[null]"
	if w := saveForm(t, s, "PUT", endpoint, fields); w.Code != 400 {
		t.Fatal(w)
	}
	fields["keepPhotos"] = "[]"
	fields["categoryId"] = "missing"
	if w := saveForm(t, s, "PUT", endpoint, fields); w.Code != 400 {
		t.Fatal(w)
	}
	if got := s.items[id]; got.Revision != 1 || len(got.Photos) != 2 {
		t.Fatal(got)
	}
	// A rejected metadata commit leaves neither a dangling reference nor an uploaded file.
	meta := filepath.Join(dest, "item.json")
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	check(os.Rename(meta, meta+".saved"))
	check(os.Mkdir(meta, 0700))
	before, err := os.ReadDir(dest)
	check(err)
	fields["categoryId"] = "seasonings"
	if w := saveForm(t, s, "PUT", endpoint, fields, b); w.Code != 500 {
		t.Fatal(w)
	}
	after, err := os.ReadDir(dest)
	check(err)
	if len(after) != len(before) || s.items[id].Revision != 1 {
		t.Fatal(after)
	}
	check(os.Remove(meta))
	check(os.Rename(meta+".saved", meta))
	check(s.lock.Close())
	s, err = openStore(data, "", "", "")
	check(err)
	if got := s.items[id]; got.Revision != 1 || got.Recorder != "家人" || got.CategoryID != "household" {
		t.Fatal(got)
	}
	w := call(s, "GET", "/"+s.items[id].Photos[0], "", "0")
	if !bytes.Equal(w.Body.Bytes(), b) {
		t.Fatal(w)
	}
	noPhotos := savedItem(t, saveForm(t, s, "PUT", endpoint, fields), 200)
	if noPhotos.Revision != 2 || noPhotos.CategoryID != "seasonings" || len(noPhotos.Photos) != 0 {
		t.Fatal(noPhotos)
	}
	if w = call(s, "GET", endpoint+"/photos/0", "", "0"); w.Code != 404 {
		t.Fatal(w)
	}
}

func TestCompetingEditsAndLegacyClient(t *testing.T) {
	s, err := openStore(t.TempDir(), "", "/app", "")
	if err != nil {
		t.Fatal(err)
	}
	defer s.lock.Close()
	i := savedItem(t, upload(t, s), 201)
	if i.CategoryID != uncategorized {
		t.Fatal(i)
	}
	if i.Revision < 1 {
		t.Fatal(i)
	}
	fields := stockFields()
	fields["categoryId"] = "household"
	created := savedItem(t, saveForm(t, s, "POST", "/api/items", fields), 201)
	if created.CategoryID != "household" {
		t.Fatal(created)
	}
	fields["revision"] = strconv.Itoa(i.Revision)
	endpoint := "/api/items/" + i.ID
	var wg sync.WaitGroup
	codes := make(chan int, 2)
	for n := 0; n < 2; n++ {
		wg.Add(1)
		go func() { defer wg.Done(); codes <- saveForm(t, s, "PUT", endpoint, fields).Code }()
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		if w := call(s, "POST", endpoint+"/consume", `{"usedPercent":59}`, "0"); w.Code != 200 {
			t.Error(w)
		}
	}()
	wg.Wait()
	close(codes)
	var ok, conflict int
	for c := range codes {
		switch c {
		case 200:
			ok++
		case 409:
			conflict++
		default:
			t.Error(c)
		}
	}
	if ok != 1 || conflict != 1 {
		t.Fatal(ok, conflict)
	}
	final := s.items[i.ID]
	if final.Consumed || final.UsedPercent != 59 || final.Revision != i.Revision+1 || final.Recorder != i.Recorder {
		t.Fatal(final)
	}
	if w := call(s, "PUT", "/api/categories/household", `{"name":"日用品"}`, "0"); w.Code != 200 {
		t.Fatal(w)
	}
	if final.CategoryID != "household" {
		t.Fatal(final)
	}
}

func TestUsedPercentAndLegacyStatus(t *testing.T) {
	data := t.TempDir()
	s, err := openStore(data, "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.lock.Close() }()
	fields := stockFields()
	fields["purchaseAmount"] = "3.50"
	i := savedItem(t, saveForm(t, s, "POST", "/api/items", fields, makePhoto(t)), 201)
	if i.UsedPercent != 0 || i.Consumed {
		t.Fatal(i)
	}
	endpoint := "/api/items/" + i.ID + "/consume"
	for _, tc := range []struct {
		body string
		want int
	}{
		{`{"usedPercent":0}`, 0}, {`{"usedPercent":37}`, 37}, {`{"usedPercent":100}`, 100},
		{`{"usedPercent":99}`, 99}, {`{"consumed":true}`, 100}, {`{"consumed":false}`, 0},
		{"", 100}, {`{"usedPercent":37,"consumed":false}`, 37},
	} {
		got := savedItem(t, call(s, "POST", endpoint, tc.body, "42"), 200)
		if got.UsedPercent != tc.want || got.Consumed != (tc.want == 100) || got.PurchaseAmount != "3.50" || len(got.Photos) != 1 || got.Revision != i.Revision {
			t.Fatal(tc, got)
		}
	}
	for _, bad := range []string{`{"usedPercent":-1}`, `{"usedPercent":101}`, `{"usedPercent":37.5}`, `{"usedPercent":"37"}`, `{"usedPercent":null}`, `{}`, `{"usedPercent":99,"consumed":true}`} {
		if w := call(s, "POST", endpoint, bad, "42"); w.Code != 400 {
			t.Fatal(bad, w)
		}
	}
	s.lock.Close()
	s, err = openStore(data, "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	got := s.items[i.ID]
	if got.Consumed || got.UsedPercent != 37 || got.PurchaseAmount != "3.50" || len(got.Photos) != 1 {
		t.Fatal(got)
	}
}

func TestOptionalDatesAmountAndManualConsumption(t *testing.T) {
	data := t.TempDir()
	s, err := openStore(data, "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.lock.Close() }()
	create := map[string]string{"name": "棉签", "unit": "days", "purchaseAmount": "0012.3", "source": " 朋友赠送  "}
	i := savedItem(t, saveForm(t, s, "POST", "/api/items", create), 201)
	at, err := time.Parse(time.RFC3339Nano, i.CreatedAt)
	if err != nil {
		t.Fatal(err)
	}
	if i.ProductionDate != at.In(householdZone).Format("2006-01-02") || i.ShelfLife != 0 || i.Unit != "" || i.ExpiryDate != "" || i.PurchaseAmount != "12.30" || i.Source != "朋友赠送" {
		t.Fatal(i)
	}
	dated := savedItem(t, saveForm(t, s, "POST", "/api/items", stockFields()), 201)
	var wrap struct{ Items []item }
	w := call(s, "GET", "/api/items", "", "42")
	if err := json.Unmarshal(w.Body.Bytes(), &wrap); err != nil || len(wrap.Items) != 2 || wrap.Items[0].ID != dated.ID || wrap.Items[1].ID != i.ID {
		t.Fatal(err, w.Body.String())
	}

	endpoint := "/api/items/" + i.ID
	got := savedItem(t, call(s, "POST", endpoint+"/consume", "", "42"), 200)
	if !got.Consumed || got.ExpiryDate != "" {
		t.Fatal(got)
	}
	fields := map[string]string{"name": "棉棒", "shelfLife": "1", "unit": "months", "productionDate": "2024-01-31", "purchaseAmount": "0"}
	got = savedItem(t, saveForm(t, s, "PUT", endpoint, fields), 200)
	if got.ExpiryDate != "2024-02-29" || got.PurchaseAmount != "0.00" || !got.Consumed {
		t.Fatal(got)
	}
	if err := s.lock.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = openStore(data, "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	fields = map[string]string{"name": "棉棒", "productionDate": ""}
	got = savedItem(t, saveForm(t, s, "PUT", endpoint, fields), 200)
	if got.ProductionDate != "2024-01-31" || got.ShelfLife != 1 || got.Unit != "months" || got.ExpiryDate != "2024-02-29" || got.PurchaseAmount != "0.00" || got.Source != "朋友赠送" {
		t.Fatal(got)
	}
	for _, value := range []string{"-1", "-0", "1.234", "1e3", "1,999", "NaN", ".", "123.", "1.2.0"} {
		fields["purchaseAmount"] = value
		if res := saveForm(t, s, "PUT", endpoint, fields); res.Code != 400 {
			t.Errorf("amount %q: %d %s", value, res.Code, res.Body.String())
		}
	}
	fields["purchaseAmount"] = ""
	for _, value := range []string{strings.Repeat("铺", 81), "线下\n门店"} {
		fields["source"] = value
		if res := saveForm(t, s, "PUT", endpoint, fields); res.Code != 400 {
			t.Errorf("invalid source: %d %s", res.Code, res.Body.String())
		}
	}
	fields["source"] = ""
	fields["shelfLife"] = ""
	fields["unit"] = "days"
	fields["productionDate"] = "2023-02-29"
	if res := saveForm(t, s, "PUT", endpoint, fields); res.Code != 400 {
		t.Fatal(res)
	}
	delete(fields, "productionDate")
	if got := s.items[i.ID]; got.PurchaseAmount != "0.00" || got.ExpiryDate != "2024-02-29" {
		t.Fatal(got)
	}
	got = savedItem(t, saveForm(t, s, "PUT", endpoint, fields), 200)
	if got.ProductionDate != "2024-01-31" || got.PurchaseAmount != "" || got.ShelfLife != 0 || got.Unit != "" || got.ExpiryDate != "" || !got.Consumed || got.Source != "" {
		t.Fatal(got)
	}
	fields["shelfLife"] = "0"
	fields["purchaseAmount"] = "10000000000000000000.01"
	fields["source"] = strings.Repeat("铺", 80)
	got = savedItem(t, saveForm(t, s, "PUT", endpoint, fields), 200)
	if got.ExpiryDate != "" || got.PurchaseAmount != fields["purchaseAmount"] || got.Source != fields["source"] {
		t.Fatal(got)
	}
}
