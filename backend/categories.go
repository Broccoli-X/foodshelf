package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"unicode"
	"unicode/utf8"
)

const uncategorized = "uncategorized"

type category struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

func (s *store) loadCategories() error {
	b, err := os.ReadFile(filepath.Join(s.dir, "categories.json"))
	if errors.Is(err, os.ErrNotExist) {
		defaults := []category{{uncategorized, "未分类"}, {"snacks", "零食"}, {"seasonings", "调料"}, {"household", "生活用品"}}
		return s.saveCategories(defaults)
	}
	if err != nil {
		return err
	}
	if err = json.Unmarshal(b, &s.categories); err != nil {
		return err
	}
	seen := map[string]bool{}
	for _, c := range s.categories {
		if c.ID == "" || seen[c.ID] || !validName(c.Name, 40) {
			return fmt.Errorf("分类文件含有无效记录")
		}
		seen[c.ID] = true
	}
	if !seen[uncategorized] {
		return fmt.Errorf("缺少未分类记录")
	}
	return nil
}

func (s *store) categoryIndex(id string) int {
	for idx, c := range s.categories {
		if c.ID == id {
			return idx
		}
	}
	return -1
}

func (s *store) saveCategories(updated []category) error {
	b, err := json.Marshal(updated)
	if err != nil {
		return err
	}
	if err = saveFile(filepath.Join(s.dir, "categories.json"), b); err != nil {
		return err
	}
	s.categories = updated
	return nil
}

func validName(name string, max int) bool {
	return name != "" && utf8.ValidString(name) && utf8.RuneCountInString(name) <= max && strings.IndexFunc(name, unicode.IsControl) < 0
}

func (s *store) categoryRoute(w http.ResponseWriter, r *http.Request, parts []string) {
	list := len(parts) == 1
	if !list && len(parts) != 2 {
		fail(w, 404, "未找到分类")
		return
	}
	if list && r.Method == http.MethodGet {
		s.mu.RLock()
		categories := append([]category(nil), s.categories...)
		s.mu.RUnlock()
		jsonReply(w, 200, map[string]any{"categories": categories})
		return
	}
	if list && r.Method != http.MethodPost {
		method(w, "GET, POST")
		return
	}
	if !list && r.Method != http.MethodPut {
		method(w, "PUT")
		return
	}
	var request struct {
		Name string `json:"name"`
	}
	b, err := readLimited(r.Body, 2048)
	if err != nil || !utf8.Valid(b) || json.Unmarshal(b, &request) != nil {
		fail(w, 400, "请提供有效的分类名称")
		return
	}
	name := strings.TrimSpace(request.Name)
	if !validName(name, 40) {
		fail(w, 400, "分类名称须为 1 至 40 个有效字符")
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	c := category{Name: name}
	idx := -1
	if !list {
		c.ID = parts[1]
		idx = s.categoryIndex(c.ID)
		if idx < 0 {
			fail(w, 404, "未找到分类")
			return
		}
		if c.ID == uncategorized {
			fail(w, 400, "未分类是保留分类，无法修改")
			return
		}
	} else {
		c.ID, err = newID()
		if err != nil {
			internal(w, err)
			return
		}
	}
	for _, v := range s.categories {
		if v.ID != c.ID && strings.EqualFold(v.Name, c.Name) {
			fail(w, 409, "该分类名称已存在")
			return
		}
	}
	updated := append([]category(nil), s.categories...)
	status := http.StatusOK
	if list {
		updated = append(updated, c)
		status = http.StatusCreated
	} else {
		updated[idx] = c
	}
	if err = s.saveCategories(updated); err != nil {
		internal(w, err)
		return
	}
	jsonReply(w, status, map[string]any{"category": c})
}
