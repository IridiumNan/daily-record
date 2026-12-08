package web

import (
	"bytes"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"daily-record/internal/store"
)

const (
	maxBodyBytes  = 1 << 20 // 1 MiB
	maxTextRunes  = 4000
	maxFields     = 50
	maxTitleRunes = 100
	maxLabelRunes = 60
)

func (s *Server) today() string {
	return s.now().Format("2006-01-02")
}

// handleHome redirects to today's first unfilled form, or to the completion
// page when everything is filled.
func (s *Server) handleHome(w http.ResponseWriter, r *http.Request) {
	if len(s.store.ActiveForms()) == 0 {
		http.Redirect(w, r, "/todo/0", http.StatusFound)
		return
	}
	index := s.store.FirstUnfilled(s.today())
	if index < 0 {
		http.Redirect(w, r, "/todo/done", http.StatusFound)
		return
	}
	http.Redirect(w, r, fmt.Sprintf("/todo/%d", index), http.StatusFound)
}

func (s *Server) handleTodoGet(w http.ResponseWriter, r *http.Request) {
	index, ok := parseTodoIndex(r.PathValue("index"))
	if !ok {
		http.Redirect(w, r, "/todo/0", http.StatusFound)
		return
	}
	active := s.store.ActiveForms()
	if len(active) == 0 {
		s.renderEmpty(w)
		return
	}
	if index < 0 {
		http.Redirect(w, r, "/todo/0", http.StatusFound)
		return
	}
	if index >= len(active) {
		http.Redirect(w, r, "/todo/done", http.StatusFound)
		return
	}

	form := active[index]
	today := s.today()
	edit := r.URL.Query().Get("mode") == "edit"

	if !edit && s.store.SubmittedOn(form.ID, today) {
		next := s.store.FirstUnfilled(today)
		nextURL := "/todo/done"
		if next >= 0 {
			nextURL = fmt.Sprintf("/todo/%d", next)
		}
		s.render(w, "filled", http.StatusOK, filledPage{
			basePage: basePage{PageTitle: "今日已填写", Nav: "todo"},
			Form:     form,
			Today:    today,
			Index:    index + 1,
			Total:    len(active),
			NextURL:  nextURL,
			EditURL:  fmt.Sprintf("/todo/%d?mode=edit", index),
		})
		return
	}

	var values map[string]string
	showPrevious := true
	if edit {
		latest, found, err := s.store.LatestRecordOn(form.ID, today)
		switch {
		case err != nil:
			s.logger.Warn("read latest record for edit", "form", form.ID, "err", err)
		case found:
			values = latest
			// The form is already prefilled with today's values, so a second
			// read-only copy would be redundant.
			showPrevious = false
		}
	}
	var previous *previousPage
	if showPrevious {
		previous = s.loadPrevious(form)
	}
	s.renderTodo(w, form, index, len(active), values, edit, previous, showPrevious, "", http.StatusOK)
}

func (s *Server) handleTodoPost(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, maxBodyBytes)

	index, ok := parseTodoIndex(r.PathValue("index"))
	if !ok {
		http.Redirect(w, r, "/todo/0", http.StatusSeeOther)
		return
	}
	active := s.store.ActiveForms()
	if len(active) == 0 {
		http.Redirect(w, r, "/todo/0", http.StatusSeeOther)
		return
	}
	if index < 0 {
		http.Redirect(w, r, "/todo/0", http.StatusSeeOther)
		return
	}
	if index >= len(active) {
		http.Redirect(w, r, "/todo/done", http.StatusSeeOther)
		return
	}

	if err := r.ParseForm(); err != nil {
		s.renderError(w, http.StatusBadRequest, "提交内容无法解析", "请求体过大或格式不正确，请返回后重试。")
		return
	}

	form := active[index]
	edit := r.PostFormValue("_mode") == "edit"
	if posted := strings.TrimSpace(r.PostFormValue("_form_id")); posted != "" && posted != form.ID {
		s.renderError(w, http.StatusConflict, "表单顺序已变化",
			"待办列表在提交前发生了变化，本次提交没有保存。请返回今日待办，重新填写当前表单。")
		return
	}

	values := make(map[string]string, len(form.Fields))
	var problems []string
	for _, field := range form.Fields {
		raw := r.PostFormValue(field.Key)
		switch field.Type {
		case store.FieldRating:
			raw = strings.TrimSpace(raw)
			if raw == "" {
				problems = append(problems, fmt.Sprintf("「%s」请选择一个 1-10 的评分。", field.Label))
				continue
			}
			n, err := strconv.Atoi(raw)
			if err != nil || n < 1 || n > 10 {
				problems = append(problems, fmt.Sprintf("「%s」的评分必须是 1-10 的整数。", field.Label))
				continue
			}
			values[field.Key] = strconv.Itoa(n)
		default:
			raw = strings.TrimSpace(raw)
			if utf8.RuneCountInString(raw) > maxTextRunes {
				problems = append(problems, fmt.Sprintf("「%s」不能超过 %d 个字符。", field.Label, maxTextRunes))
				continue
			}
			values[field.Key] = raw
		}
	}
	if len(problems) > 0 {
		var previous *previousPage
		showPrevious := !edit
		if showPrevious {
			previous = s.loadPrevious(form)
		}
		s.renderTodo(w, form, index, len(active), values, edit, previous, showPrevious, strings.Join(problems, " "), http.StatusBadRequest)
		return
	}

	if err := s.store.AppendRecord(form.ID, values, s.now()); err != nil {
		var validation *store.ValidationError
		if errors.As(err, &validation) {
			var previous *previousPage
			showPrevious := !edit
			if showPrevious {
				previous = s.loadPrevious(form)
			}
			s.renderTodo(w, form, index, len(active), values, edit, previous, showPrevious, validation.Message, http.StatusBadRequest)
			return
		}
		s.logger.Error("append record", "form", form.ID, "err", err)
		s.renderError(w, http.StatusInternalServerError, "保存失败", "记录未能写入磁盘，请稍后重试。")
		return
	}

	if index+1 < len(active) {
		http.Redirect(w, r, fmt.Sprintf("/todo/%d", index+1), http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, "/todo/done", http.StatusSeeOther)
}

func (s *Server) renderTodo(w http.ResponseWriter, form store.Form, index, total int, values map[string]string, edit bool, previous *previousPage, showPrevious bool, message string, status int) {
	body, err := s.formBody(form, values)
	if err != nil {
		s.logger.Error("render form fragment", "form", form.ID, "err", err)
		s.renderError(w, http.StatusInternalServerError, "渲染表单失败", "表单控件未能生成，请稍后重试。")
		return
	}
	s.render(w, "todo", status, todoPage{
		basePage:     basePage{PageTitle: form.Title, Nav: "todo"},
		Form:         form,
		FormBody:     body,
		Action:       fmt.Sprintf("/todo/%d", index),
		Today:        s.today(),
		Index:        index + 1,
		Total:        total,
		HasNext:      index+1 < total,
		IsEditMode:   edit,
		Error:        message,
		ShowPrevious: showPrevious,
		Previous:     previous,
	})
}

// loadPrevious builds the read-only reference block from the latest saved
// record. It returns nil when the form has no records.
func (s *Server) loadPrevious(form store.Form) *previousPage {
	record, found, err := s.store.LatestRecord(form.ID)
	if err != nil {
		s.logger.Warn("read latest record for reference", "form", form.ID, "err", err)
		return nil
	}
	if !found {
		return nil
	}
	return buildPreviousPage(form, record)
}

func buildPreviousPage(form store.Form, record store.Record) *previousPage {
	page := &previousPage{Date: record.Date}
	if ts, err := time.Parse("2006-01-02 15:04:05", record.Timestamp); err == nil {
		page.Time = ts.Format("15:04")
	}
	for _, field := range form.Fields {
		value := strings.TrimSpace(record.Values[field.Key])
		item := previousItem{Label: field.Label}
		if field.Type == store.FieldRating {
			item.IsRating = true
			if n, err := strconv.Atoi(value); err == nil && n >= 1 && n <= 10 {
				item.Rating = n
			}
		} else {
			item.Text = value
		}
		page.Items = append(page.Items, item)
	}
	return page
}

func (s *Server) handleDone(w http.ResponseWriter, r *http.Request) {
	active := s.store.ActiveForms()
	today := s.today()
	entries := make([]doneEntry, 0, len(active))
	for i, form := range active {
		if !s.store.SubmittedOn(form.ID, today) {
			continue
		}
		entries = append(entries, doneEntry{
			Title:   form.Title,
			EditURL: fmt.Sprintf("/todo/%d?mode=edit", i),
		})
	}
	s.render(w, "done", http.StatusOK, donePage{
		basePage:     basePage{PageTitle: "今日完成", Nav: "todo"},
		Today:        today,
		NoActive:     len(active) == 0,
		AllSubmitted: len(active) > 0 && len(entries) == len(active),
		Total:        len(active),
		Submitted:    len(entries),
		Remaining:    len(active) - len(entries),
		Entries:      entries,
	})
}

func (s *Server) handleForms(w http.ResponseWriter, r *http.Request) {
	// Use one snapshot so the active/archived split and queue indexes stay
	// consistent even if a form is created or archived concurrently.
	all := s.store.AllForms()
	today := s.today()

	activeRows := make([]formRow, 0, len(all))
	archivedRows := make([]formRow, 0, len(all))
	for _, form := range all {
		if form.Archived() {
			archivedRows = append(archivedRows, formRow{Form: form, Index: -1})
			continue
		}
		activeRows = append(activeRows, formRow{
			Form:           form,
			Index:          len(activeRows),
			Active:         true,
			SubmittedToday: s.store.SubmittedOn(form.ID, today),
		})
	}
	s.render(w, "forms", http.StatusOK, formsPage{
		basePage:     basePage{PageTitle: "表单管理", Nav: "forms"},
		ActiveRows:   activeRows,
		ArchivedRows: archivedRows,
		Total:        len(all),
		Today:        today,
	})
}

func (s *Server) handleNewForm(w http.ResponseWriter, r *http.Request) {
	s.render(w, "new_form", http.StatusOK, newFormPage{
		basePage: basePage{PageTitle: "新建表单", Nav: "new"},
		Rows:     []newFormRow{{Type: string(store.FieldRating)}},
	})
}

func (s *Server) handleCreateForm(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, maxBodyBytes)
	if err := r.ParseForm(); err != nil {
		s.renderError(w, http.StatusBadRequest, "提交内容无法解析", "请求体过大或格式不正确，请返回后重试。")
		return
	}

	title := strings.TrimSpace(r.PostFormValue("title"))
	labels := r.PostForm["label"]
	types := r.PostForm["type"]

	count := len(labels)
	if len(types) > count {
		count = len(types)
	}

	var problems []string
	if count > maxFields {
		problems = append(problems, fmt.Sprintf("字段数量不能超过 %d 个。", maxFields))
		// Only keep the first maxFields rows for validation and redisplay;
		// this bounds work for a single oversized request.
		count = maxFields
	}
	rows := make([]newFormRow, 0, count)
	for i := 0; i < count; i++ {
		row := newFormRow{Type: string(store.FieldRating)}
		if i < len(labels) {
			row.Label = strings.TrimSpace(labels[i])
		}
		if i < len(types) && strings.TrimSpace(types[i]) == string(store.FieldText) {
			row.Type = string(store.FieldText)
		}
		rows = append(rows, row)
	}
	if len(rows) == 0 {
		rows = []newFormRow{{Type: string(store.FieldRating)}}
	}

	if title == "" {
		problems = append(problems, "请填写表单标题。")
	} else if utf8.RuneCountInString(title) > maxTitleRunes {
		problems = append(problems, fmt.Sprintf("表单标题不能超过 %d 个字符。", maxTitleRunes))
	}

	fields := make([]store.Field, 0, len(rows))
	for i, row := range rows {
		if row.Label == "" {
			problems = append(problems, fmt.Sprintf("第 %d 个字段缺少名称。", i+1))
			continue
		}
		if utf8.RuneCountInString(row.Label) > maxLabelRunes {
			problems = append(problems, fmt.Sprintf("字段「%s」的名称不能超过 %d 个字符。", row.Label, maxLabelRunes))
			continue
		}
		fieldType := store.FieldRating
		if row.Type == string(store.FieldText) {
			fieldType = store.FieldText
		}
		fields = append(fields, store.Field{
			Key:   fmt.Sprintf("field_%d", len(fields)+1),
			Label: row.Label,
			Type:  fieldType,
		})
	}

	if len(problems) > 0 {
		s.render(w, "new_form", http.StatusBadRequest, newFormPage{
			basePage: basePage{PageTitle: "新建表单", Nav: "new"},
			Title:    title,
			Rows:     rows,
			Error:    strings.Join(problems, " "),
		})
		return
	}

	form, err := s.store.CreateForm(title, fields)
	if err != nil {
		var validation *store.ValidationError
		if errors.As(err, &validation) {
			s.render(w, "new_form", http.StatusBadRequest, newFormPage{
				basePage: basePage{PageTitle: "新建表单", Nav: "new"},
				Title:    title,
				Rows:     rows,
				Error:    validation.Message,
			})
			return
		}
		s.logger.Error("create form", "title", title, "err", err)
		s.renderError(w, http.StatusInternalServerError, "创建表单失败", "表单元数据或 CSV 文件未能写入磁盘，请稍后重试。")
		return
	}

	// Build the fragment immediately after creation, as required by the
	// design. A failure here is non-fatal: the fragment is built lazily on
	// the first request instead.
	if body, err := renderFields(form, nil); err == nil {
		s.fragments.Set(form.ID, body)
	} else {
		s.logger.Error("pre-render new form", "form", form.ID, "err", err)
	}

	http.Redirect(w, r, "/forms", http.StatusSeeOther)
}

func (s *Server) handleArchive(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if _, err := s.store.ToggleArchived(id); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			s.renderError(w, http.StatusNotFound, "表单不存在", "没有找到这个表单，它可能已经被删除。")
			return
		}
		s.logger.Error("toggle archive", "form", id, "err", err)
		s.renderError(w, http.StatusInternalServerError, "操作失败", "归档状态未能保存，请稍后重试。")
		return
	}
	http.Redirect(w, r, "/forms", http.StatusSeeOther)
}

func (s *Server) handleExportOne(w http.ResponseWriter, r *http.Request) {
	file := r.PathValue("file")
	if !strings.HasSuffix(file, ".csv") {
		s.renderError(w, http.StatusNotFound, "文件不存在", "导出地址无效，请从表单管理页下载 CSV。")
		return
	}
	id := strings.TrimSuffix(file, ".csv")
	data, err := s.store.SnapshotCSV(id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) || errors.Is(err, os.ErrNotExist) {
			s.renderError(w, http.StatusNotFound, "文件不存在", "CSV 文件不存在，可能尚未初始化。")
			return
		}
		s.logger.Error("snapshot csv", "form", id, "err", err)
		s.renderError(w, http.StatusInternalServerError, "读取失败", "CSV 文件无法读取，请稍后重试。")
		return
	}
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", id+".csv"))
	w.Header().Set("Cache-Control", "no-store")
	http.ServeContent(w, r, id+".csv", time.Time{}, bytes.NewReader(data))
}

func (s *Server) handleExportAll(w http.ResponseWriter, r *http.Request) {
	filename := fmt.Sprintf("daily-record-%s.zip", s.today())
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", filename))
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	if r.Method == http.MethodHead {
		return
	}
	if err := s.store.WriteZip(w); err != nil {
		s.logger.Error("export zip", "err", err)
	}
}

func (s *Server) handleMethodNotAllowed(w http.ResponseWriter, r *http.Request) {
	s.renderError(w, http.StatusMethodNotAllowed, "请求方式不支持", "这个地址不支持当前请求方式，请从页面上的按钮重新操作。")
}

func (s *Server) handleNotFound(w http.ResponseWriter, r *http.Request) {
	s.renderError(w, http.StatusNotFound, "页面不存在", "请求的地址不存在，请从下面的入口重新开始。")
}

func (s *Server) renderEmpty(w http.ResponseWriter) {
	s.render(w, "empty", http.StatusOK, emptyPage{
		basePage: basePage{PageTitle: "暂无待办", Nav: "todo"},
		Today:    s.today(),
	})
}

func parseTodoIndex(raw string) (int, bool) {
	n, err := strconv.Atoi(raw)
	if err != nil {
		return 0, false
	}
	return n, true
}
