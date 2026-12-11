package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

type formError struct {
	status  int
	message string
}

func (e formError) Error() string  { return e.message }
func badForm(message string) error { return formError{400, message} }

type itemForm struct {
	name, production, unit, expiry, category string
	amount, source                           string
	life                                     int
	keep                                     []int // nil keeps all current photos. An empty JSON array removes all.
	newFiles                                 []string
	revision                                 *int
}

func readItemForm(w http.ResponseWriter, r *http.Request, dir string, previous item) (itemForm, error) {
	var form itemForm
	r.Body = http.MaxBytesReader(w, r.Body, 2*maxPhoto+128*1024)
	mr, err := r.MultipartReader()
	if err != nil {
		return form, badForm("请使用表单提交物品信息")
	}
	values := map[string]string{}
	for {
		part, err := mr.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return form, badForm("表单不完整或超过大小限制")
		}
		key := part.FormName()
		if key == "photos" {
			b, err := readLimited(part, maxPhoto)
			if err != nil {
				return form, formError{413, "单张照片不能超过 8 MiB"}
			}
			if len(b) == 0 && part.FileName() == "" {
				continue
			}
			if len(form.newFiles) >= 2 {
				return form, badForm("每件物品最多可上传两张照片")
			}
			if !validPhoto(b) {
				return form, badForm("请上传有效的 JPEG、PNG 或静态 WebP 照片，最多 4800 万像素")
			}
			token, err := newID()
			if err != nil {
				return form, err
			}
			key := "photo-" + token
			if err = saveFile(filepath.Join(dir, key), b); err != nil {
				return form, err
			}
			form.newFiles = append(form.newFiles, key)
			continue
		}
		switch key {
		case "name", "productionDate", "shelfLife", "unit", "purchaseAmount", "source", "categoryId", "revision", "keepPhotos":
		default:
			return form, badForm("表单包含未知字段")
		}
		if _, ok := values[key]; ok {
			return form, badForm("表单字段重复")
		}
		b, err := readLimited(part, 2048)
		if err != nil || !utf8.Valid(b) {
			return form, badForm("表单字段过长或编码无效")
		}
		values[key] = strings.TrimSpace(string(b))
	}
	form.name = values["name"]
	if !validName(form.name, 120) {
		return form, badForm("物品名称须为 1 至 120 个有效字符")
	}
	form.category = values["categoryId"]
	form.production = values["productionDate"]
	if form.production == "" {
		form.production = previous.ProductionDate
	}
	form.life, form.unit = previous.ShelfLife, previous.Unit
	if value, present := values["shelfLife"]; present {
		form.life = 0
		if value != "" {
			form.life, err = strconv.Atoi(value)
			if err != nil {
				return form, badForm("有效期须为 1 至 9999 的整数，或留空")
			}
		}
		if value, present := values["unit"]; present {
			form.unit = value
		}
	}
	if form.life == 0 {
		form.unit = ""
	}
	form.expiry, err = dateAfter(form.production, form.life, form.unit)
	if err != nil {
		return form, badForm(err.Error())
	}
	form.amount = previous.PurchaseAmount
	if value, present := values["purchaseAmount"]; present {
		form.amount, err = purchaseAmount(value)
		if err != nil {
			return form, err
		}
	}
	form.source = previous.Source
	if value, present := values["source"]; present {
		if value != "" && !validName(value, 80) {
			return form, badForm("来源最多可填写 80 个有效字符")
		}
		form.source = value
	}
	if value, ok := values["revision"]; ok {
		n, err := strconv.Atoi(value)
		if err != nil || n < 0 {
			return form, badForm("无效的记录版本，请刷新后重试")
		}
		form.revision = &n
	}
	if value, ok := values["keepPhotos"]; ok {
		var indices []*int
		if err = json.Unmarshal([]byte(value), &indices); err != nil || indices == nil || len(indices) > 2 {
			return form, badForm("保留照片列表无效")
		}
		form.keep = make([]int, 0, len(indices))
		for _, n := range indices {
			if n == nil {
				return form, badForm("保留照片的序号无效")
			}
			form.keep = append(form.keep, *n)
		}
	}
	return form, nil
}

// Keep money in decimal notation from the HTTP form through storage and JSON.
func purchaseAmount(value string) (string, error) {
	if value == "" {
		return "", nil
	}
	whole, fraction, decimal := strings.Cut(value, ".")
	if whole == "" || (decimal && fraction == "") || len(fraction) > 2 ||
		strings.Trim(whole, "0123456789") != "" || strings.Trim(fraction, "0123456789") != "" {
		return "", badForm("购入金额须为非负金额，最多保留两位小数")
	}
	whole = strings.TrimLeft(whole, "0")
	if whole == "" {
		whole = "0"
	}
	return whole + "." + (fraction + "00")[:2], nil
}

func (s *store) writeItem(w http.ResponseWriter, r *http.Request, id string, actor requestActor) {
	creating := id == ""
	var previous item
	if creating {
		username := actor.notificationRecipient
		if !actor.web {
			username = recorder(r)
		}
		if !actor.web && !s.dev && username == "" {
			fail(w, 401, "未取得有效的绿联账号名，无法保存物品。请从 NAS 桌面重新打开应用。")
			return
		}
		createdID, err := newID()
		if err != nil {
			internal(w, err)
			return
		}
		now := time.Now()
		previous = item{ID: createdID, Recorder: username, CreatedAt: now.UTC().Format(time.RFC3339Nano), CategoryID: uncategorized, ProductionDate: now.In(householdZone).Format("2006-01-02")}
	} else {
		s.mu.RLock()
		var ok bool
		previous, ok = s.items[id]
		s.mu.RUnlock()
		if !ok {
			fail(w, 404, "未找到这条物品记录")
			return
		}
	}
	select {
	case s.uploads <- struct{}{}:
		defer func() { <-s.uploads }()
	default:
		fail(w, 429, "正在处理其他照片，请稍后重试")
		return
	}
	dir, err := os.MkdirTemp(s.dir, ".incoming-")
	if err != nil {
		internal(w, err)
		return
	}
	defer os.RemoveAll(dir)
	form, err := readItemForm(w, r, dir, previous)
	var updated item
	if err == nil {
		updated, err = s.commitItem(previous, creating, form, dir)
	}
	if err != nil {
		var invalid formError
		if errors.As(err, &invalid) {
			fail(w, invalid.status, invalid.message)
		} else {
			internal(w, err)
		}
		return
	}
	status := 200
	if creating {
		status = 201
	}
	jsonReply(w, status, map[string]any{"item": updated})
}

// New images are staged with unique names. Replacing item.json publishes all
// field and photo edits at once; until then readers continue using the old files.
func (s *store) commitItem(snapshot item, creating bool, f itemForm, stage string) (item, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	current := snapshot
	if !creating {
		current = s.items[snapshot.ID]
		if current.Revision != snapshot.Revision || (f.revision != nil && *f.revision != current.Revision) {
			return item{}, formError{409, "这条记录已被修改，请刷新后重新编辑"}
		}
	}
	updated := current // Consume/restore can run during upload. Keep its latest value.
	if f.category != "" {
		updated.CategoryID = f.category
	}
	if s.categoryIndex(updated.CategoryID) < 0 {
		return item{}, badForm("所选分类不存在，请刷新后重试")
	}
	updated.Name, updated.ProductionDate, updated.Unit, updated.ShelfLife, updated.ExpiryDate = f.name, f.production, f.unit, f.life, f.expiry
	updated.PurchaseAmount, updated.Source = f.amount, f.source
	keep := f.keep
	if keep == nil {
		for n := range current.Photos {
			keep = append(keep, n)
		}
	}
	if len(keep)+len(f.newFiles) > 2 {
		return item{}, badForm("每件物品最多可保存两张照片")
	}
	retained := map[string]bool{}
	updated.photoFiles = make([]string, 0, 2)
	for _, n := range keep {
		if n < 0 || n >= len(current.Photos) {
			return item{}, badForm("保留照片的序号无效")
		}
		filename := current.photoFile(n)
		if retained[filename] {
			return item{}, badForm("不能重复保留同一张照片")
		}
		retained[filename] = true
		updated.photoFiles = append(updated.photoFiles, filename)
	}
	updated.Revision++
	updated.photoFiles = append(updated.photoFiles, f.newFiles...)
	updated.Photos = make([]string, len(updated.photoFiles))
	for n := range updated.Photos {
		updated.Photos[n] = fmt.Sprintf("api/items/%s/photos/%d?v=%d", updated.ID, n, updated.Revision)
	}
	dest := filepath.Join(s.dir, current.ID)
	if creating {
		if err := saveMeta(stage, updated); err != nil {
			return item{}, err
		}
		if err := syncDirectory(stage); err != nil {
			return item{}, err
		}
		if err := os.Rename(stage, dest); err != nil {
			return item{}, err
		}
		if err := syncDirectory(s.dir); err != nil {
			log.Printf("persist item directory: %v", err)
		}
	} else {
		moved := make([]string, 0, len(f.newFiles))
		for _, file := range f.newFiles {
			if err := os.Rename(filepath.Join(stage, file), filepath.Join(dest, file)); err != nil {
				removeFiles(dest, moved)
				return item{}, err
			}
			moved = append(moved, file)
		}
		if len(moved) != 0 {
			if err := syncDirectory(dest); err != nil {
				removeFiles(dest, moved)
				return item{}, err
			}
		}
		if err := saveMeta(dest, updated); err != nil {
			removeFiles(dest, moved)
			return item{}, err
		}
		// Retain the old images until the updated manifest is durable.
		if err := syncDirectory(dest); err != nil {
			log.Printf("persist item metadata: %v", err)
		} else {
			for n := range current.Photos {
				if old := current.photoFile(n); !retained[old] {
					removeFiles(dest, []string{old})
				}
			}
		}
	}
	s.items[updated.ID] = updated
	return updated, nil
}

func removeFiles(dir string, names []string) {
	for _, name := range names {
		if err := os.Remove(filepath.Join(dir, name)); err != nil && !errors.Is(err, os.ErrNotExist) {
			log.Printf("remove unused photo: %v", err)
		}
	}
}

func syncDirectory(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Sync()
}

func (s *store) servePhoto(w http.ResponseWriter, r *http.Request, id, index string) {
	if r.Method != "GET" && r.Method != "HEAD" {
		method(w, "GET, HEAD")
		return
	}
	s.mu.RLock()
	i, ok := s.items[id]
	n, err := strconv.Atoi(index)
	if !ok || err != nil || n < 0 || n >= len(i.Photos) || strconv.Itoa(n) != index {
		s.mu.RUnlock()
		fail(w, 404, "未找到照片")
		return
	}
	// Open while locked. An edit may unlink this immutable file afterwards,
	// but a reader with the descriptor will still return the complete image.
	f, err := os.Open(filepath.Join(s.dir, id, i.photoFile(n)))
	s.mu.RUnlock()
	if err != nil {
		internal(w, err)
		return
	}
	defer f.Close()
	w.Header().Set("Cache-Control", "private, no-store")
	http.ServeContent(w, r, "photo", time.Time{}, f)
}
