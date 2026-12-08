package store

import (
	"archive/zip"
	"bytes"
	"encoding/csv"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func newTestStore(t *testing.T) *Store {
	t.Helper()
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	return st
}

func testFields() []Field {
	return []Field{
		{Key: "field_1", Label: "午休时长（分钟）", Type: FieldText},
		{Key: "field_2", Label: "下午整体精力", Type: FieldRating},
	}
}

func mustCreateForm(t *testing.T, st *Store, title string) Form {
	t.Helper()
	form, err := st.CreateForm(title, testFields())
	if err != nil {
		t.Fatalf("CreateForm(%q): %v", title, err)
	}
	return form
}

func readCSVRows(t *testing.T, path string) [][]string {
	t.Helper()
	fh, err := os.Open(path)
	if err != nil {
		t.Fatalf("open csv: %v", err)
	}
	defer fh.Close()
	rows, err := csv.NewReader(fh).ReadAll()
	if err != nil {
		t.Fatalf("read csv: %v", err)
	}
	return rows
}

func TestOpenCreatesLayout(t *testing.T) {
	dir := t.TempDir()
	st, err := Open(dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	for _, path := range []string{
		filepath.Join(dir, "forms.json"),
		filepath.Join(dir, "csv"),
	} {
		if _, err := os.Stat(path); err != nil {
			t.Errorf("expected %s to exist: %v", path, err)
		}
	}
	if got := len(st.AllForms()); got != 0 {
		t.Fatalf("AllForms = %d, want 0", got)
	}
	data, err := os.ReadFile(filepath.Join(dir, "forms.json"))
	if err != nil {
		t.Fatal(err)
	}
	var forms []Form
	if err := json.Unmarshal(data, &forms); err != nil {
		t.Fatalf("forms.json is not valid JSON: %v", err)
	}
}

func TestCreateFormInitialisesCSV(t *testing.T) {
	st := newTestStore(t)
	form := mustCreateForm(t, st, "午休与下午状态追踪")

	if form.ID == "" {
		t.Fatal("form ID is empty")
	}
	if !strings.HasPrefix(form.ID, "form_") {
		t.Errorf("form ID = %q, want form_ prefix for a non-ASCII title", form.ID)
	}
	if form.Status != StatusActive {
		t.Errorf("status = %q, want active", form.Status)
	}
	if form.Order != 0 {
		t.Errorf("order = %d, want 0", form.Order)
	}
	if form.CreatedAt.IsZero() {
		t.Error("created_at is zero")
	}

	path, ok := st.CSVPath(form.ID)
	if !ok {
		t.Fatal("CSVPath returned false for a new form")
	}
	rows := readCSVRows(t, path)
	if len(rows) != 1 {
		t.Fatalf("CSV rows = %d, want only the header", len(rows))
	}
	want := []string{"date", "timestamp", "field_1", "field_2"}
	if strings.Join(rows[0], ",") != strings.Join(want, ",") {
		t.Errorf("header = %v, want %v", rows[0], want)
	}
}

func TestCreateFormUniqueIDsAndOrder(t *testing.T) {
	st := newTestStore(t)
	first := mustCreateForm(t, st, "相同标题")
	second := mustCreateForm(t, st, "相同标题")
	third := mustCreateForm(t, st, "相同标题")

	if first.ID == second.ID || second.ID == third.ID || first.ID == third.ID {
		t.Fatalf("IDs are not unique: %q %q %q", first.ID, second.ID, third.ID)
	}
	if first.Order != 0 || second.Order != 1 || third.Order != 2 {
		t.Errorf("orders = %d,%d,%d, want 0,1,2", first.Order, second.Order, third.Order)
	}

	active := st.ActiveForms()
	if len(active) != 3 {
		t.Fatalf("active forms = %d, want 3", len(active))
	}
	for i, want := range []string{first.ID, second.ID, third.ID} {
		if active[i].ID != want {
			t.Errorf("active[%d].ID = %q, want %q", i, active[i].ID, want)
		}
	}
}

func TestAppendRecordAndReload(t *testing.T) {
	dir := t.TempDir()
	st, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	form := mustCreateForm(t, st, "午休与下午状态追踪")

	at := time.Date(2026, 12, 6, 18, 10, 5, 0, time.Local)
	values := map[string]string{
		"field_1": "30 分钟, 含午睡\n第二行",
		"field_2": "8",
	}
	if err := st.AppendRecord(form.ID, values, at); err != nil {
		t.Fatalf("AppendRecord: %v", err)
	}
	if got := st.LastSubmittedDate(form.ID); got != "2026-12-06" {
		t.Errorf("LastSubmittedDate = %q, want 2026-12-06", got)
	}
	if !st.SubmittedOn(form.ID, "2026-12-06") {
		t.Error("SubmittedOn returned false for today")
	}
	if st.SubmittedOn(form.ID, "2026-12-07") {
		t.Error("SubmittedOn returned true for a different day")
	}

	path, _ := st.CSVPath(form.ID)
	rows := readCSVRows(t, path)
	if len(rows) != 2 {
		t.Fatalf("CSV rows = %d, want header + 1 record", len(rows))
	}
	if rows[1][0] != "2026-12-06" || rows[1][1] != "2026-12-06 18:10:05" {
		t.Errorf("date/timestamp = %q/%q", rows[1][0], rows[1][1])
	}
	if rows[1][2] != "30 分钟, 含午睡\n第二行" {
		t.Errorf("quoted text round-trip failed: %q", rows[1][2])
	}
	if rows[1][3] != "8" {
		t.Errorf("rating = %q, want 8", rows[1][3])
	}

	// A second submission on the same day appends a new row.
	latest := map[string]string{"field_1": "45", "field_2": "7"}
	if err := st.AppendRecord(form.ID, latest, at.Add(2*time.Hour)); err != nil {
		t.Fatalf("second AppendRecord: %v", err)
	}
	rows = readCSVRows(t, path)
	if len(rows) != 3 {
		t.Fatalf("CSV rows = %d, want header + 2 records", len(rows))
	}
	got, found, err := st.LatestRecordOn(form.ID, "2026-12-06")
	if err != nil || !found {
		t.Fatalf("LatestRecordOn: found=%v err=%v", found, err)
	}
	if got["field_1"] != "45" || got["field_2"] != "7" {
		t.Errorf("latest values = %v, want the second submission", got)
	}

	// Reloading must rebuild the in-memory last-submitted map from disk.
	reopened, err := Open(dir)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	if got := reopened.LastSubmittedDate(form.ID); got != "2026-12-06" {
		t.Errorf("after reload LastSubmittedDate = %q, want 2026-12-06", got)
	}
	got, found, err = reopened.LatestRecordOn(form.ID, "2026-12-06")
	if err != nil || !found {
		t.Fatalf("after reload LatestRecordOn: found=%v err=%v", found, err)
	}
	if got["field_2"] != "7" {
		t.Errorf("after reload latest rating = %q, want 7", got["field_2"])
	}
}

func TestAppendRecordValidatesRating(t *testing.T) {
	st := newTestStore(t)
	form := mustCreateForm(t, st, "评分校验")
	at := time.Date(2026, 12, 6, 9, 0, 0, 0, time.Local)

	for _, bad := range []string{"11", "0", "-1", "8.5", "abc"} {
		err := st.AppendRecord(form.ID, map[string]string{"field_1": "", "field_2": bad}, at)
		var validation *ValidationError
		if !errors.As(err, &validation) {
			t.Errorf("AppendRecord(rating=%q) error = %v, want ValidationError", bad, err)
		}
	}
	var validation *ValidationError
	if err := st.AppendRecord(form.ID, map[string]string{"field_1": "", "field_2": ""}, at); !errors.As(err, &validation) {
		t.Errorf("AppendRecord(empty rating) error = %v, want ValidationError", err)
	}

	if got := st.LastSubmittedDate(form.ID); got != "" {
		t.Errorf("LastSubmittedDate = %q after rejected writes, want empty", got)
	}
	if err := st.AppendRecord(form.ID, map[string]string{"field_1": "", "field_2": "10"}, at); err != nil {
		t.Fatalf("AppendRecord with valid rating: %v", err)
	}
}

func TestArchiveTogglesActiveQueue(t *testing.T) {
	st := newTestStore(t)
	first := mustCreateForm(t, st, "第一个")
	second := mustCreateForm(t, st, "第二个")

	if _, err := st.SetArchived(first.ID, true); err != nil {
		t.Fatalf("archive: %v", err)
	}
	active := st.ActiveForms()
	if len(active) != 1 || active[0].ID != second.ID {
		t.Fatalf("active after archive = %v, want only second", active)
	}
	all := st.AllForms()
	if len(all) != 2 {
		t.Fatalf("AllForms = %d, want 2", len(all))
	}
	found := false
	for _, f := range all {
		if f.ID == first.ID {
			found = f.Archived()
		}
	}
	if !found {
		t.Error("archived form not marked archived in AllForms")
	}

	if _, err := st.SetArchived(first.ID, false); err != nil {
		t.Fatalf("unarchive: %v", err)
	}
	if got := len(st.ActiveForms()); got != 2 {
		t.Fatalf("active after unarchive = %d, want 2", got)
	}

	if _, err := st.SetArchived("missing", true); !errors.Is(err, ErrNotFound) {
		t.Errorf("SetArchived(missing) error = %v, want ErrNotFound", err)
	}
	if _, err := st.SetArchived("../escape", true); !errors.Is(err, ErrNotFound) {
		t.Errorf("SetArchived(traversal) error = %v, want ErrNotFound", err)
	}
}

func TestFirstUnfilled(t *testing.T) {
	st := newTestStore(t)
	first := mustCreateForm(t, st, "第一个")
	second := mustCreateForm(t, st, "第二个")
	today := "2026-12-06"
	at := time.Date(2026, 12, 6, 9, 0, 0, 0, time.Local)

	if got := st.FirstUnfilled(today); got != 0 {
		t.Errorf("FirstUnfilled = %d, want 0", got)
	}
	if err := st.AppendRecord(first.ID, map[string]string{"field_2": "5"}, at); err != nil {
		t.Fatal(err)
	}
	if got := st.FirstUnfilled(today); got != 1 {
		t.Errorf("FirstUnfilled = %d, want 1", got)
	}
	if err := st.AppendRecord(second.ID, map[string]string{"field_2": "6"}, at); err != nil {
		t.Fatal(err)
	}
	if got := st.FirstUnfilled(today); got != -1 {
		t.Errorf("FirstUnfilled = %d, want -1 when all filled", got)
	}
	if got := st.FirstUnfilled("2026-12-07"); got != 0 {
		t.Errorf("FirstUnfilled next day = %d, want 0", got)
	}
}

func TestWriteZip(t *testing.T) {
	st := newTestStore(t)
	first := mustCreateForm(t, st, "第一个")
	second := mustCreateForm(t, st, "第二个")
	at := time.Date(2026, 12, 6, 9, 0, 0, 0, time.Local)
	if err := st.AppendRecord(first.ID, map[string]string{"field_2": "5"}, at); err != nil {
		t.Fatal(err)
	}
	if err := st.AppendRecord(second.ID, map[string]string{"field_2": "6"}, at); err != nil {
		t.Fatal(err)
	}

	var buf bytes.Buffer
	if err := st.WriteZip(&buf); err != nil {
		t.Fatalf("WriteZip: %v", err)
	}
	zr, err := zip.NewReader(bytes.NewReader(buf.Bytes()), int64(buf.Len()))
	if err != nil {
		t.Fatalf("zip.NewReader: %v", err)
	}
	if len(zr.File) != 2 {
		t.Fatalf("zip entries = %d, want 2", len(zr.File))
	}
	names := map[string]bool{}
	for _, f := range zr.File {
		names[f.Name] = true
	}
	for _, id := range []string{first.ID, second.ID} {
		if !names[id+".csv"] {
			t.Errorf("zip missing %s.csv", id)
		}
	}
}

func TestConcurrentAppendKeepsRowsIntact(t *testing.T) {
	st := newTestStore(t)
	form := mustCreateForm(t, st, "并发写入")
	at := time.Date(2026, 12, 6, 9, 0, 0, 0, time.Local)

	const workers = 24
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			errs <- st.AppendRecord(form.ID, map[string]string{
				"field_1": "note-" + strconv.Itoa(i),
				"field_2": strconv.Itoa(i%10 + 1),
			}, at.Add(time.Duration(i)*time.Second))
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent AppendRecord: %v", err)
		}
	}

	path, _ := st.CSVPath(form.ID)
	rows := readCSVRows(t, path)
	if len(rows) != workers+1 {
		t.Fatalf("CSV rows = %d, want header + %d", len(rows), workers)
	}
	seen := make(map[string]bool, workers)
	for i, row := range rows[1:] {
		if len(row) != 4 {
			t.Fatalf("row %d has %d columns, want 4: %v", i+1, len(row), row)
		}
		seen[row[2]] = true
	}
	if len(seen) != workers {
		t.Errorf("unique notes = %d, want %d (rows interleaved?)", len(seen), workers)
	}
}

func TestLatestRecord(t *testing.T) {
	st := newTestStore(t)
	form := mustCreateForm(t, st, "最近一条")
	firstAt := time.Date(2026, 12, 5, 21, 5, 12, 0, time.Local)
	if err := st.AppendRecord(form.ID, map[string]string{"field_1": "第一次", "field_2": "6"}, firstAt); err != nil {
		t.Fatal(err)
	}
	record, found, err := st.LatestRecord(form.ID)
	if err != nil || !found {
		t.Fatalf("LatestRecord: found=%v err=%v", found, err)
	}
	if record.Date != "2026-12-05" || record.Timestamp != "2026-12-05 21:05:12" {
		t.Errorf("record = %+v, want the first submission", record)
	}
	if record.Values["field_1"] != "第一次" || record.Values["field_2"] != "6" {
		t.Errorf("values = %v", record.Values)
	}

	secondAt := time.Date(2026, 12, 6, 8, 30, 0, 0, time.Local)
	if err := st.AppendRecord(form.ID, map[string]string{"field_1": "第二次", "field_2": "8"}, secondAt); err != nil {
		t.Fatal(err)
	}
	record, found, err = st.LatestRecord(form.ID)
	if err != nil || !found {
		t.Fatalf("LatestRecord: found=%v err=%v", found, err)
	}
	if record.Date != "2026-12-06" || record.Values["field_1"] != "第二次" {
		t.Errorf("record = %+v, want the newer submission", record)
	}

	// Two rows with the same timestamp: the later row wins, matching the
	// append-only "latest line" convention.
	if err := st.AppendRecord(form.ID, map[string]string{"field_1": "并列", "field_2": "9"}, secondAt); err != nil {
		t.Fatal(err)
	}
	record, _, err = st.LatestRecord(form.ID)
	if err != nil {
		t.Fatal(err)
	}
	if record.Values["field_1"] != "并列" {
		t.Errorf("same-timestamp latest = %q, want the later row", record.Values["field_1"])
	}

	other := mustCreateForm(t, st, "没有记录")
	if _, found, err := st.LatestRecord(other.ID); err != nil || found {
		t.Errorf("LatestRecord(empty) found=%v err=%v, want false/nil", found, err)
	}
	if _, found, err := st.LatestRecord("missing"); !errors.Is(err, ErrNotFound) || found {
		t.Errorf("LatestRecord(missing) found=%v err=%v, want ErrNotFound", found, err)
	}
}

func TestArchivePersistsAcrossReload(t *testing.T) {
	dir := t.TempDir()
	st, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	form := mustCreateForm(t, st, "归档持久化")
	if _, err := st.SetArchived(form.ID, true); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got := len(reopened.ActiveForms()); got != 0 {
		t.Fatalf("active after reload = %d, want 0", got)
	}
	loaded, ok := reopened.Form(form.ID)
	if !ok || !loaded.Archived() {
		t.Fatalf("reloaded form = %+v, ok=%v, want archived", loaded, ok)
	}
}

func TestOpenRejectsMalformedMetadata(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "csv"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "forms.json"), []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(dir); err == nil {
		t.Fatal("Open accepted malformed forms.json")
	}
}

func TestOpenRejectsUnsafeFormID(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "csv"), 0o755); err != nil {
		t.Fatal(err)
	}
	bad := `[{"id":"../escape","title":"x","status":"active","fields":[{"key":"field_1","label":"A","type":"text"}]}]`
	if err := os.WriteFile(filepath.Join(dir, "forms.json"), []byte(bad), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(dir); err == nil {
		t.Fatal("Open accepted an unsafe form id")
	}
}

func TestCSVPathRejectsUnknownAndTraversal(t *testing.T) {
	st := newTestStore(t)
	form := mustCreateForm(t, st, "正常表单")

	if _, ok := st.CSVPath(form.ID); !ok {
		t.Error("CSVPath rejected a valid form")
	}
	for _, bad := range []string{"", "../forms", "forms.json", "a/b", "a.csv", "unknown"} {
		if _, ok := st.CSVPath(bad); ok {
			t.Errorf("CSVPath(%q) accepted an invalid id", bad)
		}
	}
}

func TestSlugIDGeneration(t *testing.T) {
	st := newTestStore(t)
	form, err := st.CreateForm("Nap Study 2026", testFields())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(form.ID, "nap_study_2026_") {
		t.Errorf("ID = %q, want nap_study_2026_<date>", form.ID)
	}
	if !idPattern.MatchString(form.ID) {
		t.Errorf("ID = %q does not match the id pattern", form.ID)
	}
}

func TestCreateFormValidation(t *testing.T) {
	st := newTestStore(t)
	if _, err := st.CreateForm("   ", testFields()); err == nil {
		t.Error("CreateForm accepted a blank title")
	}
	if _, err := st.CreateForm("标题", nil); err == nil {
		t.Error("CreateForm accepted zero fields")
	}
	badType := []Field{{Key: "field_1", Label: "字段", Type: "slider"}}
	if _, err := st.CreateForm("标题", badType); err == nil {
		t.Error("CreateForm accepted an invalid field type")
	}
	dupKeys := []Field{
		{Key: "field_1", Label: "A", Type: FieldText},
		{Key: "field_1", Label: "B", Type: FieldText},
	}
	if _, err := st.CreateForm("标题", dupKeys); err == nil {
		t.Error("CreateForm accepted duplicate keys")
	}
	if _, err := st.CreateForm("标题", []Field{{Key: "timestamp", Label: "A", Type: FieldText}}); err == nil {
		t.Error("CreateForm accepted a reserved key")
	}
	if _, err := st.CreateForm("标题", []Field{{Key: "mode", Label: "A", Type: FieldText}}); err == nil {
		t.Error("CreateForm accepted the reserved mode key")
	}
	if _, err := st.CreateForm("标题", []Field{{Key: "form_id", Label: "A", Type: FieldText}}); err == nil {
		t.Error("CreateForm accepted the reserved form_id key")
	}
}
