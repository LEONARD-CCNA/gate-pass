// Package store keeps events and tickets in SQLite and holds the rules about them.
package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	_ "modernc.org/sqlite" // the database driver, in pure Go

	"github.com/LEONARD-CCNA/gate-pass/internal/token"
)

const schema = `
CREATE TABLE IF NOT EXISTS events (
	id        INTEGER PRIMARY KEY,
	name      TEXT NOT NULL,
	venue     TEXT NOT NULL,
	starts    INTEGER NOT NULL,
	capacity  INTEGER NOT NULL CHECK (capacity > 0),
	door_code TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS tickets (
	id         TEXT PRIMARY KEY,
	event_id   INTEGER NOT NULL REFERENCES events(id),
	number     INTEGER NOT NULL,
	holder     TEXT NOT NULL,
	kind       TEXT NOT NULL,
	issued     INTEGER NOT NULL,
	voided     INTEGER,
	checked_in INTEGER,
	gate       TEXT,
	UNIQUE (event_id, number)
);
CREATE TABLE IF NOT EXISTS scans (
	id       INTEGER PRIMARY KEY,
	event_id INTEGER NOT NULL REFERENCES events(id),
	at       INTEGER NOT NULL,
	gate     TEXT NOT NULL,
	result   TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS scans_by_event ON scans(event_id, at);
`

// Errors the web pages explain to people.
var (
	ErrNotFound = errors.New("not found")
	ErrFull     = errors.New("that is more tickets than the event has room for")
	ErrInput    = errors.New("invalid input")
)

func invalid(msg string) error { return fmt.Errorf("%w: %s", ErrInput, msg) }

// Event is something people need tickets for.
type Event struct {
	ID       int64
	Name     string
	Venue    string
	Starts   time.Time
	Capacity int
	DoorCode string // lets door staff sign in to this event only

	Issued    int // not counting voided tickets
	CheckedIn int
}

// Left is how many more tickets can be issued.
func (e Event) Left() int { return e.Capacity - e.Issued }

// Ticket lets one person in, once.
type Ticket struct {
	ID        string
	EventID   int64
	Number    int
	Holder    string
	Kind      string
	Issued    time.Time
	Voided    time.Time
	CheckedIn time.Time
	Gate      string
}

// Status in a word.
func (t Ticket) Status() string {
	switch {
	case !t.Voided.IsZero():
		return "voided"
	case !t.CheckedIn.IsZero():
		return "in"
	}
	return "issued"
}

// Store is the database.
type Store struct {
	db  *sql.DB
	Now func() time.Time
}

// Open opens the file, making it if needed.
func Open(path string) (*Store, error) {
	// Immediate transactions take the write lock at the start, so two people issuing
	// the last ticket can't both see one left.
	db, err := sql.Open("sqlite", "file:"+path+"?_txlock=immediate&_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=foreign_keys(1)")
	if err != nil {
		return nil, err
	}
	if _, err := db.Exec(schema); err != nil {
		db.Close()
		return nil, err
	}
	return &Store{db: db, Now: time.Now}, nil
}

// Close closes the file.
func (s *Store) Close() error { return s.db.Close() }

func clean(v string, max int) string {
	v = strings.Join(strings.Fields(v), " ")
	if r := []rune(v); len(r) > max {
		v = string(r[:max])
	}
	return v
}

// AddEvent saves a new event and gives it a door code.
func (s *Store) AddEvent(ctx context.Context, e Event) (int64, error) {
	e.Name, e.Venue = clean(e.Name, 100), clean(e.Venue, 100)
	switch {
	case e.Name == "" || e.Venue == "":
		return 0, invalid("give the event a name and a venue")
	case e.Capacity < 1 || e.Capacity > 100000:
		return 0, invalid("the capacity must be from 1 to 100,000")
	case e.Starts.IsZero():
		return 0, invalid("say when the event starts")
	}
	res, err := s.db.ExecContext(ctx, `INSERT INTO events (name, venue, starts, capacity, door_code) VALUES (?, ?, ?, ?, ?)`,
		e.Name, e.Venue, e.Starts.Unix(), e.Capacity, token.NewID()[:8])
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

const eventColumns = `SELECT e.id, e.name, e.venue, e.starts, e.capacity, e.door_code,
	(SELECT count(*) FROM tickets t WHERE t.event_id = e.id AND t.voided IS NULL),
	(SELECT count(*) FROM tickets t WHERE t.event_id = e.id AND t.voided IS NULL AND t.checked_in IS NOT NULL) FROM events e `

type scanner interface{ Scan(...any) error }

func readEvent(row scanner) (Event, error) {
	var e Event
	var starts int64
	err := row.Scan(&e.ID, &e.Name, &e.Venue, &starts, &e.Capacity, &e.DoorCode, &e.Issued, &e.CheckedIn)
	if errors.Is(err, sql.ErrNoRows) {
		err = ErrNotFound
	}
	e.Starts = time.Unix(starts, 0)
	return e, err
}

// Events lists events, the latest first.
func (s *Store) Events(ctx context.Context) ([]Event, error) {
	return list(ctx, s.db, readEvent, eventColumns+`ORDER BY e.starts DESC, e.id DESC`)
}

// Event finds one event.
func (s *Store) Event(ctx context.Context, id int64) (Event, error) {
	return readEvent(s.db.QueryRowContext(ctx, eventColumns+`WHERE e.id = ?`, id))
}

func list[T any](ctx context.Context, db *sql.DB, read func(scanner) (T, error), q string, args ...any) ([]T, error) {
	rows, err := db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []T
	for rows.Next() {
		v, err := read(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// Holder is someone to issue a ticket to.
type Holder struct{ Name, Kind string }

// Issue makes a ticket for each holder: all of them, or none if there isn't room.
func (s *Store) Issue(ctx context.Context, event int64, holders []Holder) ([]string, error) {
	if len(holders) == 0 {
		return nil, invalid("name at least one person")
	}
	for i := range holders {
		h := &holders[i]
		h.Name, h.Kind = clean(h.Name, 80), clean(h.Kind, 30)
		if h.Name == "" {
			return nil, invalid(fmt.Sprintf("line %d has no name", i+1))
		}
		if h.Kind == "" {
			h.Kind = "Standard"
		}
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	e, err := readEvent(tx.QueryRowContext(ctx, eventColumns+`WHERE e.id = ?`, event))
	if err != nil {
		return nil, err
	}
	if len(holders) > e.Left() {
		return nil, fmt.Errorf("%w: %d left", ErrFull, e.Left())
	}
	var last int
	if err := tx.QueryRowContext(ctx, `SELECT coalesce(max(number), 0) FROM tickets WHERE event_id = ?`, event).Scan(&last); err != nil {
		return nil, err
	}
	ids := make([]string, len(holders))
	for i, h := range holders {
		ids[i] = token.NewID()
		if _, err := tx.ExecContext(ctx, `INSERT INTO tickets (id, event_id, number, holder, kind, issued) VALUES (?, ?, ?, ?, ?, ?)`,
			ids[i], event, last+i+1, h.Name, h.Kind, s.Now().Unix()); err != nil {
			return nil, err
		}
	}
	return ids, tx.Commit()
}

const ticketColumns = `SELECT id, event_id, number, holder, kind, issued, coalesce(voided, 0), coalesce(checked_in, 0), coalesce(gate, '') FROM tickets `

func readTicket(row scanner) (Ticket, error) {
	var t Ticket
	var issued, voided, in int64
	err := row.Scan(&t.ID, &t.EventID, &t.Number, &t.Holder, &t.Kind, &issued, &voided, &in, &t.Gate)
	if errors.Is(err, sql.ErrNoRows) {
		err = ErrNotFound
	}
	t.Issued = time.Unix(issued, 0)
	if voided != 0 {
		t.Voided = time.Unix(voided, 0)
	}
	if in != 0 {
		t.CheckedIn = time.Unix(in, 0)
	}
	return t, err
}

// Tickets lists an event's tickets in number order.
func (s *Store) Tickets(ctx context.Context, event int64) ([]Ticket, error) {
	return list(ctx, s.db, readTicket, ticketColumns+`WHERE event_id = ? ORDER BY number`, event)
}

// Ticket finds one ticket.
func (s *Store) Ticket(ctx context.Context, id string) (Ticket, error) {
	return readTicket(s.db.QueryRowContext(ctx, ticketColumns+`WHERE id = ?`, id))
}

// Void cancels a ticket that hasn't been used, which frees its place.
func (s *Store) Void(ctx context.Context, id string) error {
	res, err := s.db.ExecContext(ctx, `UPDATE tickets SET voided = ? WHERE id = ? AND voided IS NULL AND checked_in IS NULL`, s.Now().Unix(), id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return invalid("only a ticket that hasn't been used can be voided")
	}
	return nil
}

// Result of a scan at the door.
type Result string

// What a scan can come to.
const (
	Welcome    Result = "welcome"
	Already    Result = "already"
	Voided     Result = "voided"
	WrongEvent Result = "wrong-event"
	Unknown    Result = "unknown"
)

// CheckIn lets a ticket in if it's good for this event and hasn't been used. Two
// gates scanning copies of one ticket at the same moment can't both succeed: the
// database changes the row for only one of them.
func (s *Store) CheckIn(ctx context.Context, event int64, id, gate string) (Result, Ticket, error) {
	gate = clean(gate, 30)
	if gate == "" {
		gate = "Main"
	}
	res, err := s.db.ExecContext(ctx, `UPDATE tickets SET checked_in = ?, gate = ? WHERE id = ? AND event_id = ? AND checked_in IS NULL AND voided IS NULL`,
		s.Now().Unix(), gate, id, event)
	if err != nil {
		return "", Ticket{}, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return "", Ticket{}, err
	}
	t, err := s.Ticket(ctx, id)
	result := Welcome
	switch {
	case errors.Is(err, ErrNotFound):
		result = Unknown
	case err != nil:
		return "", t, err
	case n == 1:
	case t.EventID != event:
		// Don't show one event's guests to another's door staff.
		result, t = WrongEvent, Ticket{}
	case !t.Voided.IsZero():
		result = Voided
	default:
		result = Already
	}
	return result, t, s.LogScan(ctx, event, gate, result)
}

// LogScan records what happened at the door.
func (s *Store) LogScan(ctx context.Context, event int64, gate string, r Result) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO scans (event_id, at, gate, result) VALUES (?, ?, ?, ?)`, event, s.Now().Unix(), clean(gate, 30), string(r))
	return err
}

// Count is one line of a report.
type Count struct {
	Label string
	In    int
	Total int
}

// Report sums up an event's attendance.
type Report struct {
	ByKind   []Count
	ByGate   []Count
	Arrivals []Count // per quarter of an hour, with no gaps
	Refused  []Count // scans that were turned away, by reason
}

func readCount(row scanner) (c Count, err error) { return c, row.Scan(&c.Label, &c.In, &c.Total) }

// Report works out the attendance so far.
func (s *Store) Report(ctx context.Context, event int64, loc *time.Location) (r Report, err error) {
	if r.ByKind, err = list(ctx, s.db, readCount, `SELECT kind, count(checked_in), count(*) FROM tickets WHERE event_id = ? AND voided IS NULL GROUP BY kind ORDER BY count(*) DESC, kind`, event); err != nil {
		return
	}
	if r.ByGate, err = list(ctx, s.db, readCount, `SELECT gate, count(*), count(*) FROM tickets WHERE event_id = ? AND checked_in IS NOT NULL GROUP BY gate ORDER BY count(*) DESC, gate`, event); err != nil {
		return
	}
	if r.Refused, err = list(ctx, s.db, readCount, `SELECT result, count(*), count(*) FROM scans WHERE event_id = ? AND result <> 'welcome' GROUP BY result ORDER BY count(*) DESC, result`, event); err != nil {
		return
	}
	type slot struct {
		at int64
		n  int
	}
	const quarter = 15 * 60
	slots, err := list(ctx, s.db, func(row scanner) (x slot, err error) { return x, row.Scan(&x.at, &x.n) },
		`SELECT checked_in / 900 * 900 AS q, count(*) FROM tickets WHERE event_id = ? AND checked_in IS NOT NULL GROUP BY q ORDER BY q`, event)
	if err != nil {
		return r, err
	}
	for i, x := range slots {
		if i > 0 && x.at-slots[i-1].at <= 12*3600 {
			for at := slots[i-1].at + quarter; at < x.at; at += quarter {
				r.Arrivals = append(r.Arrivals, Count{Label: time.Unix(at, 0).In(loc).Format("15:04")})
			}
		}
		r.Arrivals = append(r.Arrivals, Count{Label: time.Unix(x.at, 0).In(loc).Format("15:04"), In: x.n, Total: x.n})
	}
	return r, nil
}
