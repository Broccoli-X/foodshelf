package main

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// No client-supplied identity header is forwarded to the native service.
// This metadata is meaningful only on its private API socket.
const recipientHeader = "X-Fresh-Notification-Recipient"

type credentials struct{ user, password [32]byte }

func readCredentials() (credentials, error) {
	user := env("FRESH_WEB_USER", "fresh")
	password, file := os.Getenv("FRESH_WEB_PASSWORD"), os.Getenv("FRESH_WEB_PASSWORD_FILE")
	if file != "" {
		if password != "" {
			return credentials{}, errors.New("请只设置 FRESH_WEB_PASSWORD 或 FRESH_WEB_PASSWORD_FILE 其中一个")
		}
		f, err := os.Open(file)
		if err != nil {
			return credentials{}, fmt.Errorf("无法打开网页密码文件: %w", err)
		}
		defer f.Close()
		b, err := readLimited(f, 8192)
		if err != nil {
			return credentials{}, errors.New("无法读取网页密码文件或内容过长")
		}
		password = strings.TrimSuffix(strings.TrimSuffix(string(b), "\n"), "\r")
	}
	if !validName(user, 120) || strings.Contains(user, ":") || password == "" || strings.ContainsAny(password, "\r\n") {
		return credentials{}, errors.New("请设置有效的 FRESH_WEB_USER 和非空网页密码")
	}
	return credentials{sha256.Sum256([]byte(user)), sha256.Sum256([]byte(password))}, nil
}

func (c credentials) accepts(r *http.Request) bool {
	user, pass, ok := r.BasicAuth()
	u, p := sha256.Sum256([]byte(user)), sha256.Sum256([]byte(pass))
	valid := subtle.ConstantTimeCompare(c.user[:], u[:]) & subtle.ConstantTimeCompare(c.password[:], p[:])
	return ok && valid == 1
}

func webWriteAllowed(r *http.Request, configuredOrigin string) bool {
	switch r.Header.Get("Sec-Fetch-Site") {
	case "cross-site", "same-site":
		return false
	}
	raw := r.Header.Get("Origin")
	if raw == "" {
		raw = r.Referer()
		if raw == "" {
			return true
		} // Command-line clients may send neither browser header.
		u, err := url.Parse(raw)
		if err != nil || u.User != nil {
			return false
		}
		raw = u.Scheme + "://" + u.Host
	}
	expected := configuredOrigin
	if expected == "" {
		scheme := "http"
		if r.TLS != nil {
			scheme = "https"
		}
		expected = scheme + "://" + r.Host
	}
	return strings.EqualFold(raw, expected)
}

func webHandler(auth credentials, prefix, static, origin string, api http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Cache-Control", "private")
		w.Header().Add("Vary", "Authorization")
		if !auth.accepts(r) {
			w.Header().Set("WWW-Authenticate", `Basic realm="Fresh", charset="UTF-8"`)
			fail(w, 401, "请使用网页账号登录新鲜记")
			return
		}
		p, ok := appPath(w, r, prefix)
		if !ok {
			return
		}
		if r.Method != "GET" && r.Method != "HEAD" && !webWriteAllowed(r, origin) {
			fail(w, 403, "请在本应用页面内提交")
			return
		}
		if !strings.HasPrefix(p, "/api/") {
			serveStatic(w, r, p, static)
			return
		}
		in := r.Clone(r.Context())
		in.URL.Path, in.URL.RawPath = p, ""
		api.ServeHTTP(w, in)
	})
}

func (s *store) webAPI(privateSocket bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		p, ok := appPath(w, r, "")
		if !ok {
			return
		}
		if !strings.HasPrefix(p, "/api/") {
			fail(w, 404, "未找到资源")
			return
		}
		actor := requestActor{web: true}
		if privateSocket {
			if vs := r.Header.Values(recipientHeader); len(vs) != 0 {
				name, err := url.PathUnescape(vs[0])
				if len(vs) != 1 || err != nil || !validRecipient(name) {
					fail(w, 400, "通知须指定一个有效的绿联账号")
					return
				}
				actor.notificationRecipient = name
			}
		}
		s.serveAPI(w, r, p, actor)
	})
}

func socketProxy(socket, recipient string) (*httputil.ReverseProxy, error) {
	if !filepath.IsAbs(socket) {
		return nil, errors.New("共享套接字须使用绝对路径")
	}
	if recipient != "" && !validRecipient(recipient) {
		return nil, errors.New("FRESH_NAS_NOTIFY_USER 须为一个有效的绿联账号")
	}
	dialer := net.Dialer{Timeout: 5 * time.Second}
	transport := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return dialer.DialContext(ctx, "unix", socket)
		},
		IdleConnTimeout:       30 * time.Second,
		ResponseHeaderTimeout: 2 * time.Minute,
	}
	return &httputil.ReverseProxy{
		Transport: transport,
		Rewrite: func(p *httputil.ProxyRequest) {
			p.Out.URL.Scheme, p.Out.URL.Host, p.Out.Host = "http", "localhost", "localhost"
			p.Out.Header = make(http.Header)
			for _, key := range []string{"Content-Type", "Range", "If-Modified-Since", "If-Range", "If-None-Match"} {
				if v := p.In.Header.Get(key); v != "" {
					p.Out.Header.Set(key, v)
				}
			}
			if recipient != "" {
				p.Out.Header.Set(recipientHeader, url.PathEscape(recipient))
			}
		},
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, _ error) {
			fail(w, 503, "无法连接新鲜记桌面版，请检查应用是否运行及共享目录挂载")
		},
	}, nil
}

// Called only while holding the exclusive store lock. A previous process may
// have exited without unlinking its socket. Preserve any other filesystem object.
func listenBridge(data string) (*net.UnixListener, error) {
	dir := filepath.Join(data, "web-bridge")
	if err := os.Mkdir(dir, 0700); err != nil && !os.IsExist(err) {
		return nil, err
	}
	st, err := os.Lstat(dir)
	if err != nil {
		return nil, err
	}
	if !st.IsDir() {
		return nil, errors.New("共享目录必须是真实目录")
	}
	if err = os.Chmod(dir, 0700); err != nil {
		return nil, err
	}
	socket := filepath.Join(dir, "backend.sock")
	st, err = os.Lstat(socket)
	if err == nil {
		if st.Mode()&os.ModeSocket == 0 {
			return nil, errors.New("共享套接字路径已被普通文件或链接占用")
		}
		c, dialErr := net.DialTimeout("unix", socket, time.Second)
		if dialErr == nil {
			c.Close()
			return nil, errors.New("共享套接字仍由运行中的进程占用")
		}
		if !errors.Is(dialErr, syscall.ECONNREFUSED) {
			return nil, dialErr
		}
		if err = os.Remove(socket); err != nil {
			return nil, err
		}
	} else if !os.IsNotExist(err) {
		return nil, err
	}
	l, err := net.ListenUnix("unix", &net.UnixAddr{Name: socket, Net: "unix"})
	if err != nil {
		return nil, err
	}
	if err = os.Chmod(socket, 0600); err != nil {
		l.Close()
		return nil, err
	}
	return l, nil
}
