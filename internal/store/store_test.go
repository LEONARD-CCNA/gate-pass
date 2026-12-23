package store

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func open(t *testing.T) (*Store, *time.Time) {
	s, err := Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	now := time.Date(2026, 12, 31, 16, 0, 0, 0, time.UTC)
	s.Now = func() time.Time { return now }
	return s, &now
}

func event(t *testing.T, s *Store, capacity int) int64 {
	id, err := s.AddEvent(t.Context(), Event{Name: "  New   Year  Concert ", Venue: "Uhuru Gardens", Starts: s.Now(), Capacity: capacity})
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func issue(t *testing.T, s *Store, e int64, names ...string) []string {
	var hs []Holder
	for _, n := range names {
		hs = append(hs, Holder{Name: n})
	}
	ids, err := s.Issue(t.Context(), e, hs)
	if err != nil {
		t.Fatal(err)
	}
	return ids
}

func TestIssueNumbersAndCapacity(t *testing.T) {
	s, _ := open(t)
	e := event(t, s, 3)
	issue(t, s, e, "Achieng", "Brian")
	if _, err := s.Issue(t.Context(), e, []Holder{{Name: "C"}, {Name: "D"}}); !errors.Is(err, ErrFull) {
		t.Fatalf("sold past capacity: %v", err)
	}
	ts, _ := s.Tickets(t.Context(), e)
	if len(ts) != 2 || ts[0].Number != 1 || ts[1].Number != 2 || ts[0].Kind != "Standard" {
		t.Fatalf("a batch that doesn't fit must add nothing: %+v", ts)
	}
	if err := s.Void(t.Context(), ts[0].ID); err != nil {
		t.Fatal(err)
	}
	issue(t, s, e, "Chebet", "Daudi") // voiding freed one place
	ev, _ := s.Event(t.Context(), e)
	if ev.Left() != 0 || ev.Name != "New Year Concert" || len(ev.DoorCode) != 8 {
		t.Fatalf("%+v", ev)
	}
	ts, _ = s.Tickets(t.Context(), e)
	if ts[3].Number != 4 {
		t.Fatal("a voided ticket's number was used again")
	}
}

func TestLastPlaceGoesToOnePerson(t *testing.T) {
	s, _ := open(t)
	e := event(t, s, 5)
	var ok, full atomic.Int32
	var wg sync.WaitGroup
	for i := range 20 {
		wg.Go(func() {
			_, err := s.Issue(context.Background(), e, []Holder{{Name: fmt.Sprint("p", i)}})
			switch {
			case err == nil:
				ok.Add(1)
			case errors.Is(err, ErrFull):
				full.Add(1)
			default:
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if ok.Load() != 5 || full.Load() != 15 {
		t.Fatalf("%d issued and %d refused for 5 places", ok.Load(), full.Load())
	}
}

func TestCheckIn(t *testing.T) {
	s, now := open(t)
	e, other := event(t, s, 10), event(t, s, 10)
	ids := issue(t, s, e, "Achieng", "Brian")
	want := func(event int64, id string, r Result) Ticket {
		t.Helper()
		got, tk, err := s.CheckIn(t.Context(), event, id, "Gate B")
		if err != nil || got != r {
			t.Fatalf("got %s, %v; want %s", got, err, r)
		}
		return tk
	}
	if tk := want(other, ids[0], WrongEvent); tk.Holder != "" {
		t.Error("showed a guest of another event")
	}
	want(e, "NOSUCHTICKET", Unknown)
	first := *now
	want(e, ids[0], Welcome)
	*now = now.Add(time.Hour)
	if tk := want(e, ids[0], Already); !tk.CheckedIn.Equal(first) || tk.Gate != "Gate B" {
		t.Errorf("the first check-in was overwritten: %+v", tk)
	}
	if err := s.Void(t.Context(), ids[0]); err == nil {
		t.Error("voided a used ticket")
	}
	_ = s.Void(t.Context(), ids[1])
	want(e, ids[1], Voided)
}

func TestCopiesOfOneTicketAtManyGates(t *testing.T) {
	s, _ := open(t)
	e := event(t, s, 10)
	id := issue(t, s, e, "Achieng")[0]
	var in atomic.Int32
	var wg sync.WaitGroup
	for i := range 30 {
		wg.Go(func() {
			r, _, err := s.CheckIn(context.Background(), e, id, fmt.Sprint("Gate ", i))
			if err != nil {
				t.Error(err)
			}
			if r == Welcome {
				in.Add(1)
			}
		})
	}
	wg.Wait()
	if in.Load() != 1 {
		t.Fatalf("one ticket let %d people in", in.Load())
	}
}

func TestReport(t *testing.T) {
	s, now := open(t)
	e := event(t, s, 10)
	ids, err := s.Issue(t.Context(), e, []Holder{{"A", "VIP"}, {"B", ""}, {"C", ""}, {"D", ""}})
	if err != nil {
		t.Fatal(err)
	}
	in := func(id, gate string) { _, _, _ = s.CheckIn(t.Context(), e, id, gate) }
	in(ids[0], "A")
	in(ids[1], "B")
	in(ids[1], "B")
	*now = now.Add(35 * time.Minute)
	in(ids[2], "B")
	r, err := s.Report(t.Context(), e, time.FixedZone("EAT", 3*3600))
	if err != nil {
		t.Fatal(err)
	}
	if got := fmt.Sprint(r.ByKind, r.ByGate, r.Arrivals, r.Refused); got != "[{Standard 2 3} {VIP 1 1}] [{B 2 2} {A 1 1}] [{19:00 2 2} {19:15 0 0} {19:30 1 1}] [{already 1 1}]" {
		t.Fatal(got)
	}
}

func TestInputIsChecked(t *testing.T) {
	s, _ := open(t)
	for _, e := range []Event{{}, {Name: "a", Venue: "b", Capacity: 1}, {Name: "a", Venue: "b", Starts: s.Now()}, {Name: " ", Venue: "b", Starts: s.Now(), Capacity: 1}} {
		if _, err := s.AddEvent(t.Context(), e); !errors.Is(err, ErrInput) {
			t.Errorf("%+v: %v", e, err)
		}
	}
	e := event(t, s, 5)
	if _, err := s.Issue(t.Context(), e, []Holder{{Name: "A"}, {Name: "  "}}); !errors.Is(err, ErrInput) {
		t.Error(err)
	}
	if _, err := s.Issue(t.Context(), 99, []Holder{{Name: "A"}}); !errors.Is(err, ErrNotFound) {
		t.Error(err)
	}
}
