package web

import (
	"bytes"
	"encoding/json"
	"fmt"
	"image/png"
	"io"
	"log/slog"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/LEONARD-CCNA/gate-pass/internal/store"
	"github.com/LEONARD-CCNA/gate-pass/internal/token"
)

type browser struct {
	*http.Client
	t    *testing.T
	base string
}

type site struct {
	*Site
	url string
	now time.Time
}

func start(t *testing.T) *site {
	st, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	sg, _ := token.New(bytes.Repeat([]byte{7}, 32))
	x := &site{now: time.Date(2026, 12, 31, 16, 0, 0, 0, time.UTC)}
	st.Now = func() time.Time { return x.now }
	x.Site = &Site{Store: st, Signer: sg, Password: "correct horse", Zone: time.FixedZone("EAT", 3*3600), Log: slog.New(slog.DiscardHandler)}
	h, err := x.Handler()
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(h)
	t.Cleanup(func() { srv.Close(); st.Close() })
	x.url = srv.URL
	return x
}

func (x *site) visit(t *testing.T) *browser {
	jar, _ := cookiejar.New(nil)
	return &browser{&http.Client{Jar: jar}, t, x.url}
}

func (b *browser) read(res *http.Response, err error) (int, string) {
	b.t.Helper()
	if err != nil {
		b.t.Fatal(err)
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(body)
}

func (b *browser) get(path string) (int, string) {
	b.t.Helper()
	return b.read(b.Get(b.base + path))
}

func (b *browser) post(path string, kv ...string) (int, string) {
	b.t.Helper()
	f := url.Values{}
	for i := 0; i < len(kv); i += 2 {
		f.Set(kv[i], kv[i+1])
	}
	return b.read(b.PostForm(b.base+path, f))
}

func TestWholeEvening(t *testing.T) {
	x := start(t)
	org := x.visit(t)
	if _, body := org.get("/"); !strings.Contains(body, "Door staff") {
		t.Fatal("a visitor should be sent to sign in")
	}
	if code, _ := org.post("/login", "password", "wrong"); code != 401 {
		t.Fatal(code)
	}
	if _, body := org.post("/login", "password", "correct horse"); !strings.Contains(body, "No events yet") {
		t.Fatal(body)
	}
	if code, body := org.post("/events", "name", "Gala", "venue", "KICC", "starts", "bad", "capacity", "3"); code != 400 || !strings.Contains(body, `value="Gala"`) {
		t.Fatal("a mistake should keep what was typed:", code)
	}
	_, body := org.post("/events", "name", "Gala <b>", "venue", "KICC", "starts", "2026-12-31T19:00", "capacity", "3")
	if !strings.Contains(body, "Gala &lt;b&gt;") || !strings.Contains(body, "Thursday 31 December 2026, 19:00") {
		t.Fatal(body)
	}
	door := regexp.MustCompile(`<code>(\w{8})</code>`).FindStringSubmatch(body)[1]
	_, body = org.post("/events/1/tickets", "people", "Name,Type\n\"Otieno, Achieng\",VIP\nBrian\n")
	links := regexp.MustCompile(`/t/GP1\w+`).FindAllString(body, -1)
	if len(links) != 2 || !strings.Contains(body, "Otieno, Achieng") {
		t.Fatal(body)
	}
	if code, body := org.post("/events/1/tickets", "people", "C\nD"); code != 400 || !strings.Contains(body, "1 left") || !strings.Contains(body, "C\nD</textarea>") {
		t.Fatal(code, body)
	}

	guest := x.visit(t)
	if _, body := guest.get(links[0]); !strings.Contains(body, "Otieno, Achieng") || strings.Contains(body, "Brian") {
		t.Fatal(body)
	}
	if code, img := guest.get(links[0] + "/qr.png"); code != 200 {
		t.Fatal(code)
	} else if p, err := png.Decode(strings.NewReader(img)); err != nil || p.Bounds().Dx() != 480 {
		t.Fatal(err)
	}
	if code, _ := guest.get(links[0][:len(links[0])-1] + "A"); code != 404 && !strings.HasSuffix(links[0], "A") {
		t.Fatal("a forged link opened a ticket")
	}

	staff := x.visit(t)
	if _, body := staff.post("/login", "door_code", strings.ToLower(door)); !strings.Contains(body, "Scan a ticket") {
		t.Fatal(body)
	}
	if _, body := staff.get("/events/1"); !strings.Contains(body, "Organiser") {
		t.Fatal("door staff got into the organiser's pages")
	}
	if _, body := staff.get("/door/2"); !strings.Contains(body, "Organiser") {
		t.Fatal("door staff got into another event")
	}
	scan := func(code string) (v verdict) {
		t.Helper()
		_, body := staff.post("/door/1/check", "code", code, "gate", "North")
		if err := json.Unmarshal([]byte(body), &v); err != nil {
			t.Fatal(err, body)
		}
		return v
	}
	code := strings.TrimPrefix(links[0], "/t/")
	if v := scan(code); v.Result != store.Welcome || v.Title != "Otieno, Achieng" || v.CheckedIn != 1 || v.Issued != 2 {
		t.Fatalf("%+v", v)
	}
	if v := scan(code); v.Result != store.Already || v.Detail != "Otieno, Achieng came in at 19:00 through North." {
		t.Fatalf("%+v", v)
	}
	if v := scan("https://example.com/menu"); v.Result != store.Unknown {
		t.Fatalf("%+v", v)
	}
	if _, body := org.get("/events/1/report"); !strings.Contains(body, "1 of 2 came, 50%") || !strings.Contains(body, "Ticket already used") {
		t.Fatal(body)
	}
	if _, body := org.get("/events/1/tickets.csv"); !strings.Contains(body, `1,"Otieno, Achieng",VIP,in,2026-12-31 19:00,North,`+x.url+links[0]) {
		t.Fatal(body)
	}
}

func TestStrangersGetNothing(t *testing.T) {
	x := start(t)
	b := x.visit(t)
	b.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	for _, p := range []string{"/", "/events/1", "/events/1/report", "/events/1/tickets.csv", "/door/1"} {
		if code, _ := b.get(p); code != 303 {
			t.Errorf("GET %s: %d", p, code)
		}
	}
	for _, p := range []string{"/events", "/events/1/tickets", "/events/1/void"} {
		if code, _ := b.post(p); code != 303 {
			t.Errorf("POST %s: %d", p, code)
		}
	}
	if code, _ := b.post("/door/1/check", "code", "x"); code != 401 {
		t.Errorf("check: %d", code)
	}
	if es, _ := x.Store.Events(t.Context()); len(es) != 0 {
		t.Error("something was saved")
	}
}

func TestSessionsCanNotBeForgedAndEnd(t *testing.T) {
	x := start(t)
	b := x.visit(t)
	b.post("/login", "password", "correct horse")
	u, _ := url.Parse(x.url)
	good := b.Jar.Cookies(u)[0].Value
	try := func(v string) bool {
		req, _ := http.NewRequest("GET", x.url+"/", nil)
		req.AddCookie(&http.Cookie{Name: cookieName, Value: v})
		res, err := http.DefaultTransport.RoundTrip(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		return res.StatusCode == 200
	}
	if !try(good) {
		t.Fatal("a good session was refused")
	}
	body, sig, _ := strings.Cut(good, ".")
	for _, v := range []string{"", ".", body, body + "." + strings.Repeat("A", len(sig)), "A" + good} {
		if try(v) {
			t.Errorf("accepted %q", v)
		}
	}
	x.now = x.now.Add(stay + time.Second)
	if try(good) {
		t.Error("the session never ended")
	}
	x.now = x.now.Add(-stay)
	x.Password = "a new password"
	if try(good) {
		t.Error("changing the password didn't sign people out")
	}
}

func TestGuessingIsSlowedDown(t *testing.T) {
	x := start(t)
	b := x.visit(t)
	for range maxTries {
		b.post("/login", "door_code", "WRONG")
	}
	if code, _ := b.post("/login", "password", "correct horse"); code != 429 {
		t.Fatal(code)
	}
	x.now = x.now.Add(wait)
	if code, _ := b.post("/login", "password", "correct horse"); code != 200 {
		t.Fatal(code)
	}
}

func TestPostsFromOtherSitesAreRefused(t *testing.T) {
	x := start(t)
	req, _ := http.NewRequest("POST", x.url+"/login", strings.NewReader("password=correct+horse"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != 403 {
		t.Fatal(res.StatusCode)
	}
}

func TestSpreadsheetFormulasAreDefused(t *testing.T) {
	for in, want := range map[string]string{"=1+1": "'=1+1", "+254": "'+254", "Brian": "Brian", "": ""} {
		if plain(in) != want {
			t.Errorf("%q became %q", in, plain(in))
		}
	}
}

func TestReadHolders(t *testing.T) {
	hs, err := readHolders("Brian , VIP\n\nChebet\r\nName\n")
	if err != nil || fmt.Sprint(hs) != "[{Brian  VIP} {Chebet } {Name }]" {
		t.Fatal(hs, err)
	}
}
