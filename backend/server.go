package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"
)

const maxPhoto = 8 << 20
const maxPixels = 48_000_000

type item struct {
	ID             string   `json:"id"`
	Name           string   `json:"name"`
	ProductionDate string   `json:"productionDate"`
	ShelfLife      int      `json:"shelfLife"`
	Unit           string   `json:"unit"`
	ExpiryDate     string   `json:"expiryDate"`
	Photos         []string `json:"photos"`
	Consumed       bool     `json:"consumed"`
	CreatedAt      string   `json:"createdAt"`
	Recorder       string   `json:"recordedBy,omitempty"`
}

type store struct {
	mu                          sync.RWMutex
	dir, static, prefix, origin string
	items                       map[string]item
	lock                        *os.File
	uploads                     chan struct{}
	dev                         bool
}

func validID(id string) bool {
	if len(id) != 32 || strings.ToLower(id) != id {
		return false
	}
	_, err := hex.DecodeString(id)
	return err == nil
}

func openStore(dir, static, prefix, origin string) (*store, error) {
	dir, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	if err = os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	lock, err := os.OpenFile(filepath.Join(dir, ".lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		lock.Close()
		return nil, fmt.Errorf("数据目录已被占用，或不支持文件锁: %w", err)
	}
	s := &store{dir: dir, static: static, prefix: strings.TrimRight(prefix, "/"), origin: strings.TrimRight(origin, "/"), lock: lock, items: map[string]item{}, uploads: make(chan struct{}, 2)}
	entries, err := os.ReadDir(dir)
	if err != nil {
		lock.Close()
		return nil, err
	}
	for _, d := range entries {
		if !d.IsDir() || !validID(d.Name()) {
			continue
		}
		b, err := os.ReadFile(filepath.Join(dir, d.Name(), "item.json"))
		var i item
		if err != nil || json.Unmarshal(b, &i) != nil || i.ID != d.Name() {
			lock.Close()
			return nil, fmt.Errorf("无法读取食品记录 %s", d.Name())
		}
		s.items[i.ID] = i
	}
	return s, nil
}

func dateAfter(date string, count int, unit string) (string, error) {
	t, err := time.Parse("2006-01-02", date)
	if err != nil || t.Year() < 1 {
		return "", errors.New("请输入有效的生产日期")
	}
	if count < 1 || count > 9999 {
		return "", errors.New("保质期须为 1 至 9999 的整数")
	}
	switch unit {
	case "days":
		t = t.AddDate(0, 0, count)
	case "months", "years":
		months := count
		if unit == "years" {
			months *= 12
		}
		first := time.Date(t.Year(), t.Month(), 1, 0, 0, 0, 0, time.UTC).AddDate(0, months, 0)
		last := first.AddDate(0, 1, -1).Day()
		day := t.Day()
		if day > last {
			day = last
		}
		t = first.AddDate(0, 0, day-1)
	default:
		return "", errors.New("保质期单位须为天、月或年")
	}
	if t.Year() > 9999 {
		return "", errors.New("推算的到期日期超出可录入范围")
	}
	return t.Format("2006-01-02"), nil
}

func jsonReply(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
func fail(w http.ResponseWriter, status int, msg string) {
	jsonReply(w, status, map[string]string{"error": msg})
}
func internal(w http.ResponseWriter, err error) {
	log.Printf("storage: %v", err)
	fail(w, 500, "读取或保存数据失败，请检查存储目录")
}
func method(w http.ResponseWriter, allowed string) {
	w.Header().Set("Allow", allowed)
	fail(w, 405, "请求方式不支持")
}

func (s *store) allowWrite(r *http.Request) bool {
	if r.Header.Get("Sec-Fetch-Site") == "cross-site" {
		return false
	}
	raw := r.Header.Get("Origin")
	if raw == "" {
		return true
	}
	if s.origin != "" {
		return raw == s.origin
	}
	// Browsers set this forbidden header themselves. It remains valid when a trusted
	// reverse proxy rewrites Host to the backend's address.
	if r.Header.Get("Sec-Fetch-Site") == "same-origin" {
		return true
	}
	u, err := url.Parse(raw)
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.User == nil && u.Path == "" && u.RawQuery == "" && u.Fragment == "" && strings.EqualFold(u.Host, r.Host)
}

func (s *store) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("X-Content-Type-Options", "nosniff")
	p := r.URL.Path
	if s.prefix != "" {
		if p == s.prefix {
			http.Redirect(w, r, s.prefix+"/", http.StatusTemporaryRedirect)
			return
		}
		if strings.HasPrefix(p, s.prefix+"/") {
			p = strings.TrimPrefix(p, s.prefix)
		}
	}
	if strings.ContainsRune(p, '\\') || (p != "/" && path.Clean(p) != p) {
		fail(w, 404, "未找到资源")
		return
	}
	if strings.HasPrefix(p, "/api/") && strings.TrimSpace(r.Header.Get("Ugreen-User-Id")) == "" {
		peer, _, _ := net.SplitHostPort(r.RemoteAddr)
		host, _, err := net.SplitHostPort(r.Host)
		if err != nil {
			host = strings.Trim(r.Host, "[]")
		}
		if !s.dev || !loopback(peer) || !loopback(host) {
			fail(w, 401, "请通过绿联 NAS 应用入口登录后访问")
			return
		}
	}
	if r.Method == "POST" && !s.allowWrite(r) {
		fail(w, 403, "请在本应用页面内提交")
		return
	}
	switch p {
	case "/api/health":
		if r.Method != "GET" {
			method(w, "GET")
			return
		}
		jsonReply(w, 200, map[string]string{"status": "ok"})
	case "/api/items":
		switch r.Method {
		case "GET":
			s.mu.RLock()
			items := make([]item, 0, len(s.items))
			for _, i := range s.items {
				items = append(items, i)
			}
			s.mu.RUnlock()
			sort.Slice(items, func(a, b int) bool {
				if items[a].ExpiryDate == items[b].ExpiryDate {
					return items[a].CreatedAt > items[b].CreatedAt
				}
				return items[a].ExpiryDate < items[b].ExpiryDate
			})
			jsonReply(w, 200, map[string]any{"items": items})
		case "POST":
			s.create(w, r)
		default:
			method(w, "GET, POST")
		}
	default:
		if strings.HasPrefix(p, "/api/") {
			s.itemRoute(w, r, strings.Split(strings.TrimPrefix(p, "/api/"), "/"))
			return
		}
		if r.Method != "GET" && r.Method != "HEAD" {
			method(w, "GET, HEAD")
			return
		}
		if s.static == "" {
			http.NotFound(w, r)
			return
		}
		if p == "/" {
			p = "/index.html"
		}
		file, err := os.Open(filepath.Join(s.static, filepath.FromSlash(p[1:])))
		if err != nil {
			http.NotFound(w, r)
			return
		}
		defer file.Close()
		st, err := file.Stat()
		if err != nil || !st.Mode().IsRegular() {
			http.NotFound(w, r)
			return
		}
		http.ServeContent(w, r, st.Name(), st.ModTime(), file)
	}
}

func readLimited(r io.Reader, n int64) ([]byte, error) {
	b, err := io.ReadAll(io.LimitReader(r, n+1))
	if int64(len(b)) > n {
		return nil, errors.New("超出大小限制")
	}
	return b, err
}

func validDimensions(w, h int) bool { return w > 0 && h > 0 && int64(w)*int64(h) <= maxPixels }

func validPhoto(b []byte) bool {
	if len(b) < 12 {
		return false
	}
	kind := http.DetectContentType(b)
	if kind == "image/webp" {
		return validWebP(b)
	}
	if kind != "image/jpeg" && kind != "image/png" {
		return false
	}
	config, _, err := image.DecodeConfig(bytes.NewReader(b))
	if err != nil || !validDimensions(config.Width, config.Height) {
		return false
	}
	// Validate the payload as well as its header so broken camera uploads fail immediately.
	_, _, err = image.Decode(bytes.NewReader(b))
	return err == nil
}

// WebP uses a RIFF container with a VP8 or VP8L image chunk. The standard
// library has no WebP decoder, so validate the container, frame header and size.
func validWebP(b []byte) bool {
	if string(b[0:4]) != "RIFF" || string(b[8:12]) != "WEBP" || int64(binary.LittleEndian.Uint32(b[4:8])) != int64(len(b)-8) {
		return false
	}
	valid := false
	for pos := 12; pos < len(b); {
		if len(b)-pos < 8 {
			return false
		}
		size := int64(binary.LittleEndian.Uint32(b[pos+4 : pos+8]))
		if size > int64(len(b)-pos-8) {
			return false
		}
		block := b[pos+8 : pos+8+int(size)]
		switch string(b[pos : pos+4]) {
		case "VP8 ":
			if len(block) < 11 || block[0]&1 != 0 || !bytes.Equal(block[3:6], []byte{0x9d, 1, 0x2a}) {
				return false
			}
			valid = validDimensions(int(binary.LittleEndian.Uint16(block[6:8])&0x3fff), int(binary.LittleEndian.Uint16(block[8:10])&0x3fff))
		case "VP8L":
			if len(block) < 6 || block[0] != 0x2f {
				return false
			}
			v := binary.LittleEndian.Uint32(block[1:5])
			valid = (v>>29 == 0) && validDimensions(int(v&0x3fff)+1, int((v>>14)&0x3fff)+1)
		}
		pos += 8 + int(size) + int(size%2)
		if pos > len(b) {
			return false
		}
	}
	return valid
}

func saveFile(name string, b []byte) error {
	f, err := os.CreateTemp(filepath.Dir(name), ".writing-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(b)
	if err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), name)
}

func saveMeta(dir string, i item) error {
	b, err := json.Marshal(i)
	if err != nil {
		return err
	}
	return saveFile(filepath.Join(dir, "item.json"), b)
}

func recorder(r *http.Request) string {
	if len(r.Header.Values("Ugreen-User-Name")) != 1 || strings.TrimSpace(r.Header.Get("Ugreen-User-Id")) == "" {
		return ""
	}
	// Accept native UTF-8, or a single percent-encoding of the gateway header.
	// Validate the decoded value before it can become a notification recipient.
	name, err := url.PathUnescape(r.Header.Get("Ugreen-User-Name"))
	if err != nil || !utf8.ValidString(name) || utf8.RuneCountInString(name) > 64 || name == "" || strings.HasPrefix(name, "@") || strings.HasPrefix(name, "-") {
		return ""
	}
	for _, ch := range name {
		if !unicode.IsLetter(ch) && !unicode.IsDigit(ch) && !strings.ContainsRune("._-@", ch) {
			return ""
		}
	}
	return name
}

func (s *store) create(w http.ResponseWriter, r *http.Request) {
	username := recorder(r)
	if !s.dev && username == "" {
		fail(w, http.StatusUnauthorized, "未取得有效的绿联账号名，无法为这条食品设置提醒。请从 NAS 桌面重新打开应用。")
		return
	}
	select {
	case s.uploads <- struct{}{}:
		defer func() { <-s.uploads }()
	default:
		fail(w, 429, "正在处理其他照片，请稍后重试")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 2*maxPhoto+128*1024)
	mr, err := r.MultipartReader()
	if err != nil {
		fail(w, 400, "请使用表单提交食品信息")
		return
	}
	idBytes := make([]byte, 16)
	if _, err := rand.Read(idBytes); err != nil {
		internal(w, err)
		return
	}
	i := item{ID: hex.EncodeToString(idBytes), Recorder: username, Photos: []string{}, CreatedAt: time.Now().UTC().Format(time.RFC3339Nano)}
	dir, err := os.MkdirTemp(s.dir, ".incoming-")
	if err != nil {
		internal(w, err)
		return
	}
	defer os.RemoveAll(dir)
	values := map[string]string{}
	for {
		part, err := mr.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			fail(w, 400, "表单不完整或超过大小限制")
			return
		}
		key := part.FormName()
		if key == "photos" {
			if len(i.Photos) >= 2 {
				fail(w, 400, "每个食品最多可上传两张照片")
				return
			}
			b, err := readLimited(part, maxPhoto)
			if err != nil {
				fail(w, 413, "单张照片不能超过 8 MiB")
				return
			}
			if len(b) == 0 && part.FileName() == "" {
				continue
			} // An empty browser file input.
			if !validPhoto(b) {
				fail(w, 400, "请上传有效的 JPEG、PNG 或静态 WebP 照片，最多 4800 万像素")
				return
			}
			n := strconv.Itoa(len(i.Photos))
			if err = saveFile(filepath.Join(dir, "photo-"+n), b); err != nil {
				internal(w, err)
				return
			}
			i.Photos = append(i.Photos, "api/items/"+i.ID+"/photos/"+n)
			continue
		}
		switch key {
		case "name", "productionDate", "shelfLife", "unit":
		default:
			fail(w, 400, "表单包含未知字段")
			return
		}
		if _, present := values[key]; present {
			fail(w, 400, "表单字段重复")
			return
		}
		b, err := readLimited(part, 2048)
		if err != nil || !utf8.Valid(b) {
			fail(w, 400, "表单字段过长或编码无效")
			return
		}
		values[key] = strings.TrimSpace(string(b))
	}
	i.Name = values["name"]
	if i.Name == "" || utf8.RuneCountInString(i.Name) > 120 || strings.IndexFunc(i.Name, unicode.IsControl) >= 0 {
		fail(w, 400, "食品名称须为 1 至 120 个有效字符")
		return
	}
	i.ProductionDate, i.Unit = values["productionDate"], values["unit"]
	i.ShelfLife, err = strconv.Atoi(values["shelfLife"])
	if err != nil {
		fail(w, 400, "保质期须为正整数")
		return
	}
	i.ExpiryDate, err = dateAfter(i.ProductionDate, i.ShelfLife, i.Unit)
	if err != nil {
		fail(w, 400, err.Error())
		return
	}
	if err = saveMeta(dir, i); err != nil {
		internal(w, err)
		return
	}
	s.mu.Lock()
	if err = os.Rename(dir, filepath.Join(s.dir, i.ID)); err == nil {
		s.items[i.ID] = i
	}
	s.mu.Unlock()
	if err != nil {
		internal(w, err)
		return
	}
	jsonReply(w, 201, map[string]any{"item": i})
}

func (s *store) itemRoute(w http.ResponseWriter, r *http.Request, parts []string) {
	if len(parts) < 3 || parts[0] != "items" || !validID(parts[1]) {
		fail(w, 404, "未找到资源")
		return
	}
	id := parts[1]
	s.mu.RLock()
	i, ok := s.items[id]
	s.mu.RUnlock()
	if !ok {
		fail(w, 404, "未找到这条食品记录")
		return
	}
	if len(parts) == 4 && parts[2] == "photos" {
		if r.Method != "GET" && r.Method != "HEAD" {
			method(w, "GET, HEAD")
			return
		}
		n, err := strconv.Atoi(parts[3])
		if err != nil || n < 0 || n >= len(i.Photos) || strconv.Itoa(n) != parts[3] {
			fail(w, 404, "未找到照片")
			return
		}
		f, err := os.Open(filepath.Join(s.dir, id, "photo-"+parts[3]))
		if err != nil {
			internal(w, err)
			return
		}
		defer f.Close()
		st, err := f.Stat()
		if err != nil {
			internal(w, err)
			return
		}
		w.Header().Set("Cache-Control", "private, max-age=86400")
		http.ServeContent(w, r, "photo", st.ModTime(), f)
		return
	}
	if len(parts) != 3 || parts[2] != "consume" {
		fail(w, 404, "未找到资源")
		return
	}
	if r.Method != "POST" {
		method(w, "POST")
		return
	}
	b, err := readLimited(r.Body, 1024)
	if err != nil {
		fail(w, 400, "请求内容超出限制")
		return
	}
	consumed := true
	if len(bytes.TrimSpace(b)) > 0 {
		var action struct {
			Consumed *bool `json:"consumed"`
		}
		if json.Unmarshal(b, &action) != nil || action.Consumed == nil {
			fail(w, 400, "请用布尔值指定已吃完状态")
			return
		}
		consumed = *action.Consumed
	}
	s.mu.Lock()
	i = s.items[id]
	if i.Consumed != consumed {
		i.Consumed = consumed
		if err = saveMeta(filepath.Join(s.dir, id), i); err == nil {
			s.items[id] = i
		}
	}
	s.mu.Unlock()
	if err != nil {
		internal(w, err)
		return
	}
	jsonReply(w, 200, map[string]any{"item": i})
}

func env(key, fallback string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return fallback
}

func loopback(host string) bool { return host == "localhost" || net.ParseIP(host).IsLoopback() }

func main() {
	data := flag.String("data", env("UGAPP_DATA_DIR", env("DATA_DIR", "")), "持久数据目录")
	static := flag.String("static", env("STATIC_DIR", ""), "网页资源目录")
	host := flag.String("host", env("HOST", "127.0.0.1"), "监听地址")
	port := flag.String("port", env("PORT", "8090"), "监听端口")
	prefix := flag.String("prefix", env("BASE_PATH", ""), "应用路径前缀，例如 /food/")
	origin := flag.String("origin", env("PUBLIC_ORIGIN", ""), "反向代理对外提供的完整 origin")
	dev := flag.Bool("dev", false, "仅限回环地址的无登录开发预览")
	flag.Parse()
	if !loopback(*host) {
		log.Fatal("服务仅允许绑定本机回环地址")
	}
	if *data == "" {
		log.Fatal("必须指定 UGAPP_DATA_DIR、DATA_DIR 或 -data")
	}
	s, err := openStore(*data, *static, *prefix, *origin)
	if err != nil {
		log.Fatal(err)
	}
	defer s.lock.Close()
	s.dev = *dev
	server := &http.Server{Addr: net.JoinHostPort(*host, *port), Handler: s, ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 2 * time.Minute, WriteTimeout: 2 * time.Minute, IdleTimeout: 60 * time.Second, MaxHeaderBytes: 65536}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if !*dev {
		go s.runReminders(ctx)
	}
	go func() {
		<-ctx.Done()
		end, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = server.Shutdown(end)
	}()
	log.Printf("listening on %s", server.Addr)
	if err = server.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		log.Fatal(err)
	}
}
