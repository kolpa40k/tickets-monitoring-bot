package monitor

import (
	"context"
	"database/sql"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"flightwatcher/internal/flight"
	"flightwatcher/internal/store"
)

func TestMatches(t *testing.T) {
	now := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	w := store.Watch{From: "2027-01-02", To: "2027-01-03", Origin: "LED", Destination: "OVB"}
	for _, c := range []struct {
		mode      string
		transfers int
		day       int
		price     int64
		want      bool
	}{
		{"direct", 0, 2, 8000, true}, {"direct", 1, 2, 8000, false}, {"transfer", 1, 3, 8000, true}, {"transfer", 0, 2, 8000, false},
		{"any", 2, 3, 8000, true}, {"any", 0, 1, 8000, false}, {"any", 0, 4, 8000, false}, {"any", 0, 2, 0, false},
	} {
		w.Mode = c.mode
		ticket := flight.Ticket{Departure: time.Date(2027, 1, c.day, 12, 0, 0, 0, time.UTC), Transfers: c.transfers, Price: c.price, OriginAirport: "LED", DestinationAirport: "OVB"}
		if got := Matches(w, ticket, now); got != c.want {
			t.Errorf("%+v: %v", c, got)
		}
		ticket.OriginAirport = "SVO"
		if Matches(w, ticket, now) {
			t.Error("wrong airport")
		}
	}
}
func TestAlert(t *testing.T) {
	for _, c := range []struct {
		p    int64
		last sql.NullInt64
		want bool
	}{
		{8000, sql.NullInt64{}, true}, {8001, sql.NullInt64{}, false}, {8000, sql.NullInt64{Int64: 8000, Valid: true}, false},
		{7600, sql.NullInt64{Int64: 8000, Valid: true}, false}, {7500, sql.NullInt64{Int64: 8000, Valid: true}, true},
	} {
		if got := ShouldAlert(c.p, 8000, 500, c.last); got != c.want {
			t.Errorf("%+v got %v", c, got)
		}
	}
}

type fakeSearch struct{ calls atomic.Int32 }

func (f *fakeSearch) Search(ctx context.Context, q flight.Query) ([]flight.Ticket, error) {
	f.calls.Add(1)
	return []flight.Ticket{{Price: 9000}}, nil
}
func TestSharedQueries(t *testing.T) {
	api := &fakeSearch{}
	c := cache{queries: map[flight.Query]*result{}, api: api, slots: make(chan struct{}, 4)}
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			tickets, err := c.search(context.Background(), flight.Query{Origin: "LED"})
			if err != nil || len(tickets) != 1 {
				t.Error("bad cached response")
			}
		}()
	}
	wg.Wait()
	if api.calls.Load() != 1 {
		t.Fatalf("calls=%d", api.calls.Load())
	}
}
