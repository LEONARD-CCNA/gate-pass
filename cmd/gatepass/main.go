// Command gatepass runs the ticketing site, or fills it with a demo event.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"
	_ "time/tzdata" // so that time zones work on any machine

	"github.com/LEONARD-CCNA/gate-pass/internal/store"
	"github.com/LEONARD-CCNA/gate-pass/internal/token"
	"github.com/LEONARD-CCNA/gate-pass/internal/web"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "gatepass:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("gatepass", flag.ContinueOnError)
	listen := fs.String("listen", "127.0.0.1:8070", "address to listen on")
	data := fs.String("data", "data", "folder for the database and the signing key")
	zone := fs.String("zone", "Africa/Nairobi", "time zone of the events")
	demo := fs.Bool("demo", false, "add a demo event if there are none")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	password := os.Getenv("GATEPASS_PASSWORD")
	if *demo && password == "" {
		password = "demo"
	}
	if len(password) < 8 && !*demo {
		return errors.New("set GATEPASS_PASSWORD to the organiser's password, at least 8 characters")
	}
	loc, err := time.LoadLocation(*zone)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(*data, 0o700); err != nil {
		return err
	}
	key, err := token.LoadOrCreateKey(filepath.Join(*data, "signing.key"))
	if err != nil {
		return err
	}
	signer, err := token.New(key)
	if err != nil {
		return err
	}
	st, err := store.Open(filepath.Join(*data, "gatepass.db"))
	if err != nil {
		return err
	}
	defer st.Close()
	if *demo {
		if err := addDemo(ctx, st); err != nil {
			return err
		}
	}
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	h, err := (&web.Site{Store: st, Signer: signer, Password: password, Zone: loc, Log: log}).Handler()
	if err != nil {
		return err
	}
	srv := &http.Server{Addr: *listen, Handler: h, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second, IdleTimeout: time.Minute}
	defer context.AfterFunc(ctx, func() {
		c, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(c)
	})()
	log.Info("Gate Pass is running", "address", "http://"+*listen)
	if err := srv.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

func addDemo(ctx context.Context, st *store.Store) error {
	if es, err := st.Events(ctx); err != nil || len(es) > 0 {
		return err
	}
	now := time.Now()
	id, err := st.AddEvent(ctx, store.Event{Name: "KCA Tech Night", Venue: "Main Hall, Ruaraka", Starts: now.Add(30 * time.Minute), Capacity: 120})
	if err != nil {
		return err
	}
	var people []store.Holder
	for i, n := range []string{"Achieng Otieno", "Brian Mwangi", "Chebet Koech", "Daudi Hassan", "Esther Wanjiku", "Farah Ali", "Grace Naliaka", "Hillary Kiptoo", "Irene Moraa", "James Kamau", "Kevin Odhiambo", "Lilian Mutua"} {
		kind := "Student"
		if i%4 == 0 {
			kind = "Speaker"
		}
		people = append(people, store.Holder{Name: n, Kind: kind})
	}
	ids, err := st.Issue(ctx, id, people)
	if err != nil {
		return err
	}
	// Some have already come in, over the last hour.
	defer func(f func() time.Time) { st.Now = f }(st.Now)
	for i, t := range ids[:8] {
		st.Now = func() time.Time { return now.Add(time.Duration(i*i-60) * time.Minute) }
		if _, _, err := st.CheckIn(ctx, id, t, []string{"Main", "North"}[i%2]); err != nil {
			return err
		}
	}
	st.Now = time.Now
	_, _, err = st.CheckIn(ctx, id, ids[2], "Main")
	return err
}
