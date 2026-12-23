package web

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/LEONARD-CCNA/gate-pass/internal/store"
)

const (
	cookieName = "gatepass"
	stay       = 14 * time.Hour // long enough for one event, set-up included
)

// A session is who someone is and until when, signed so it can't be altered. The
// organiser is "organiser"; door staff are "door:<event>:<their gate>".
func (s *Site) startSession(w http.ResponseWriter, r *http.Request, who string) {
	until := s.Store.Now().Add(stay)
	body := strconv.FormatInt(until.Unix(), 10) + "|" + who
	v := base64.RawURLEncoding.EncodeToString([]byte(body)) + "." + base64.RawURLEncoding.EncodeToString(s.sign(body))
	http.SetCookie(w, &http.Cookie{Name: cookieName, Value: v, Path: "/", Expires: until, HttpOnly: true, SameSite: http.SameSiteLaxMode, Secure: secure(r)})
}

// sign mixes in the password, so changing it signs everyone out.
func (s *Site) sign(body string) []byte {
	return s.Signer.MAC("session", []byte(s.Password+"\x00"+body))
}

func (s *Site) session(r *http.Request) string {
	c, err := r.Cookie(cookieName)
	if err != nil {
		return ""
	}
	a, b, _ := strings.Cut(c.Value, ".")
	body, err1 := base64.RawURLEncoding.DecodeString(a)
	sig, err2 := base64.RawURLEncoding.DecodeString(b)
	if err1 != nil || err2 != nil || !hmac.Equal(sig, s.sign(string(body))) {
		return ""
	}
	until, who, _ := strings.Cut(string(body), "|")
	if t, err := strconv.ParseInt(until, 10, 64); err != nil || s.Store.Now().Unix() > t {
		return ""
	}
	return who
}

func secure(r *http.Request) bool {
	return r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https"
}

func (s *Site) organiser(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.session(r) != "organiser" {
			http.Redirect(w, r, "/login", http.StatusSeeOther)
			return
		}
		next(w, r)
	}
}

// door lets in the organiser, and staff who signed in for this event.
func (s *Site) door(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		who := s.session(r)
		if who != "organiser" && !strings.HasPrefix(who, "door:"+r.PathValue("id")+":") {
			if r.Method == http.MethodPost {
				http.Error(w, "sign in again", http.StatusUnauthorized)
				return
			}
			http.Redirect(w, r, "/login", http.StatusSeeOther)
			return
		}
		next(w, r)
	}
}

func (s *Site) loginPage(w http.ResponseWriter, r *http.Request) {
	s.show(w, 200, "login", page{Title: "Sign in"})
}

func same(a, b string) bool { // takes as long whatever the difference
	x, y := sha256.Sum256([]byte(a)), sha256.Sum256([]byte(b))
	return hmac.Equal(x[:], y[:])
}

func (s *Site) login(w http.ResponseWriter, r *http.Request) {
	refuse := func(status int, msg string) { s.show(w, status, "login", page{Title: "Sign in", Error: msg}) }
	ip := clientIP(r)
	if !s.tries.ok(ip) {
		refuse(http.StatusTooManyRequests, "Too many wrong tries. Wait five minutes.")
		return
	}
	if code := strings.ToUpper(strings.TrimSpace(r.FormValue("door_code"))); code != "" {
		events, err := s.Store.Events(r.Context())
		if err != nil {
			s.fail(w, err)
			return
		}
		for _, e := range events {
			if same(code, e.DoorCode) {
				s.startSession(w, r, fmt.Sprintf("door:%d:", e.ID))
				http.Redirect(w, r, fmt.Sprintf("/door/%d", e.ID), http.StatusSeeOther)
				return
			}
		}
	} else if same(r.FormValue("password"), s.Password) {
		s.startSession(w, r, "organiser")
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	s.tries.wrong(ip)
	refuse(http.StatusUnauthorized, "That isn't right. Try again.")
}

func (s *Site) logout(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{Name: cookieName, Path: "/", MaxAge: -1})
	http.Redirect(w, r, "/login", http.StatusSeeOther)
}

func (s *Site) doorPage(w http.ResponseWriter, r *http.Request) {
	e, err := s.find(r)
	if err != nil {
		s.fail(w, err)
		return
	}
	s.show(w, 200, "door", page{Title: "Door", Event: e, Signed: s.session(r) == "organiser"})
}

type verdict struct {
	Result    store.Result `json:"result"`
	Title     string       `json:"title"`
	Detail    string       `json:"detail"`
	CheckedIn int          `json:"checked_in"`
	Issued    int          `json:"issued"`
}

func (s *Site) check(w http.ResponseWriter, r *http.Request) {
	e, err := s.find(r)
	if err != nil {
		http.Error(w, "no such event", http.StatusNotFound)
		return
	}
	gate := r.FormValue("gate")
	v := verdict{Result: store.Unknown, Title: "Not a ticket", Detail: "This code wasn't made for any event here."}
	if id, err := s.Signer.ID(r.FormValue("code")); err != nil {
		// Turned away on the signature alone.
		if err := s.Store.LogScan(r.Context(), e.ID, gate, store.Unknown); err != nil {
			s.Log.Error("scan", "error", err)
		}
	} else {
		res, t, err := s.Store.CheckIn(r.Context(), e.ID, id, gate)
		if err != nil {
			s.Log.Error("check in", "error", err)
			http.Error(w, "could not check the ticket", http.StatusInternalServerError)
			return
		}
		v.Result = res
		switch res {
		case store.Welcome:
			v.Title, v.Detail = t.Holder, fmt.Sprintf("%s, ticket %d", t.Kind, t.Number)
		case store.Already:
			v.Title = "Already used"
			v.Detail = fmt.Sprintf("%s came in at %s through %s.", t.Holder, t.CheckedIn.In(s.Zone).Format("15:04"), t.Gate)
		case store.Voided:
			v.Title, v.Detail = "Voided", "The organiser cancelled this ticket."
		case store.WrongEvent:
			v.Title, v.Detail = "Another event", "This ticket is real, but not for tonight's event."
		}
	}
	if now, err := s.Store.Event(r.Context(), e.ID); err == nil {
		v.CheckedIn, v.Issued = now.CheckedIn, now.Issued
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(v)
}

// throttle slows down password guessing: five wrong tries, then a wait.
type throttle struct {
	mu   sync.Mutex
	now  func() time.Time
	seen map[string]*tries
}

type tries struct {
	n     int
	since time.Time
}

const (
	maxTries = 5
	wait     = 5 * time.Minute
)

func newThrottle(now func() time.Time) *throttle {
	return &throttle{now: now, seen: map[string]*tries{}}
}

func (t *throttle) ok(ip string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	x := t.seen[ip]
	if x != nil && t.now().Sub(x.since) >= wait {
		delete(t.seen, ip)
		x = nil
	}
	return x == nil || x.n < maxTries
}

func (t *throttle) wrong(ip string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(t.seen) > 10000 { // forget the old ones before they add up
		for k, x := range t.seen {
			if t.now().Sub(x.since) >= wait {
				delete(t.seen, k)
			}
		}
	}
	x := t.seen[ip]
	if x == nil {
		x = &tries{}
		t.seen[ip] = x
	}
	x.n++
	x.since = t.now()
}
