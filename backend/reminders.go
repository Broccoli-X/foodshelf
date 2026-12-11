package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const ugosSocket = "/run/ugreen.pub/ugreen_openapi.sock"

var householdZone = time.FixedZone("Asia/Shanghai", 8*60*60)

type reminderState struct {
	Day  string          `json:"day"`
	Sent map[string]bool `json:"sent"`
}

func systemNotifier(socket string) func(context.Context, string, string) error {
	client := &http.Client{Timeout: 8 * time.Second, Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", socket)
		},
	}}
	return func(ctx context.Context, username, body string) error {
		payload, err := json.Marshal(map[string]any{"username": username, "body": body, "level": "warning", "keep_display": false})
		if err != nil {
			return err
		}
		r, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://localhost/v1/system/notifications", bytes.NewReader(payload))
		if err != nil {
			return err
		}
		r.Header.Set("Content-Type", "application/json")
		resp, err := client.Do(r)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		var ack struct {
			Code int `json:"code"`
			Data struct {
				Posted bool `json:"posted"`
			} `json:"data"`
		}
		err = json.NewDecoder(io.LimitReader(resp.Body, 16384)).Decode(&ack)
		if resp.StatusCode != 200 || err != nil || ack.Code != 0 || !ack.Data.Posted {
			return fmt.Errorf("绿联通知中心未确认接收 (HTTP %d)", resp.StatusCode)
		}
		return nil
	}
}

func (s *store) deliverDue(ctx context.Context, now time.Time, send func(context.Context, string, string) error) error {
	now = now.In(householdZone)
	if now.Hour() < 9 {
		return nil
	}
	today, until := now.Format("2006-01-02"), now.AddDate(0, 0, 7).Format("2006-01-02")
	statePath := filepath.Join(s.dir, "reminders.json")
	var state reminderState
	b, err := os.ReadFile(statePath)
	if err == nil {
		if err := json.Unmarshal(b, &state); err != nil {
			return err
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	if state.Day != today || state.Sent == nil {
		state = reminderState{today, make(map[string]bool)}
	}
	groups := make(map[string][]item)
	s.mu.RLock()
	for _, i := range s.items {
		if !i.Consumed && i.ExpiryDate != "" && i.ExpiryDate <= until && i.Recorder != "" && !strings.HasPrefix(i.Recorder, "@") && !state.Sent[i.Recorder] {
			groups[i.Recorder] = append(groups[i.Recorder], i)
		}
	}
	s.mu.RUnlock()
	var sendErr error
	for user, items := range groups {
		sort.Slice(items, func(i, j int) bool {
			if items[i].ExpiryDate == items[j].ExpiryDate {
				return items[i].ID < items[j].ID
			}
			return items[i].ExpiryDate < items[j].ExpiryDate
		})
		var overdue int
		var lines []string
		for n, i := range items {
			if i.ExpiryDate < today {
				overdue++
			}
			if n < 4 {
				lines = append(lines, i.Name+"（"+i.ExpiryDate+"）")
			}
		}
		message := fmt.Sprintf("新鲜记：已过期 %d 批，今天至未来 7 天到期 %d 批。\n%s", overdue, len(items)-overdue, strings.Join(lines, "、"))
		if len(items) > len(lines) {
			message += fmt.Sprintf(" 等 %d 批，详情见应用。", len(items))
		}
		if err := send(ctx, user, message); err != nil {
			sendErr = err
			continue
		}
		state.Sent[user] = true
		b, err := json.Marshal(state)
		if err != nil {
			return err
		}
		if err = saveFile(statePath, b); err != nil {
			return err
		}
	}
	return sendErr
}

func (s *store) runReminders(ctx context.Context) {
	send := systemNotifier(ugosSocket)
	ticker := time.NewTicker(5 * time.Minute)
	defer ticker.Stop()
	for {
		if err := s.deliverDue(ctx, time.Now(), send); err != nil && ctx.Err() == nil {
			log.Printf("新鲜记通知：%v", err)
		}
		select {
		case <-ticker.C:
		case <-ctx.Done():
			return
		}
	}
}
