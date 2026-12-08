// Package store owns the on-disk data directory: form metadata in
// data/forms.json and append-only record files in data/csv/<id>.csv.
package store

import (
	"archive/zip"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// FieldType enumerates the supported input widgets.
type FieldType string

const (
	// FieldRating is a 1-10 radio group.
	FieldRating FieldType = "rating"
	// FieldText is a free-form text field.
	FieldText FieldType = "text"
)

// Valid reports whether t is a supported field type.
func (t FieldType) Valid() bool { return t == FieldRating || t == FieldText }

// Field describes one column of a form.
type Field struct {
	Key   string    `json:"key"`
	Label string    `json:"label"`
	Type  FieldType `json:"type"`
}

// Form statuses.
const (
	StatusActive   = "active"
	StatusArchived = "archived"
)

// Form is the metadata for one tracking form.
type Form struct {
	ID        string    `json:"id"`
	Title     string    `json:"title"`
	Status    string    `json:"status"`
	Order     int       `json:"order"`
	CreatedAt time.Time `json:"created_at"`
	Fields    []Field   `json:"fields"`
}

// Record is one parsed CSV data row.
type Record struct {
	Date      string
	Timestamp string
	Values    map[string]string
}

// Archived reports whether the form is archived.
func (f Form) Archived() bool { return f.Status == StatusArchived }

// ErrNotFound is returned when a form id does not exist.
var ErrNotFound = errors.New("form not found")

// ValidationError describes a rejected value.
type ValidationError struct {
	Field   string
	Message string
}

func (e *ValidationError) Error() string { return e.Message }

const (
	dateLayout      = "2006-01-02"
	timestampLayout = "2006-01-02 15:04:05"
)

var (
	idPattern       = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$`)
	fieldKeyPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$`)
)

// Store is the concurrency-safe data access layer.
type Store struct {
	dir string

	mu   sync.RWMutex // guards forms and last
	ioMu sync.Mutex   // serialises all disk writes

	forms []Form
	last  map[string]string // form id -> most recent submitted date (YYYY-MM-DD)
}

// Open loads (or initialises) a data directory. The directory is created
// with owner-only permissions when missing; an empty forms.json is written on
// first run.
func Open(dir string) (*Store, error) {
	if strings.TrimSpace(dir) == "" {
		return nil, errors.New("data directory must not be empty")
	}
	if err := os.MkdirAll(filepath.Join(dir, "csv"), 0o700); err != nil {
		return nil, fmt.Errorf("创建数据目录失败: %w", err)
	}
	s := &Store{dir: dir, forms: []Form{}, last: make(map[string]string)}
	if err := s.load(); err != nil {
		return nil, err
	}
	return s, nil
}

// Dir returns the data directory.
func (s *Store) Dir() string { return s.dir }

func (s *Store) load() error {
	path := filepath.Join(s.dir, "forms.json")
	data, err := os.ReadFile(path)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("读取元数据失败: %w", err)
		}
		if err := s.saveLocked(); err != nil {
			return err
		}
		return nil
	}
	if len(strings.TrimSpace(string(data))) == 0 {
		s.forms = []Form{}
		return nil
	}
	if err := json.Unmarshal(data, &s.forms); err != nil {
		return fmt.Errorf("解析 %s 失败: %w", path, err)
	}
	seen := make(map[string]bool, len(s.forms))
	for i := range s.forms {
		f := &s.forms[i]
		if !idPattern.MatchString(f.ID) {
			return fmt.Errorf("forms.json: 非法表单 id %q", f.ID)
		}
		if seen[f.ID] {
			return fmt.Errorf("forms.json: 表单 id %q 重复", f.ID)
		}
		seen[f.ID] = true
		f.Title = strings.TrimSpace(f.Title)
		if f.Title == "" {
			f.Title = f.ID
		}
		if f.Status != StatusActive && f.Status != StatusArchived {
			f.Status = StatusActive
		}
		if len(f.Fields) == 0 {
			return fmt.Errorf("forms.json: 表单 %q 没有字段", f.ID)
		}
		keys := make(map[string]bool, len(f.Fields))
		for j := range f.Fields {
			fl := &f.Fields[j]
			fl.Label = strings.TrimSpace(fl.Label)
			if fl.Label == "" {
				return fmt.Errorf("forms.json: 表单 %q 存在空字段名", f.ID)
			}
			if !fieldKeyPattern.MatchString(fl.Key) || reservedKey(fl.Key) {
				return fmt.Errorf("forms.json: 表单 %q 的字段 key %q 无效", f.ID, fl.Key)
			}
			if keys[fl.Key] {
				return fmt.Errorf("forms.json: 表单 %q 的字段 key %q 重复", f.ID, fl.Key)
			}
			if !fl.Type.Valid() {
				return fmt.Errorf("forms.json: 表单 %q 的字段 %q 类型无效", f.ID, fl.Label)
			}
			keys[fl.Key] = true
		}
	}
	for _, f := range s.forms {
		if err := s.ensureCSV(f); err != nil {
			return err
		}
		s.last[f.ID] = s.readLastDate(f.ID)
	}
	return nil
}

func (s *Store) saveLocked() error {
	data, err := json.MarshalIndent(s.forms, "", "  ")
	if err != nil {
		return fmt.Errorf("序列化元数据失败: %w", err)
	}
	data = append(data, '\n')
	tmp := filepath.Join(s.dir, "forms.json.tmp")
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return fmt.Errorf("写入元数据失败: %w", err)
	}
	if err := os.Rename(tmp, filepath.Join(s.dir, "forms.json")); err != nil {
		return fmt.Errorf("保存元数据失败: %w", err)
	}
	return nil
}

func (s *Store) csvPath(id string) string {
	return filepath.Join(s.dir, "csv", id+".csv")
}

func (s *Store) header(f Form) []string {
	h := make([]string, 0, len(f.Fields)+2)
	h = append(h, "date", "timestamp")
	for _, fl := range f.Fields {
		h = append(h, fl.Key)
	}
	return h
}

func reservedKey(key string) bool {
	switch key {
	case "date", "timestamp", "form_id", "mode":
		return true
	default:
		return false
	}
}

// ensureCSV writes the header when the file is missing or empty. Existing
// data is never truncated.
func (s *Store) ensureCSV(f Form) error {
	path := s.csvPath(f.ID)
	info, err := os.Stat(path)
	if err == nil && info.Size() > 0 {
		return nil
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("检查 CSV 文件失败: %w", err)
	}
	tmp := path + ".tmp"
	fh, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("创建 CSV 文件失败: %w", err)
	}
	w := csv.NewWriter(fh)
	if err := w.Write(s.header(f)); err != nil {
		fh.Close()
		return fmt.Errorf("写入 CSV 表头失败: %w", err)
	}
	w.Flush()
	if err := w.Error(); err != nil {
		fh.Close()
		return fmt.Errorf("写入 CSV 表头失败: %w", err)
	}
	if err := fh.Close(); err != nil {
		return fmt.Errorf("关闭 CSV 文件失败: %w", err)
	}
	if err := os.Rename(tmp, path); err != nil {
		return fmt.Errorf("保存 CSV 表头失败: %w", err)
	}
	return nil
}

func (s *Store) readLastDate(id string) string {
	rows, err := readCSV(s.csvPath(id))
	if err != nil {
		return ""
	}
	for i := len(rows) - 1; i >= 0; i-- {
		if len(rows[i]) == 0 {
			continue
		}
		d := strings.TrimSpace(rows[i][0])
		if _, err := time.Parse(dateLayout, d); err == nil {
			return d
		}
	}
	return ""
}

// AllForms returns every form (active and archived), sorted by queue order.
func (s *Store) AllForms() []Form {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := cloneForms(s.forms)
	sortForms(out)
	return out
}

// ActiveForms returns the active forms in queue order. The returned index is
// the {index} used by /todo/{index}.
func (s *Store) ActiveForms() []Form {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.activeLocked()
}

// Form returns a single form by id.
func (s *Store) Form(id string) (Form, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if i := s.indexLocked(id); i >= 0 {
		return cloneForm(s.forms[i]), true
	}
	return Form{}, false
}

// CreateForm validates and persists a new form, initialising its CSV file.
// Field keys must be unique and are not generated here.
func (s *Store) CreateForm(title string, fields []Field) (Form, error) {
	title = strings.TrimSpace(title)
	if title == "" {
		return Form{}, &ValidationError{Field: "title", Message: "表单标题不能为空"}
	}
	if utf8.RuneCountInString(title) > 100 {
		return Form{}, &ValidationError{Field: "title", Message: "表单标题不能超过 100 个字符"}
	}
	if err := validateFields(fields); err != nil {
		return Form{}, err
	}
	fields = cloneFields(fields)
	for i := range fields {
		fields[i].Label = strings.TrimSpace(fields[i].Label)
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	s.ioMu.Lock()
	defer s.ioMu.Unlock()

	f := Form{
		ID:        s.uniqueIDLocked(title),
		Title:     title,
		Status:    StatusActive,
		Order:     s.nextOrderLocked(),
		CreatedAt: time.Now().Truncate(time.Second),
		Fields:    fields,
	}
	if err := s.ensureCSV(f); err != nil {
		return Form{}, err
	}
	s.forms = append(s.forms, f)
	if err := s.saveLocked(); err != nil {
		s.forms = s.forms[:len(s.forms)-1]
		_ = os.Remove(s.csvPath(f.ID))
		return Form{}, err
	}
	s.last[f.ID] = ""
	return cloneForm(f), nil
}

// SetArchived flips a form between active and archived without touching its
// CSV data or its cached HTML fragment.
func (s *Store) SetArchived(id string, archived bool) (Form, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	i := s.indexLocked(id)
	if i < 0 {
		return Form{}, ErrNotFound
	}
	if archived == s.forms[i].Archived() {
		return cloneForm(s.forms[i]), nil
	}

	s.ioMu.Lock()
	defer s.ioMu.Unlock()

	previous := s.forms[i].Status
	if archived {
		s.forms[i].Status = StatusArchived
	} else {
		s.forms[i].Status = StatusActive
	}
	if err := s.saveLocked(); err != nil {
		s.forms[i].Status = previous
		return Form{}, err
	}
	return cloneForm(s.forms[i]), nil
}

// ToggleArchived atomically flips a form between active and archived.
func (s *Store) ToggleArchived(id string) (Form, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	i := s.indexLocked(id)
	if i < 0 {
		return Form{}, ErrNotFound
	}

	s.ioMu.Lock()
	defer s.ioMu.Unlock()

	previous := s.forms[i].Status
	if s.forms[i].Archived() {
		s.forms[i].Status = StatusActive
	} else {
		s.forms[i].Status = StatusArchived
	}
	if err := s.saveLocked(); err != nil {
		s.forms[i].Status = previous
		return Form{}, err
	}
	return cloneForm(s.forms[i]), nil
}

// AppendRecord appends one record row. It never rewrites existing rows.
// Rating values are required and must be 1-10; text values are trimmed.
func (s *Store) AppendRecord(id string, values map[string]string, at time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	i := s.indexLocked(id)
	if i < 0 {
		return ErrNotFound
	}
	f := s.forms[i]

	row := make([]string, 0, len(f.Fields)+2)
	row = append(row, at.Format(dateLayout), at.Format(timestampLayout))
	for _, fl := range f.Fields {
		value := strings.TrimSpace(values[fl.Key])
		if fl.Type == FieldRating {
			if value == "" {
				return &ValidationError{
					Field:   fl.Label,
					Message: fmt.Sprintf("「%s」请选择一个 1-10 的评分", fl.Label),
				}
			}
			n, err := strconv.Atoi(value)
			if err != nil || n < 1 || n > 10 {
				return &ValidationError{
					Field:   fl.Label,
					Message: fmt.Sprintf("「%s」的评分必须是 1-10 的整数", fl.Label),
				}
			}
			value = strconv.Itoa(n)
		}
		row = append(row, value)
	}

	s.ioMu.Lock()
	defer s.ioMu.Unlock()

	if err := s.ensureCSV(f); err != nil {
		return err
	}
	if err := appendCSVRow(s.csvPath(f.ID), s.header(f), row); err != nil {
		return err
	}
	s.last[f.ID] = row[0]
	return nil
}

// LastSubmittedDate returns the latest submitted date (YYYY-MM-DD) known in
// memory, or "" when the form has no records.
func (s *Store) LastSubmittedDate(id string) string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.last[id]
}

// SubmittedOn reports whether the form has a record for date.
func (s *Store) SubmittedOn(id, date string) bool {
	if date == "" {
		return false
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.last[id] == date
}

// FirstUnfilled returns the queue index of the first active form without a
// record for today, or -1 when everything is filled (or nothing is active).
func (s *Store) FirstUnfilled(today string) int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for i, f := range s.activeLocked() {
		if s.last[f.ID] != today {
			return i
		}
	}
	return -1
}

// LatestRecord returns the most recent parsed record for a form, regardless
// of its date. It is used to show the previous submission as a read-only
// reference on the next fill-in page.
func (s *Store) LatestRecord(id string) (Record, bool, error) {
	f, rows, err := s.readRecords(id)
	if err != nil {
		return Record{}, false, err
	}
	record, found := latestRecordFromRows(f, rows)
	return record, found, nil
}

// LatestRecordOn returns the values of the most recent record for date,
// keyed by field key. The boolean is false when no row exists for that date.
// The CSV read is serialised with appends so a partially written row is never
// observed.
func (s *Store) LatestRecordOn(id, date string) (map[string]string, bool, error) {
	f, rows, err := s.readRecords(id)
	if err != nil {
		return nil, false, err
	}
	var latest Record
	found := false
	for rowIndex := 1; rowIndex < len(rows); rowIndex++ {
		record, ok := recordFromRow(f, rows[rowIndex])
		if !ok || record.Date != date {
			continue
		}
		if !found || record.Timestamp >= latest.Timestamp {
			latest = record
			found = true
		}
	}
	if !found {
		return nil, false, nil
	}
	return latest.Values, true, nil
}

// readRecords returns a form snapshot and its parsed CSV under the write lock
// so appends cannot expose a partial row.
func (s *Store) readRecords(id string) (Form, [][]string, error) {
	s.mu.RLock()
	i := s.indexLocked(id)
	if i < 0 {
		s.mu.RUnlock()
		return Form{}, nil, ErrNotFound
	}
	f := cloneForm(s.forms[i])
	s.mu.RUnlock()

	s.ioMu.Lock()
	rows, err := readCSV(s.csvPath(f.ID))
	s.ioMu.Unlock()
	if err != nil {
		return Form{}, nil, err
	}
	return f, rows, nil
}

// recordFromRow maps a CSV row to field keys. Rows without a valid date are
// ignored, which also skips a header row.
func recordFromRow(f Form, row []string) (Record, bool) {
	if len(row) == 0 {
		return Record{}, false
	}
	date := strings.TrimSpace(row[0])
	parsed, err := time.Parse(dateLayout, date)
	if err != nil {
		return Record{}, false
	}
	record := Record{Date: parsed.Format(dateLayout), Values: make(map[string]string, len(f.Fields))}
	if len(row) > 1 {
		record.Timestamp = strings.TrimSpace(row[1])
	}
	for j, fl := range f.Fields {
		if col := j + 2; col < len(row) {
			record.Values[fl.Key] = row[col]
		}
	}
	return record, true
}

// latestRecordFromRows returns the row with the greatest date and timestamp.
func latestRecordFromRows(f Form, rows [][]string) (Record, bool) {
	var latest Record
	found := false
	for i := 1; i < len(rows); i++ {
		record, ok := recordFromRow(f, rows[i])
		if !ok {
			continue
		}
		if !found || record.Date > latest.Date ||
			(record.Date == latest.Date && record.Timestamp >= latest.Timestamp) {
			latest = record
			found = true
		}
	}
	return latest, found
}

// CSVPath validates id and returns the path of its CSV file.
func (s *Store) CSVPath(id string) (string, bool) {
	if !idPattern.MatchString(id) {
		return "", false
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.indexLocked(id) < 0 {
		return "", false
	}
	return s.csvPath(id), true
}

// SnapshotCSV returns a consistent point-in-time copy of a form CSV. The read
// shares the write lock with AppendRecord, so a partially written row can
// never be exported.
func (s *Store) SnapshotCSV(id string) ([]byte, error) {
	if _, ok := s.CSVPath(id); !ok {
		return nil, ErrNotFound
	}
	s.ioMu.Lock()
	defer s.ioMu.Unlock()
	data, err := os.ReadFile(s.csvPath(id))
	if err != nil {
		return nil, err
	}
	return data, nil
}

// WriteZip streams every CSV file in data/csv as a ZIP archive. It scans the
// directory so archived forms and manually added CSV files are both included.
// Each file is read under the write lock so an in-flight append cannot produce
// a truncated entry.
func (s *Store) WriteZip(w io.Writer) error {
	dir := filepath.Join(s.dir, "csv")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return fmt.Errorf("读取 CSV 目录失败: %w", err)
	}
	zw := zip.NewWriter(w)
	for _, entry := range entries {
		if entry.IsDir() || !entry.Type().IsRegular() || !strings.HasSuffix(entry.Name(), ".csv") {
			continue
		}
		s.ioMu.Lock()
		data, readErr := os.ReadFile(filepath.Join(dir, entry.Name()))
		s.ioMu.Unlock()
		if errors.Is(readErr, os.ErrNotExist) {
			continue
		}
		if readErr != nil {
			_ = zw.Close()
			return readErr
		}
		dst, err := zw.Create(entry.Name())
		if err != nil {
			_ = zw.Close()
			return err
		}
		if _, err := dst.Write(data); err != nil {
			_ = zw.Close()
			return err
		}
	}
	return zw.Close()
}

func (s *Store) activeLocked() []Form {
	out := make([]Form, 0, len(s.forms))
	for _, f := range s.forms {
		if f.Status == StatusActive {
			out = append(out, cloneForm(f))
		}
	}
	sortForms(out)
	return out
}

func (s *Store) indexLocked(id string) int {
	for i := range s.forms {
		if s.forms[i].ID == id {
			return i
		}
	}
	return -1
}

func (s *Store) nextOrderLocked() int {
	if len(s.forms) == 0 {
		return 0
	}
	highest := s.forms[0].Order
	for _, f := range s.forms[1:] {
		if f.Order > highest {
			highest = f.Order
		}
	}
	return highest + 1
}

func (s *Store) uniqueIDLocked(title string) string {
	base := slugify(title)
	if base == "" {
		base = "form"
	}
	base += "_" + time.Now().Format("20060102")
	id := base
	for n := 2; n <= 999; n++ {
		if !s.idTakenLocked(id) {
			return id
		}
		id = base + "_" + strconv.Itoa(n)
	}
	// Practically unreachable: fall back to a short base-36 suffix while
	// keeping the id within the 64-character pattern limit.
	suffix := strconv.FormatInt(time.Now().UnixNano(), 36)
	if max := 64 - len(suffix) - 1; len(base) > max {
		base = base[:max]
	}
	return base + "_" + suffix
}

func (s *Store) idTakenLocked(id string) bool {
	if s.indexLocked(id) >= 0 {
		return true
	}
	if _, err := os.Stat(s.csvPath(id)); err == nil {
		return true
	}
	return false
}

func validateFields(fields []Field) error {
	if len(fields) == 0 {
		return &ValidationError{Field: "fields", Message: "至少需要一个字段"}
	}
	if len(fields) > 50 {
		return &ValidationError{Field: "fields", Message: "字段数量不能超过 50 个"}
	}
	seen := make(map[string]bool, len(fields))
	for _, fl := range fields {
		label := strings.TrimSpace(fl.Label)
		if label == "" {
			return &ValidationError{Field: "label", Message: "字段名称不能为空"}
		}
		if utf8.RuneCountInString(label) > 60 {
			return &ValidationError{Field: fl.Key, Message: fmt.Sprintf("字段「%s」的名称不能超过 60 个字符", label)}
		}
		if !fieldKeyPattern.MatchString(fl.Key) || reservedKey(fl.Key) {
			return &ValidationError{Field: fl.Key, Message: fmt.Sprintf("字段 key %q 无效", fl.Key)}
		}
		if !fl.Type.Valid() {
			return &ValidationError{Field: fl.Key, Message: fmt.Sprintf("字段「%s」的类型无效", label)}
		}
		if seen[fl.Key] {
			return &ValidationError{Field: fl.Key, Message: fmt.Sprintf("字段 key %q 重复", fl.Key)}
		}
		seen[fl.Key] = true
	}
	return nil
}

func sortForms(forms []Form) {
	sort.SliceStable(forms, func(i, j int) bool {
		if forms[i].Order != forms[j].Order {
			return forms[i].Order < forms[j].Order
		}
		if !forms[i].CreatedAt.Equal(forms[j].CreatedAt) {
			return forms[i].CreatedAt.Before(forms[j].CreatedAt)
		}
		return forms[i].ID < forms[j].ID
	})
}

func cloneForms(forms []Form) []Form {
	out := make([]Form, len(forms))
	for i, f := range forms {
		out[i] = cloneForm(f)
	}
	return out
}

func cloneForm(f Form) Form {
	f.Fields = cloneFields(f.Fields)
	return f
}

func cloneFields(fields []Field) []Field {
	if fields == nil {
		return nil
	}
	return append([]Field(nil), fields...)
}

func appendCSVRow(path string, header, row []string) error {
	fh, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return fmt.Errorf("打开 CSV 文件失败: %w", err)
	}
	defer fh.Close()

	info, err := fh.Stat()
	if err != nil {
		return fmt.Errorf("读取 CSV 状态失败: %w", err)
	}
	w := csv.NewWriter(fh)
	if info.Size() == 0 {
		if err := w.Write(header); err != nil {
			return fmt.Errorf("写入 CSV 表头失败: %w", err)
		}
	}
	if err := w.Write(row); err != nil {
		return fmt.Errorf("写入 CSV 记录失败: %w", err)
	}
	w.Flush()
	if err := w.Error(); err != nil {
		return fmt.Errorf("写入 CSV 记录失败: %w", err)
	}
	if err := fh.Sync(); err != nil {
		return fmt.Errorf("同步 CSV 文件失败: %w", err)
	}
	return nil
}

func readCSV(path string) ([][]string, error) {
	fh, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("打开 CSV 文件失败: %w", err)
	}
	defer fh.Close()
	r := csv.NewReader(fh)
	r.FieldsPerRecord = -1
	r.LazyQuotes = true
	rows, err := r.ReadAll()
	if err != nil {
		return nil, fmt.Errorf("读取 CSV 文件失败: %w", err)
	}
	return rows, nil
}

// slugify produces a readable ASCII id base. Non-ASCII titles (for example
// Chinese) fall back to "form" via the caller.
func slugify(title string) string {
	var b strings.Builder
	lastSeparator := false
	for _, r := range strings.ToLower(title) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
			lastSeparator = false
		case r == ' ' || r == '-' || r == '_' || r == '.':
			if b.Len() > 0 && !lastSeparator {
				b.WriteByte('_')
				lastSeparator = true
			}
		}
	}
	out := strings.Trim(b.String(), "_")
	if len(out) > 48 {
		out = strings.Trim(out[:48], "_")
	}
	return out
}
