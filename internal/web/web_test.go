package web

import (
	"archive/zip"
	"bytes"
	"encoding/csv"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"daily-record/internal/store"
)

type testApp struct {
	t      *testing.T
	store  *store.Store
	server *Server
	now    time.Time
}

func newTestApp(t *testing.T) *testApp {
	t.Helper()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, &slog.HandlerOptions{Level: slog.LevelError}))
	server, err := New(st, logger)
	if err != nil {
		t.Fatalf("web.New: %v", err)
	}
	app := &testApp{
		t:      t,
		store:  st,
		server: server,
		now:    time.Date(2026, 12, 6, 18, 10, 5, 0, time.Local),
	}
	server.now = func() time.Time { return app.now }
	return app
}

func (a *testApp) do(method, target string, form url.Values) *httptest.ResponseRecorder {
	a.t.Helper()
	var body io.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	}
	req := httptest.NewRequest(method, target, body)
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	rec := httptest.NewRecorder()
	a.server.Handler().ServeHTTP(rec, req)
	return rec
}

func (a *testApp) get(target string) *httptest.ResponseRecorder {
	a.t.Helper()
	return a.do(http.MethodGet, target, nil)
}

func (a *testApp) post(target string, form url.Values) *httptest.ResponseRecorder {
	a.t.Helper()
	return a.do(http.MethodPost, target, form)
}

func (a *testApp) addForm(title string, fields ...store.Field) store.Form {
	a.t.Helper()
	if len(fields) == 0 {
		fields = []store.Field{{Key: "field_1", Label: "精力", Type: store.FieldRating}}
	}
	form, err := a.store.CreateForm(title, fields)
	if err != nil {
		a.t.Fatalf("CreateForm(%q): %v", title, err)
	}
	return form
}

func requireStatus(t *testing.T, rec *httptest.ResponseRecorder, want int) {
	t.Helper()
	if rec.Code != want {
		t.Fatalf("status = %d, want %d (body: %s)", rec.Code, want, snippet(rec.Body.String()))
	}
}

func requireLocation(t *testing.T, rec *httptest.ResponseRecorder, want string) {
	t.Helper()
	if got := rec.Header().Get("Location"); got != want {
		t.Fatalf("Location = %q, want %q", got, want)
	}
}

func requireContains(t *testing.T, body string, parts ...string) {
	t.Helper()
	for _, part := range parts {
		if !strings.Contains(body, part) {
			t.Fatalf("body does not contain %q\n%s", part, snippet(body))
		}
	}
}

func requireNotContains(t *testing.T, body string, parts ...string) {
	t.Helper()
	for _, part := range parts {
		if strings.Contains(body, part) {
			t.Fatalf("body unexpectedly contains %q\n%s", part, snippet(body))
		}
	}
}

func snippet(body string) string {
	body = strings.TrimSpace(body)
	if len(body) > 1200 {
		return body[:1200] + "…"
	}
	return body
}

func TestHomeRedirects(t *testing.T) {
	app := newTestApp(t)

	rec := app.get("/")
	requireStatus(t, rec, http.StatusFound)
	requireLocation(t, rec, "/todo/0")

	app.addForm("第一个")
	app.addForm("第二个")

	rec = app.get("/")
	requireStatus(t, rec, http.StatusFound)
	requireLocation(t, rec, "/todo/0")

	rec = app.post("/todo/0", url.Values{"field_1": {"7"}})
	requireStatus(t, rec, http.StatusSeeOther)
	requireLocation(t, rec, "/todo/1")

	rec = app.get("/")
	requireStatus(t, rec, http.StatusFound)
	requireLocation(t, rec, "/todo/1")

	rec = app.post("/todo/1", url.Values{"field_1": {"8"}})
	requireStatus(t, rec, http.StatusSeeOther)
	requireLocation(t, rec, "/todo/done")

	rec = app.get("/")
	requireStatus(t, rec, http.StatusFound)
	requireLocation(t, rec, "/todo/done")
}

func TestTodoFlow(t *testing.T) {
	app := newTestApp(t)
	app.addForm("午休追踪",
		store.Field{Key: "field_1", Label: "下午整体精力", Type: store.FieldRating},
		store.Field{Key: "field_2", Label: "备注", Type: store.FieldText},
	)

	body := app.get("/todo/0").Body.String()
	requireContains(t, body, "午休追踪", "第 1 / 1 个表单", "name=\"field_1\"", "name=\"field_2\"", "提交")
	requireNotContains(t, body, "保存并进入下一个表单", "修改模式")
	if got := strings.Count(body, `type="radio"`); got != 10 {
		t.Errorf("radio count = %d, want 10", got)
	}

	app.addForm("第二个")
	body = app.get("/todo/0").Body.String()
	requireContains(t, body, "保存并进入下一个表单", "第 1 / 2 个表单")

	// Missing rating.
	rec := app.post("/todo/0", url.Values{"field_2": {"咖啡 3 杯"}})
	requireStatus(t, rec, http.StatusBadRequest)
	requireContains(t, rec.Body.String(), "请选择一个 1-10 的评分", "咖啡 3 杯")

	// Out-of-range rating, with text preserved.
	rec = app.post("/todo/0", url.Values{"field_1": {"11"}, "field_2": {"咖啡 3 杯"}})
	requireStatus(t, rec, http.StatusBadRequest)
	requireContains(t, rec.Body.String(), "评分必须是 1-10 的整数", "咖啡 3 杯")
	if got := app.store.LastSubmittedDate(app.store.ActiveForms()[0].ID); got != "" {
		t.Errorf("record was written despite validation failure (last date %q)", got)
	}

	rec = app.post("/todo/0", url.Values{"field_1": {"8"}, "field_2": {"  咖啡 3 杯, 散步\n"}})
	requireStatus(t, rec, http.StatusSeeOther)
	requireLocation(t, rec, "/todo/1")

	first := app.store.ActiveForms()[0]
	values, found, err := app.store.LatestRecordOn(first.ID, "2026-12-06")
	if err != nil || !found {
		t.Fatalf("LatestRecordOn: found=%v err=%v", found, err)
	}
	if values["field_1"] != "8" || values["field_2"] != "咖啡 3 杯, 散步" {
		t.Errorf("stored values = %v", values)
	}

	body = app.get("/todo/1").Body.String()
	requireContains(t, body, "第二个", "提交", "第 2 / 2 个表单")
	requireNotContains(t, body, "保存并进入下一个表单")

	rec = app.post("/todo/1", url.Values{"field_1": {"5"}})
	requireStatus(t, rec, http.StatusSeeOther)
	requireLocation(t, rec, "/todo/done")

	body = app.get("/todo/done").Body.String()
	requireContains(t, body, "今日表单已经全部提交", "午休追踪", "第二个", "/todo/0?mode=edit", "/todo/1?mode=edit", "创建新表单", "查看 / 导出所有数据")
}

func TestFilledPageAndEditMode(t *testing.T) {
	app := newTestApp(t)
	form := app.addForm("单表单",
		store.Field{Key: "field_1", Label: "精力", Type: store.FieldRating},
		store.Field{Key: "field_2", Label: "备注", Type: store.FieldText},
	)

	rec := app.post("/todo/0", url.Values{"field_1": {"8"}, "field_2": {"第一次"}})
	requireStatus(t, rec, http.StatusSeeOther)
	requireLocation(t, rec, "/todo/done")

	body := app.get("/todo/0").Body.String()
	requireContains(t, body, "今日已填写", "修改此表单", "/todo/0?mode=edit", "/todo/done", "跳转到待办")
	requireNotContains(t, body, "保存并进入下一个表单")

	body = app.get("/todo/0?mode=edit").Body.String()
	requireContains(t, body, "修改模式", `value="8" required checked`, "第一次", "提交", `name="_mode" value="edit"`)
	requireNotContains(t, body, "今日已填写")

	// A validation failure in edit mode keeps the edit banner and entered text.
	rec = app.post("/todo/0", url.Values{"_mode": {"edit"}, "field_1": {"11"}, "field_2": {"第三次"}})
	requireStatus(t, rec, http.StatusBadRequest)
	requireContains(t, rec.Body.String(), "修改模式", "评分必须是 1-10 的整数", "第三次")
	requireNotContains(t, rec.Body.String(), "上次填写")

	// Editing appends a new row instead of overwriting.
	rec = app.post("/todo/0", url.Values{"_form_id": {form.ID}, "_mode": {"edit"}, "field_1": {"9"}, "field_2": {"第二次"}})
	requireStatus(t, rec, http.StatusSeeOther)
	requireLocation(t, rec, "/todo/done")

	if got := len(countRecordRows(t, app, form.ID)); got != 2 {
		t.Fatalf("record rows = %d, want 2 appended rows", got)
	}
	values, found, err := app.store.LatestRecordOn(form.ID, "2026-12-06")
	if err != nil || !found {
		t.Fatalf("LatestRecordOn: found=%v err=%v", found, err)
	}
	if values["field_1"] != "9" || values["field_2"] != "第二次" {
		t.Errorf("latest values = %v, want the edited submission", values)
	}

	// A stale hidden form id must not write into the wrong form.
	before := len(countRecordRows(t, app, form.ID))
	rec = app.post("/todo/0", url.Values{"_form_id": {"different"}, "field_1": {"3"}})
	requireStatus(t, rec, http.StatusConflict)
	requireContains(t, rec.Body.String(), "表单顺序已变化")
	if after := len(countRecordRows(t, app, form.ID)); after != before {
		t.Errorf("record rows changed from %d to %d after a conflict", before, after)
	}
}

func TestTodoIndexBoundsAndEmptyQueue(t *testing.T) {
	app := newTestApp(t)

	body := app.get("/todo/0").Body.String()
	requireContains(t, body, "还没有进行中的表单", "创建表单")
	rec := app.get("/todo/99")
	requireStatus(t, rec, http.StatusOK)
	requireContains(t, rec.Body.String(), "还没有进行中的表单")
	rec = app.post("/todo/0", url.Values{"field_1": {"5"}})
	requireStatus(t, rec, http.StatusSeeOther)
	requireLocation(t, rec, "/todo/0")

	app.addForm("唯一表单")
	rec = app.get("/todo/99")
	requireStatus(t, rec, http.StatusFound)
	requireLocation(t, rec, "/todo/done")
	rec = app.get("/todo/-1")
	requireStatus(t, rec, http.StatusFound)
	requireLocation(t, rec, "/todo/0")
	rec = app.get("/todo/abc")
	requireStatus(t, rec, http.StatusFound)
	requireLocation(t, rec, "/todo/0")

	app.post("/todo/0", url.Values{"field_1": {"6"}})
	rec = app.get("/todo/5")
	requireStatus(t, rec, http.StatusFound)
	requireLocation(t, rec, "/todo/done")
}

func TestCreateFormViaHTTP(t *testing.T) {
	app := newTestApp(t)

	body := app.get("/forms/new").Body.String()
	requireContains(t, body, "新建表单", "field-row-template", "/static/app.js", "添加字段")

	rec := app.post("/forms/new", url.Values{
		"title": {"午休与下午状态追踪"},
		"label": {"下午整体精力", "备注"},
		"type":  {"rating", "text"},
	})
	requireStatus(t, rec, http.StatusSeeOther)
	requireLocation(t, rec, "/forms")

	forms := app.store.AllForms()
	if len(forms) != 1 {
		t.Fatalf("forms = %d, want 1", len(forms))
	}
	form := forms[0]
	if form.Title != "午休与下午状态追踪" {
		t.Errorf("title = %q", form.Title)
	}
	if len(form.Fields) != 2 {
		t.Fatalf("fields = %d, want 2", len(form.Fields))
	}
	if form.Fields[0].Key != "field_1" || form.Fields[0].Type != store.FieldRating {
		t.Errorf("field 1 = %+v", form.Fields[0])
	}
	if form.Fields[1].Key != "field_2" || form.Fields[1].Type != store.FieldText {
		t.Errorf("field 2 = %+v", form.Fields[1])
	}
	if got := app.server.Fragments(); got != 1 {
		t.Errorf("fragment cache size = %d, want 1", got)
	}

	path, ok := app.store.CSVPath(form.ID)
	if !ok {
		t.Fatal("CSVPath not found")
	}
	if _, err := readCSVHeader(path); err != nil {
		t.Fatalf("CSV header: %v", err)
	}

	body = app.get("/forms").Body.String()
	requireContains(t, body, "午休与下午状态追踪", "今日未填", "/forms/"+form.ID+"/archive", "/export/"+form.ID+".csv", "进行中", "已归档")
	requireContains(t, body, "下午整体精力", "备注", "评分 1-10", "文本")

	// Newly created form is usable immediately via the cached fragment.
	body = app.get("/todo/0").Body.String()
	requireContains(t, body, "下午整体精力", "name=\"field_1\"", "name=\"field_2\"", "textarea")
	if got := strings.Count(body, `type="radio"`); got != 10 {
		t.Errorf("radio count = %d, want 10", got)
	}

	// Archive and unarchive.
	rec = app.post("/forms/"+form.ID+"/archive", nil)
	requireStatus(t, rec, http.StatusSeeOther)
	requireLocation(t, rec, "/forms")
	if got := len(app.store.ActiveForms()); got != 0 {
		t.Fatalf("active after archive = %d, want 0", got)
	}
	requireContains(t, app.get("/forms").Body.String(), "取消归档", "已归档")
	requireContains(t, app.get("/todo/0").Body.String(), "还没有进行中的表单")

	rec = app.post("/forms/"+form.ID+"/archive", nil)
	requireStatus(t, rec, http.StatusSeeOther)
	if got := len(app.store.ActiveForms()); got != 1 {
		t.Fatalf("active after unarchive = %d, want 1", got)
	}

	rec = app.post("/forms/unknown/archive", nil)
	requireStatus(t, rec, http.StatusNotFound)
}

func TestCreateFormValidation(t *testing.T) {
	app := newTestApp(t)

	rec := app.post("/forms/new", url.Values{
		"title": {""},
		"label": {"精力"},
		"type":  {"rating"},
	})
	requireStatus(t, rec, http.StatusBadRequest)
	requireContains(t, rec.Body.String(), "请填写表单标题", "精力")
	if got := len(app.store.AllForms()); got != 0 {
		t.Fatalf("forms = %d, want none after validation failure", got)
	}

	rec = app.post("/forms/new", url.Values{
		"title": {"标题"},
		"label": {"", "评分"},
		"type":  {"text", "rating"},
	})
	requireStatus(t, rec, http.StatusBadRequest)
	requireContains(t, rec.Body.String(), "第 1 个字段缺少名称")

	rec = app.post("/forms/new", url.Values{"title": {"只有标题"}})
	requireStatus(t, rec, http.StatusBadRequest)
	requireContains(t, rec.Body.String(), "第 1 个字段缺少名称")
}

func TestExports(t *testing.T) {
	app := newTestApp(t)
	form := app.addForm("导出测试")
	app.post("/todo/0", url.Values{"field_1": {"7"}})

	rec := app.get("/export/" + form.ID + ".csv")
	requireStatus(t, rec, http.StatusOK)
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/csv") {
		t.Errorf("Content-Type = %q, want text/csv", ct)
	}
	if cd := rec.Header().Get("Content-Disposition"); !strings.Contains(cd, form.ID+".csv") {
		t.Errorf("Content-Disposition = %q, want filename", cd)
	}
	body := rec.Body.String()
	requireContains(t, body, "date,timestamp,field_1", "2026-12-06", "2026-12-06 18:10:05", ",7")

	rec = app.get("/export/all.zip")
	requireStatus(t, rec, http.StatusOK)
	if ct := rec.Header().Get("Content-Type"); ct != "application/zip" {
		t.Errorf("Content-Type = %q, want application/zip", ct)
	}
	if cache := rec.Header().Get("Cache-Control"); cache != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", cache)
	}
	zr, err := zip.NewReader(bytes.NewReader(rec.Body.Bytes()), int64(rec.Body.Len()))
	if err != nil {
		t.Fatalf("zip.NewReader: %v", err)
	}
	if len(zr.File) != 1 || zr.File[0].Name != form.ID+".csv" {
		t.Fatalf("zip entries = %v", zr.File)
	}

	requireStatus(t, app.get("/export/missing.csv"), http.StatusNotFound)
	requireStatus(t, app.get("/export/"+form.ID+".txt"), http.StatusNotFound)
	requireStatus(t, app.get("/export/..%2Fforms.json"), http.StatusNotFound)
}

func TestStaticAssetsAndErrors(t *testing.T) {
	app := newTestApp(t)

	rec := app.get("/static/style.css")
	requireStatus(t, rec, http.StatusOK)
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/css") {
		t.Errorf("CSS Content-Type = %q", ct)
	}
	if cache := rec.Header().Get("Cache-Control"); !strings.Contains(cache, "max-age") {
		t.Errorf("CSS Cache-Control = %q, want max-age", cache)
	}
	requireContains(t, rec.Body.String(), ".rating-option", ".circle")

	rec = app.get("/static/app.js")
	requireStatus(t, rec, http.StatusOK)
	requireContains(t, rec.Body.String(), "MAX_FIELDS")

	rec = app.get("/nope")
	requireStatus(t, rec, http.StatusNotFound)
	requireContains(t, rec.Body.String(), "页面不存在")

	rec = app.post("/todo/done", nil)
	requireStatus(t, rec, http.StatusMethodNotAllowed)
	requireContains(t, rec.Body.String(), "请求方式不支持")

	body := app.get("/todo/done").Body.String()
	requireContains(t, body, "当前没有进行中的表单", "创建新表单")
}

func TestMidnightRollover(t *testing.T) {
	app := newTestApp(t)
	app.addForm("每日一项")
	app.post("/todo/0", url.Values{"field_1": {"8"}})

	requireContains(t, app.get("/todo/0").Body.String(), "今日已填写")

	app.now = app.now.AddDate(0, 0, 1)
	body := app.get("/todo/0").Body.String()
	requireContains(t, body, "name=\"field_1\"", "第 1 / 1 个表单")
	requireNotContains(t, body, "今日已填写")
}

func TestNewPreRendersExistingForms(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	if _, err := st.CreateForm("已存在的表单", []store.Field{
		{Key: "field_1", Label: "精力", Type: store.FieldRating},
		{Key: "field_2", Label: "备注", Type: store.FieldText},
	}); err != nil {
		t.Fatalf("CreateForm: %v", err)
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	server, err := New(st, logger)
	if err != nil {
		t.Fatalf("web.New: %v", err)
	}
	if got := server.Fragments(); got != 1 {
		t.Errorf("startup fragment cache = %d, want 1", got)
	}
	app := &testApp{
		t:      t,
		store:  st,
		server: server,
		now:    time.Date(2026, 12, 6, 18, 10, 5, 0, time.Local),
	}
	server.now = func() time.Time { return app.now }
	body := app.get("/todo/0").Body.String()
	requireContains(t, body, "已存在的表单", "精力", "备注", `name="field_1"`, `name="field_2"`)
	requireNotContains(t, body, "还没有进行中的表单")
}

func TestUserContentIsEscaped(t *testing.T) {
	app := newTestApp(t)
	app.addForm(`<script>alert(1)</script>`,
		store.Field{Key: "field_1", Label: `<img src=x onerror=alert(1)>`, Type: store.FieldText},
	)

	body := app.get("/todo/0").Body.String()
	requireNotContains(t, body, "<script>alert(1)</script>", "<img src=x onerror")
	requireContains(t, body, "&lt;script&gt;", "&lt;img")

	rec := app.post("/todo/0", url.Values{"field_1": {"<b>bold</b>"}})
	requireStatus(t, rec, http.StatusSeeOther)
	body = app.get("/todo/0?mode=edit").Body.String()
	requireContains(t, body, "&lt;b&gt;bold&lt;/b&gt;")
	requireNotContains(t, body, "<b>bold</b>")
}

func TestStaleFormIDAfterArchiveIsRejected(t *testing.T) {
	app := newTestApp(t)
	first := app.addForm("第一个")
	second := app.addForm("第二个")

	rec := app.post("/forms/"+first.ID+"/archive", nil)
	requireStatus(t, rec, http.StatusSeeOther)

	// The page for /todo/0 was rendered before the archive, so its hidden
	// _form_id still points at the archived form.
	rec = app.post("/todo/0", url.Values{"_form_id": {first.ID}, "field_1": {"5"}})
	requireStatus(t, rec, http.StatusConflict)
	if got := app.store.LastSubmittedDate(first.ID); got != "" {
		t.Errorf("archived form received a record (last date %q)", got)
	}
	if got := app.store.LastSubmittedDate(second.ID); got != "" {
		t.Errorf("current form received a record (last date %q)", got)
	}
}

func TestCrossSitePostRejected(t *testing.T) {
	app := newTestApp(t)
	form := app.addForm("同源检查")
	payload := url.Values{"field_1": {"5"}}.Encode()

	req := httptest.NewRequest(http.MethodPost, "/todo/0", strings.NewReader(payload))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", "http://evil.example")
	rec := httptest.NewRecorder()
	app.server.Handler().ServeHTTP(rec, req)
	requireStatus(t, rec, http.StatusForbidden)
	if got := app.store.LastSubmittedDate(form.ID); got != "" {
		t.Errorf("cross-site POST wrote a record (last date %q)", got)
	}

	// Sec-Fetch-Site alone is enough to reject a cross-site browser request.
	req = httptest.NewRequest(http.MethodPost, "/todo/0", strings.NewReader(payload))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	rec = httptest.NewRecorder()
	app.server.Handler().ServeHTTP(rec, req)
	requireStatus(t, rec, http.StatusForbidden)
	if got := app.store.LastSubmittedDate(form.ID); got != "" {
		t.Errorf("cross-site POST wrote a record (last date %q)", got)
	}

	req = httptest.NewRequest(http.MethodPost, "/todo/0", strings.NewReader(payload))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", "http://example.com") // matches httptest's Host
	rec = httptest.NewRecorder()
	app.server.Handler().ServeHTTP(rec, req)
	requireStatus(t, rec, http.StatusSeeOther)
	if got := app.store.LastSubmittedDate(form.ID); got != "2026-12-06" {
		t.Errorf("same-origin POST was not saved (last date %q)", got)
	}
}

func TestTooManyFieldsRejected(t *testing.T) {
	app := newTestApp(t)
	labels := make([]string, 51)
	types := make([]string, 51)
	for i := range labels {
		labels[i] = fmt.Sprintf("字段%d", i+1)
		types[i] = "text"
	}
	rec := app.post("/forms/new", url.Values{
		"title": {"字段过多"},
		"label": labels,
		"type":  types,
	})
	requireStatus(t, rec, http.StatusBadRequest)
	requireContains(t, rec.Body.String(), "字段数量不能超过 50")
	if got := len(app.store.AllForms()); got != 0 {
		t.Fatalf("forms = %d, want none", got)
	}
}

func TestPreviousSubmissionReference(t *testing.T) {
	app := newTestApp(t)
	form := app.addForm("参照测试",
		store.Field{Key: "field_1", Label: "精力", Type: store.FieldRating},
		store.Field{Key: "field_2", Label: "备注", Type: store.FieldText},
	)

	// First ever fill: explain that there is no reference yet.
	body := app.get("/todo/0").Body.String()
	requireContains(t, body, "还没有历史记录")
	requireNotContains(t, body, "上次填写")

	previousAt := time.Date(2026, 12, 5, 21, 5, 12, 0, time.Local)
	if err := app.store.AppendRecord(form.ID, map[string]string{
		"field_1": "6",
		"field_2": "前一天备注",
	}, previousAt); err != nil {
		t.Fatalf("AppendRecord: %v", err)
	}

	body = app.get("/todo/0").Body.String()
	requireContains(t, body,
		"上次填写",
		"2026-12-05 21:05",
		"前一天备注",
		"仅作参照",
		"不会自动填入",
		`name="field_1"`,
		`value="6" max="10"`,
	)
	// The reference is display-only: the actual controls stay empty.
	requireNotContains(t, body, "checked")
	if got := strings.Count(body, "前一天备注"); got != 1 {
		t.Errorf("previous text occurrences = %d, want only the reference panel", got)
	}

	// A later submission on the previous day replaces the older reference.
	laterAt := previousAt.Add(2 * time.Hour)
	if err := app.store.AppendRecord(form.ID, map[string]string{
		"field_1": "9",
		"field_2": "更晚备注",
	}, laterAt); err != nil {
		t.Fatalf("AppendRecord: %v", err)
	}
	body = app.get("/todo/0").Body.String()
	requireContains(t, body, "2026-12-05 23:05", "更晚备注", `value="9" max="10"`)
	requireNotContains(t, body, "前一天备注")

	// A normal-mode validation failure still shows the reference panel.
	rec := app.post("/todo/0", url.Values{"field_2": {"缺评分"}})
	requireStatus(t, rec, http.StatusBadRequest)
	requireContains(t, rec.Body.String(), "上次填写", "更晚备注")

	// Edit mode prefills today's latest values, so the duplicate reference
	// panel is intentionally suppressed.
	rec = app.post("/todo/0", url.Values{"field_1": {"8"}, "field_2": {"今天备注"}})
	requireStatus(t, rec, http.StatusSeeOther)
	body = app.get("/todo/0?mode=edit").Body.String()
	requireContains(t, body, "修改模式", "今天备注", `value="8" required checked`)
	requireNotContains(t, body, "上次填写", "更晚备注")
}

func TestPreviousReferenceUsesRealDateOrder(t *testing.T) {
	app := newTestApp(t)
	form := app.addForm("跨日参照")
	if err := app.store.AppendRecord(form.ID, map[string]string{"field_1": "8"},
		time.Date(2026, 12, 3, 8, 0, 0, 0, time.Local)); err != nil {
		t.Fatal(err)
	}
	if err := app.store.AppendRecord(form.ID, map[string]string{"field_1": "5"},
		time.Date(2026, 12, 5, 8, 0, 0, 0, time.Local)); err != nil {
		t.Fatal(err)
	}
	body := app.get("/todo/0").Body.String()
	requireContains(t, body, "2026-12-05 08:00", `value="5" max="10"`)
	requireNotContains(t, body, "2026-12-03")
}

func countRecordRows(t *testing.T, app *testApp, formID string) [][]string {
	t.Helper()
	path, ok := app.store.CSVPath(formID)
	if !ok {
		t.Fatalf("CSVPath(%q) not found", formID)
	}
	rows, err := readCSVHeader(path)
	if err != nil {
		t.Fatalf("read CSV: %v", err)
	}
	if len(rows) > 0 {
		return rows[1:]
	}
	return nil
}

func readCSVHeader(path string) ([][]string, error) {
	fh, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer fh.Close()
	return csv.NewReader(fh).ReadAll()
}
