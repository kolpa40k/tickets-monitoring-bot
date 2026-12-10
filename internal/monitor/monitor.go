package monitor

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"time"

	"flightwatcher/internal/flight"
	"flightwatcher/internal/store"
)

type Searcher interface {
	Search(context.Context, flight.Query) ([]flight.Ticket, error)
}
type Monitor struct {
	Store    *store.Store
	Flights  Searcher
	Interval time.Duration
	MinDrop  int64
	Workers  int
	Log      *slog.Logger
}
type result struct {
	ready   chan struct{}
	tickets []flight.Ticket
	err     error
}
type cache struct {
	mu      sync.Mutex
	queries map[flight.Query]*result
	api     Searcher
	slots   chan struct{}
}

func (c *cache) search(ctx context.Context, q flight.Query) ([]flight.Ticket, error) {
	c.mu.Lock()
	if r, ok := c.queries[q]; ok {
		c.mu.Unlock()
		select {
		case <-r.ready:
			return r.tickets, r.err
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	r := &result{ready: make(chan struct{})}
	c.queries[q] = r
	c.mu.Unlock()
	defer close(r.ready)
	select {
	case c.slots <- struct{}{}:
		defer func() { <-c.slots }()
	case <-ctx.Done():
		r.err = ctx.Err()
		return nil, r.err
	}
	r.tickets, r.err = c.api.Search(ctx, q)
	return r.tickets, r.err
}
func Matches(w store.Watch, t flight.Ticket, now time.Time) bool {
	date := t.Departure.Format("2006-01-02")
	if t.Price <= 0 || t.Transfers < 0 || t.Departure.Before(now) || date < w.From || date > w.To {
		return false
	}
	if t.OriginAirport != "" && t.OriginAirport != w.Origin {
		return false
	}
	if t.DestinationAirport != "" && t.DestinationAirport != w.Destination {
		return false
	}
	switch w.Mode {
	case "direct":
		return t.Transfers == 0
	case "transfer":
		return t.Transfers > 0
	default:
		return true
	}
}
func ShouldAlert(price, target, minDrop int64, last sql.NullInt64) bool {
	return price > 0 && price <= target && (!last.Valid || last.Int64-price >= minDrop)
}

func (m Monitor) RunCycle(ctx context.Context) error {
	watches, err := m.Store.Due(ctx)
	if err != nil {
		return err
	}
	if len(watches) == 0 {
		return nil
	}
	m.Log.Info("check cycle", "due_watches", len(watches))
	c := &cache{queries: map[flight.Query]*result{}, api: m.Flights, slots: make(chan struct{}, m.Workers)}
	jobs := make(chan store.Watch)
	var wg sync.WaitGroup
	for i := 0; i < m.Workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for w := range jobs {
				if err := m.check(ctx, c, w); err != nil {
					m.Log.Warn("watch check failed", "watch", w.ID, "error", err)
					if ctx.Err() == nil {
						_, e := m.Store.DB.ExecContext(ctx, "UPDATE watches SET next_check=unixepoch()+120 WHERE id=?1 AND active", w.ID)
						if e != nil {
							m.Log.Error("reschedule failed", "error", e)
						}
					}
				}
			}
		}()
	}
	defer wg.Wait()
	defer close(jobs)
	for _, w := range watches {
		select {
		case jobs <- w:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return nil
}

func (m Monitor) check(ctx context.Context, c *cache, w store.Watch) error {
	now := time.Now()
	today := now.In(time.FixedZone("MSK", 3*3600)).Format("2006-01-02")
	start := w.From
	if today > start {
		start = today
	}
	if start > w.To {
		_, err := m.Store.DB.ExecContext(ctx, "UPDATE watches SET active=false WHERE id=?1", w.ID)
		return err
	}
	first, _ := time.Parse("2006-01-02", start)
	last, _ := time.Parse("2006-01-02", w.To)
	month := time.Date(first.Year(), first.Month(), 1, 0, 0, 0, 0, time.UTC)
	best := map[string]flight.Ticket{}
	for !month.After(last) {
		tickets, err := c.search(ctx, flight.Query{Origin: w.Origin, Destination: w.Destination, Month: month.Format("2006-01"), Direct: w.Mode == "direct"})
		if err != nil {
			return err
		}
		for _, t := range tickets {
			if !Matches(w, t, now) {
				continue
			}
			date := t.Departure.Format("2006-01-02")
			if old, ok := best[date]; !ok || t.Price < old.Price {
				best[date] = t
			}
		}
		month = month.AddDate(0, 1, 0)
	}
	tx, err := m.Store.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var active bool
	if err = tx.QueryRowContext(ctx, "SELECT active FROM watches WHERE id=?1", w.ID).Scan(&active); err == sql.ErrNoRows {
		return nil
	} else if err != nil {
		return err
	}
	if !active {
		return nil
	}
	var alerts []flight.Ticket
	for date, t := range best {
		var prev int64
		var alert sql.NullInt64
		err = tx.QueryRowContext(ctx, "SELECT last_price,alert_price FROM prices WHERE watch_id=?1 AND departure=?2", w.ID, date).Scan(&prev, &alert)
		if err != nil && err != sql.ErrNoRows {
			return err
		}
		if ShouldAlert(t.Price, w.Target, m.MinDrop, alert) {
			alerts = append(alerts, t)
			alert = sql.NullInt64{Int64: t.Price, Valid: true}
		}
		if prev != t.Price {
			if _, err = tx.ExecContext(ctx, "INSERT INTO price_history(watch_id,departure,price) VALUES(?1,?2,?3)", w.ID, date, t.Price); err != nil {
				return err
			}
		}
		if _, err = tx.ExecContext(ctx, `INSERT INTO prices(watch_id,departure,last_price,alert_price) VALUES(?1,?2,?3,?4)
   ON CONFLICT(watch_id,departure) DO UPDATE SET last_price=excluded.last_price,alert_price=excluded.alert_price,checked_at=unixepoch()`, w.ID, date, t.Price, alert); err != nil {
			return err
		}
	}
	sort.Slice(alerts, func(i, j int) bool {
		if alerts[i].Price == alerts[j].Price {
			return alerts[i].Departure.Before(alerts[j].Departure)
		}
		return alerts[i].Price < alerts[j].Price
	})
	if len(alerts) > 0 {
		n := min(5, len(alerts))
		var b strings.Builder
		fmt.Fprintf(&b, "🔥 Билеты по поиску #%d\n%s → %s | цель %d ₽\n", w.ID, w.Origin, w.Destination, w.Target)
		for _, t := range alerts[:n] {
			fmt.Fprintf(&b, "\n%s — %d ₽\n%s · пересадок: %d\n%s\n", t.Departure.Format("02.01.2006 15:04"), t.Price, t.Airline, t.Transfers, t.URL(w.Origin, w.Destination))
		}
		if len(alerts) > n {
			fmt.Fprintf(&b, "\nЕщё %d подходящих дат (показаны 5 лучших).", len(alerts)-n)
		}
		b.WriteString("\nЦена из кеша Aviasales; проверь актуальность.")
		if err = store.Queue(ctx, tx, w.ChatID, b.String(), "", &w.ID); err != nil {
			return err
		}
	}
	if _, err = tx.ExecContext(ctx, "UPDATE watches SET next_check=unixepoch()+?2 WHERE id=?1", w.ID, int64(m.Interval.Seconds())); err != nil {
		return err
	}
	return tx.Commit()
}
