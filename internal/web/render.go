package web

import (
	"bytes"
	"html/template"
	"net/http"

	"daily-record/internal/store"
)

// basePage carries fields shared by every page.
type basePage struct {
	PageTitle string
	Nav       string
}

// todoPage is the regular fill-in page.
type todoPage struct {
	basePage
	Form         storeForm
	FormBody     template.HTML
	Action       string
	Today        string
	Index        int
	Total        int
	HasNext      bool
	IsEditMode   bool
	Error        string
	ShowPrevious bool
	Previous     *previousPage
}

// previousPage is the read-only "last submission" reference shown above a
// fresh form. It deliberately does not feed values into the form controls.
type previousPage struct {
	Date  string
	Time  string
	Items []previousItem
}

type previousItem struct {
	Label    string
	IsRating bool
	Rating   int
	Text     string
}

// storeForm aliases the store form so templates keep a short field path.
type storeForm = store.Form

type filledPage struct {
	basePage
	Form    storeForm
	Today   string
	Index   int
	Total   int
	NextURL string
	EditURL string
}

type doneEntry struct {
	Title   string
	EditURL string
}

type donePage struct {
	basePage
	Today        string
	NoActive     bool
	AllSubmitted bool
	Total        int
	Submitted    int
	Remaining    int
	Entries      []doneEntry
}

type formRow struct {
	Form           storeForm
	Index          int
	Active         bool
	SubmittedToday bool
}

type formsPage struct {
	basePage
	ActiveRows   []formRow
	ArchivedRows []formRow
	Total        int
	Today        string
}

type newFormRow struct {
	Label string
	Type  string
}

type newFormPage struct {
	basePage
	Title string
	Rows  []newFormRow
	Error string
}

type emptyPage struct {
	basePage
	Today string
}

type errorPage struct {
	basePage
	Status  int
	Heading string
	Message string
}

func (s *Server) render(w http.ResponseWriter, templateName string, status int, data any) {
	t, ok := s.templates[templateName]
	if !ok {
		s.logger.Error("unknown template", "template", templateName)
		http.Error(w, "服务器内部错误", http.StatusInternalServerError)
		return
	}
	var buf bytes.Buffer
	if err := t.ExecuteTemplate(&buf, "layout", data); err != nil {
		s.logger.Error("render template", "template", templateName, "err", err)
		http.Error(w, "服务器内部错误", http.StatusInternalServerError)
		return
	}
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	if _, err := buf.WriteTo(w); err != nil {
		s.logger.Warn("write html response", "template", templateName, "err", err)
	}
}

func (s *Server) renderError(w http.ResponseWriter, status int, heading, message string) {
	s.render(w, "error", status, errorPage{
		basePage: basePage{PageTitle: heading},
		Status:   status,
		Heading:  heading,
		Message:  message,
	})
}
