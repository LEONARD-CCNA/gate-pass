// Package web is the site: pages for the organiser, a page for each ticket, and the
// page door staff scan with.
package web

import (
	"embed"
	"encoding/csv"
	"errors"
	"fmt"
	"html/template"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	qrcode "github.com/skip2/go-qrcode"

	"github.com/LEONARD-CCNA/gate-pass/internal/store"
	"github.com/LEONARD-CCNA/gate-pass/internal/token"
)

//go:embed pages
var files embed.FS

// Site is everything the pages need.
type Site struct {
	Store    *store.Store
	Signer   *token.Signer
	Password string         // the organiser's
	Zone     *time.Location // for showing and reading times
	Log      *slog.Logger

	pages map[string]*template.Template
	tries *throttle
}

// Handler builds the site.
func (s *Site) Handler() (http.Handler, error) {
	s.tries = newThrottle(s.Store.Now)
	funcs := template.FuncMap{
		"day":    func(t time.Time) string { return t.In(s.Zone).Format("Monday 2 January 2006, 15:04") },
		"clock":  func(t time.Time) string { return t.In(s.Zone).Format("15:04") },
		"code":   s.Signer.Code,
		"spaced": func(id string) string { return token.Spaced(s.Signer.Code(id)) },
		"pct": func(a, b int) int {
			if b == 0 {
				return 0
			}
			return a * 100 / b
		},
	}
	s.pages = map[string]*template.Template{}
	for _, n := range []string{"login", "events", "event", "ticket", "door", "report", "problem"} {
		t, err := template.New("layout.html").Funcs(funcs).ParseFS(files, "pages/layout.html", "pages/"+n+".html")
		if err != nil {
			return nil, err
		}
		s.pages[n] = t
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { fmt.Fprintln(w, "ok") })
	mux.HandleFunc("GET /style.css", s.file("style.css", "text/css; charset=utf-8"))
	mux.HandleFunc("GET /door.js", s.file("door.js", "text/javascript; charset=utf-8"))
	mux.HandleFunc("GET /login", s.loginPage)
	mux.HandleFunc("POST /login", s.login)
	mux.HandleFunc("POST /logout", s.logout)

	// Anyone holding a ticket's code can see that ticket.
	mux.HandleFunc("GET /t/{code}", s.ticketPage)
	mux.HandleFunc("GET /t/{code}/qr.png", s.qr)

	mux.HandleFunc("GET /{$}", s.organiser(s.events))
	mux.HandleFunc("POST /events", s.organiser(s.addEvent))
	mux.HandleFunc("GET /events/{id}", s.organiser(s.event))
	mux.HandleFunc("POST /events/{id}/tickets", s.organiser(s.issue))
	mux.HandleFunc("POST /events/{id}/void", s.organiser(s.void))
	mux.HandleFunc("GET /events/{id}/report", s.organiser(s.report))
	mux.HandleFunc("GET /events/{id}/tickets.csv", s.organiser(s.export))
	mux.HandleFunc("GET /door/{id}", s.door(s.doorPage))
	mux.HandleFunc("POST /door/{id}/check", s.door(s.check))

	// Refuse form posts that come from other sites.
	cross := http.NewCrossOriginProtection()
	return cross.Handler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", "default-src 'none'; style-src 'self' 'unsafe-inline'; script-src 'self'; img-src 'self' data:; media-src 'self' blob:; connect-src 'self'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer") // a ticket's address is the ticket
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
		mux.ServeHTTP(w, r)
	})), nil
}

func (s *Site) file(name, kind string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		b, _ := files.ReadFile("pages/" + name)
		w.Header().Set("Content-Type", kind)
		w.Header().Set("Cache-Control", "no-cache")
		_, _ = w.Write(b)
	}
}

type page struct {
	Title   string
	Signed  bool // the organiser is signed in
	Error   string
	Event   store.Event
	Events  []store.Event
	Tickets []store.Ticket
	Ticket  store.Ticket
	Report  store.Report
	Form    map[string]string
	Peak    int
}

func (s *Site) show(w http.ResponseWriter, status int, name string, p page) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	if err := s.pages[name].Execute(w, p); err != nil {
		s.Log.Error("page", "name", name, "error", err)
	}
}

// fail shows a page for an error, with the details only for mistakes people can fix.
func (s *Site) fail(w http.ResponseWriter, err error) {
	status, msg := http.StatusInternalServerError, "Something went wrong. Please try again."
	switch {
	case errors.Is(err, store.ErrNotFound) || errors.Is(err, token.ErrInvalid):
		status, msg = http.StatusNotFound, "There's nothing here. Check the link."
	case errors.Is(err, store.ErrInput) || errors.Is(err, store.ErrFull):
		status, msg = http.StatusBadRequest, say(err)
	default:
		s.Log.Error("request failed", "error", err)
	}
	s.show(w, status, "problem", page{Title: "Problem", Error: msg})
}

func say(err error) string {
	m := strings.TrimPrefix(err.Error(), store.ErrInput.Error()+": ")
	return strings.ToUpper(m[:1]) + m[1:] + "."
}

func (s *Site) events(w http.ResponseWriter, r *http.Request) { s.eventsPage(w, r, 200, "", nil) }

func (s *Site) eventsPage(w http.ResponseWriter, r *http.Request, status int, msg string, form map[string]string) {
	es, err := s.Store.Events(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	s.show(w, status, "events", page{Title: "Events", Signed: true, Events: es, Error: msg, Form: form})
}

func (s *Site) addEvent(w http.ResponseWriter, r *http.Request) {
	form := map[string]string{}
	for _, k := range []string{"name", "venue", "starts", "capacity"} {
		form[k] = strings.TrimSpace(r.FormValue(k))
	}
	e := store.Event{Name: form["name"], Venue: form["venue"]}
	e.Starts, _ = time.ParseInLocation("2006-01-02T15:04", form["starts"], s.Zone)
	e.Capacity, _ = strconv.Atoi(form["capacity"])
	id, err := s.Store.AddEvent(r.Context(), e)
	if errors.Is(err, store.ErrInput) {
		s.eventsPage(w, r, http.StatusBadRequest, say(err), form)
		return
	}
	if err != nil {
		s.fail(w, err)
		return
	}
	http.Redirect(w, r, fmt.Sprintf("/events/%d", id), http.StatusSeeOther)
}

func (s *Site) find(r *http.Request) (store.Event, error) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		return store.Event{}, store.ErrNotFound
	}
	return s.Store.Event(r.Context(), id)
}

func (s *Site) event(w http.ResponseWriter, r *http.Request) { s.eventPage(w, r, 200, "", nil) }

func (s *Site) eventPage(w http.ResponseWriter, r *http.Request, status int, msg string, form map[string]string) {
	e, err := s.find(r)
	if err != nil {
		s.fail(w, err)
		return
	}
	ts, err := s.Store.Tickets(r.Context(), e.ID)
	if err != nil {
		s.fail(w, err)
		return
	}
	s.show(w, status, "event", page{Title: e.Name, Signed: true, Event: e, Tickets: ts, Error: msg, Form: form})
}

// readHolders takes one person per line: a name, or a name and a ticket type
// separated by a comma. That also covers a list pasted or saved from a spreadsheet.
func readHolders(text string) ([]store.Holder, error) {
	r := csv.NewReader(strings.NewReader(text))
	r.FieldsPerRecord, r.TrimLeadingSpace, r.LazyQuotes = -1, true, true
	var out []store.Holder
	for {
		rec, err := r.Read()
		if errors.Is(err, io.EOF) {
			return out, nil
		}
		if err != nil {
			return nil, fmt.Errorf("%w: the list couldn't be read: %v", store.ErrInput, err)
		}
		h := store.Holder{Name: rec[0]}
		if len(rec) > 1 {
			h.Kind = rec[1]
		}
		if len(out) == 0 && strings.EqualFold(strings.TrimSpace(h.Name), "name") {
			continue // a heading row
		}
		out = append(out, h)
	}
}

func (s *Site) issue(w http.ResponseWriter, r *http.Request) {
	e, err := s.find(r)
	if err != nil {
		s.fail(w, err)
		return
	}
	hs, err := readHolders(r.FormValue("people"))
	if err == nil {
		_, err = s.Store.Issue(r.Context(), e.ID, hs)
	}
	if errors.Is(err, store.ErrInput) || errors.Is(err, store.ErrFull) {
		s.eventPage(w, r, http.StatusBadRequest, say(err), map[string]string{"people": r.FormValue("people")})
		return
	}
	if err != nil {
		s.fail(w, err)
		return
	}
	http.Redirect(w, r, fmt.Sprintf("/events/%d#tickets", e.ID), http.StatusSeeOther)
}

func (s *Site) void(w http.ResponseWriter, r *http.Request) {
	if err := s.Store.Void(r.Context(), r.FormValue("ticket")); err != nil {
		s.fail(w, err)
		return
	}
	http.Redirect(w, r, "/events/"+r.PathValue("id")+"#tickets", http.StatusSeeOther)
}

func (s *Site) report(w http.ResponseWriter, r *http.Request) {
	e, err := s.find(r)
	if err != nil {
		s.fail(w, err)
		return
	}
	rep, err := s.Store.Report(r.Context(), e.ID, s.Zone)
	if err != nil {
		s.fail(w, err)
		return
	}
	p := page{Title: "Attendance", Signed: true, Event: e, Report: rep}
	for _, a := range rep.Arrivals {
		p.Peak = max(p.Peak, a.In)
	}
	s.show(w, 200, "report", p)
}

func (s *Site) export(w http.ResponseWriter, r *http.Request) {
	e, err := s.find(r)
	if err != nil {
		s.fail(w, err)
		return
	}
	ts, err := s.Store.Tickets(r.Context(), e.ID)
	if err != nil {
		s.fail(w, err)
		return
	}
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="event-%d-tickets.csv"`, e.ID))
	out := csv.NewWriter(w)
	_ = out.Write([]string{"number", "name", "type", "status", "checked in", "gate", "link"})
	for _, t := range ts {
		in := ""
		if !t.CheckedIn.IsZero() {
			in = t.CheckedIn.In(s.Zone).Format("2006-01-02 15:04")
		}
		_ = out.Write([]string{strconv.Itoa(t.Number), plain(t.Holder), plain(t.Kind), t.Status(), in, plain(t.Gate), base(r) + "/t/" + s.Signer.Code(t.ID)})
	}
	out.Flush()
}

// plain stops a spreadsheet from running a name like "=HYPERLINK(...)" as a formula.
func plain(v string) string {
	if v != "" && strings.ContainsRune("=+-@", rune(v[0])) {
		return "'" + v
	}
	return v
}

func base(r *http.Request) string {
	scheme := "http"
	if secure(r) {
		scheme = "https"
	}
	return scheme + "://" + r.Host
}

func (s *Site) ticket(r *http.Request) (store.Ticket, error) {
	id, err := s.Signer.ID(r.PathValue("code"))
	if err != nil {
		return store.Ticket{}, err
	}
	return s.Store.Ticket(r.Context(), id)
}

func (s *Site) ticketPage(w http.ResponseWriter, r *http.Request) {
	t, err := s.ticket(r)
	if err != nil {
		s.fail(w, err)
		return
	}
	e, err := s.Store.Event(r.Context(), t.EventID)
	if err != nil {
		s.fail(w, err)
		return
	}
	s.show(w, 200, "ticket", page{Title: e.Name, Event: e, Ticket: t})
}

func (s *Site) qr(w http.ResponseWriter, r *http.Request) {
	t, err := s.ticket(r)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	// Medium correction still reads with 15% of the image dirty or creased.
	b, err := qrcode.Encode(s.Signer.Code(t.ID), qrcode.Medium, 480)
	if err != nil {
		http.Error(w, "could not draw the code", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Cache-Control", "private, max-age=86400")
	_, _ = w.Write(b)
}

func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}
