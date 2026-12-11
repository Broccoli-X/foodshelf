package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"
)

type config struct {
	mode, host, port, data, static, prefix, origin, socket string
	dev                                                    bool
}

func readConfig() config {
	var c config
	flag.StringVar(&c.mode, "mode", env("FRESH_MODE", "native"), "运行模式 native、web 或 bridge")
	flag.StringVar(&c.host, "host", os.Getenv("HOST"), "监听地址")
	flag.StringVar(&c.port, "port", env("PORT", "8090"), "监听端口")
	flag.StringVar(&c.data, "data", "", "持久数据目录")
	flag.StringVar(&c.static, "static", os.Getenv("STATIC_DIR"), "网页资源目录")
	flag.StringVar(&c.prefix, "prefix", os.Getenv("BASE_PATH"), "应用路径前缀")
	flag.StringVar(&c.origin, "origin", os.Getenv("PUBLIC_ORIGIN"), "对外提供的完整 origin，例如 https://nas.example")
	flag.StringVar(&c.socket, "socket", env("FRESH_BRIDGE_SOCKET", "/bridge/backend.sock"), "bridge 模式读取的私有 Unix 套接字")
	flag.BoolVar(&c.dev, "dev", false, "native 模式仅限回环地址的无登录开发预览")
	flag.Parse()
	return c
}

func (c *config) defaults() error {
	switch c.mode {
	case "native":
		if c.host == "" {
			c.host = "127.0.0.1"
		}
		if !loopback(c.host) {
			return errors.New("桌面服务仅允许绑定本机回环地址")
		}
		if c.data == "" {
			c.data = env("UGAPP_DATA_DIR", os.Getenv("DATA_DIR"))
		}
		if c.data == "" {
			return errors.New("必须指定 UGAPP_DATA_DIR、DATA_DIR 或 -data")
		}
	case "web", "bridge":
		if c.dev {
			return errors.New("网页服务必须登录，-dev 仅适用于桌面开发预览")
		}
		if c.host == "" {
			c.host = "0.0.0.0"
		}
		if c.static == "" {
			c.static = "/www"
		}
		if c.mode == "web" && c.data == "" {
			c.data = env("DATA_DIR", "/data")
		}
	default:
		return errors.New("运行模式须为 native、web 或 bridge")
	}
	c.prefix, c.origin = strings.TrimRight(c.prefix, "/"), strings.TrimRight(c.origin, "/")
	if c.origin != "" {
		u, err := url.Parse(c.origin)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" {
			return errors.New("对外 origin 必须是带主机名的 HTTP 或 HTTPS 来源")
		}
	}
	return nil
}

func newHTTPServer(h http.Handler) *http.Server {
	return &http.Server{Handler: h, ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 2 * time.Minute, WriteTimeout: 2 * time.Minute, IdleTimeout: 60 * time.Second, MaxHeaderBytes: 65536}
}

func run(ctx context.Context, c config) error {
	if err := c.defaults(); err != nil {
		return err
	}
	var auth credentials
	var err error
	if c.mode != "native" {
		auth, err = readCredentials()
		if err != nil {
			return err
		}
	}
	// Bridge never opens or creates a data directory, even with its peer offline.
	var s *store
	if c.mode != "bridge" {
		s, err = openStore(c.data, c.static, c.prefix, c.origin)
		if err != nil {
			return err
		}
		defer s.lock.Close()
		s.dev = c.dev
	}
	var handler http.Handler
	switch c.mode {
	case "native":
		handler = s
	case "web":
		handler = webHandler(auth, c.prefix, c.static, c.origin, s.webAPI(false))
	case "bridge":
		proxy, err := socketProxy(c.socket, os.Getenv("FRESH_NAS_NOTIFY_USER"))
		if err != nil {
			return err
		}
		defer proxy.Transport.(*http.Transport).CloseIdleConnections()
		handler = webHandler(auth, c.prefix, c.static, c.origin, proxy)
	}

	tcp, err := net.Listen("tcp", net.JoinHostPort(c.host, c.port))
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	results := make(chan error, 2)
	var servers []*http.Server
	serve := func(listener net.Listener, h http.Handler) {
		server := newHTTPServer(h)
		servers = append(servers, server)
		go func() { results <- server.Serve(listener) }()
	}
	var reminderDone chan struct{}
	if c.mode == "native" && !c.dev {
		socket, err := listenBridge(s.dir)
		if err != nil {
			log.Printf("网页共享连接未启用：%v", err)
		} else {
			serve(socket, s.webAPI(true))
		}
		reminderDone = make(chan struct{})
		go func() { defer close(reminderDone); s.runReminders(ctx) }()
	}
	serve(tcp, handler)
	log.Printf("新鲜记 %s 正在监听 %s", c.mode, tcp.Addr())
	select {
	case <-ctx.Done():
	case err = <-results:
		if errors.Is(err, http.ErrServerClosed) {
			err = nil
		}
	}
	cancel()
	end, stop := context.WithTimeout(context.Background(), 10*time.Second)
	defer stop()
	for _, srv := range servers {
		if shutdownErr := srv.Shutdown(end); shutdownErr != nil {
			_ = srv.Close()
			if err == nil {
				err = fmt.Errorf("停止服务: %w", shutdownErr)
			}
		}
	}
	if reminderDone != nil {
		<-reminderDone
	}
	return err
}

func main() {
	c := readConfig()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, c); err != nil {
		log.Fatal(err)
	}
}
