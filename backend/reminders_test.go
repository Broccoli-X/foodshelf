package main

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestDailyExpiryDigest(t *testing.T) {
	dir := t.TempDir()
	records := map[string]item{
		"1":  {Name: "过期牛奶", Recorder: "小林", ExpiryDate: "2026-12-10"},
		"2":  {Name: "今日豆腐", Recorder: "小林", ExpiryDate: "2026-12-11", UsedPercent: 37},
		"3":  {Name: "第七天酸奶", Recorder: "小林", ExpiryDate: "2026-12-18"},
		"4":  {Name: "第八天饮料", Recorder: "小林", ExpiryDate: "2026-12-19"},
		"5":  {Name: "已用完物品", Recorder: "小林", ExpiryDate: "2026-12-10", Consumed: true, UsedPercent: 100},
		"6":  {Name: "第二位家人", Recorder: "mei", ExpiryDate: "2026-12-18"},
		"7":  {Name: "无账号", ExpiryDate: "2026-12-18"},
		"8":  {Name: "系统收件人", Recorder: "@all", ExpiryDate: "2026-12-18"},
		"9":  {Name: "无有效期物品", Recorder: "小林"},
		"10": {Name: "无有效期无须通知", Recorder: "另一位家人"},
	}
	s := &store{dir: dir, items: records}
	now := time.Date(2026, 12, 11, 1, 0, 0, 0, time.UTC) // 09:00 in Shanghai
	ctx := context.Background()
	messages := make(map[string][]string)
	failMei := true
	send := func(_ context.Context, user, message string) error {
		if user != "mei" && user != "小林" {
			t.Fatalf("unexpected recipient %q", user)
		}
		messages[user] = append(messages[user], message)
		if user == "mei" && failMei {
			return errors.New("offline")
		}
		return nil
	}
	if err := s.deliverDue(ctx, now.Add(-time.Minute), send); err != nil || len(messages) != 0 {
		t.Fatalf("early notification: %v %v", err, messages)
	}
	if err := s.deliverDue(ctx, now, send); err == nil {
		t.Fatal("delivery failure was not reported")
	}
	if len(messages["小林"]) != 1 || len(messages["mei"]) != 1 {
		t.Fatalf("missing recipient: %v", messages)
	}
	lin := messages["小林"][0]
	for _, want := range []string{"已过期 1 批", "7 天到期 2 批", "过期牛奶", "今日豆腐", "第七天酸奶"} {
		if !strings.Contains(lin, want) {
			t.Errorf("missing %q in %q", want, lin)
		}
	}
	for _, absent := range []string{"第八天饮料", "已用完物品", "第二位家人", "无账号", "系统收件人", "无有效期物品"} {
		if strings.Contains(lin, absent) {
			t.Errorf("unexpected %q in %q", absent, lin)
		}
	}
	if strings.Contains(messages["mei"][0], "过期牛奶") {
		t.Error("another user's food was included")
	}
	// Recreate the process state and retry. Only the unacknowledged user is retried.
	failMei = false
	s = &store{dir: dir, items: records}
	for _, delta := range []time.Duration{5 * time.Minute, time.Hour} {
		if err := s.deliverDue(ctx, now.Add(delta), send); err != nil {
			t.Fatal(err)
		}
	}
	if len(messages["小林"]) != 1 || len(messages["mei"]) != 2 {
		t.Fatalf("retry counts: %v", messages)
	}
	if err := s.deliverDue(ctx, now.AddDate(0, 0, 1), send); err != nil {
		t.Fatal(err)
	}
	if len(messages["小林"]) != 2 || !strings.Contains(messages["小林"][1], "第八天饮料") || len(messages["mei"]) != 3 {
		t.Fatalf("next daily digest: %v", messages)
	}
}

func TestNotificationAcknowledgement(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "food-notify-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	socket := filepath.Join(dir, "api.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	results := make(chan string, 1)
	server := http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.URL.Path != "/v1/system/notifications" || r.Header.Get("Content-Type") != "application/json" {
			t.Errorf("unexpected native request %v", r)
		}
		var p struct {
			Username string
			Body     string
			Level    string
			Keep     bool `json:"keep_display"`
		}
		if err := json.NewDecoder(r.Body).Decode(&p); err != nil || p.Username != "小林" || p.Body != "牛奶到期" || p.Level != "warning" || p.Keep {
			t.Errorf("notification payload %+v, error %v", p, err)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(<-results))
	})}
	go server.Serve(listener)
	t.Cleanup(func() { server.Close() })
	send := systemNotifier(socket)
	for _, test := range []struct {
		response string
		ok       bool
	}{
		{`{"code":0,"data":{"posted":true}}`, true},
		{`{"code":0,"data":{"posted":false}}`, false},
		{`{"code":-1,"data":{"posted":true}}`, false},
		{`{}`, false},
	} {
		results <- test.response
		if err := send(context.Background(), "小林", "牛奶到期"); (err == nil) != test.ok {
			t.Errorf("response %s -> %v", test.response, err)
		}
	}
}
