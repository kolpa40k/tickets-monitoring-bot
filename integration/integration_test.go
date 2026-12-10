package integration

import (
	"context"
	"database/sql"
	"fmt"
	"io"
	"log/slog"
	"path/filepath"
	"testing"
	"time"

	"flightwatcher/internal/bot"
	"flightwatcher/internal/flight"
	"flightwatcher/internal/monitor"
	"flightwatcher/internal/store"
	"flightwatcher/internal/telegram"
)

type fakeFlights struct{ ticket flight.Ticket }

func (f *fakeFlights) Search(ctx context.Context, q flight.Query) ([]flight.Ticket, error) {
	return []flight.Ticket{f.ticket}, nil
}
func TestWizardMonitorAndPersistence(t *testing.T) {
	dsn := filepath.Join(t.TempDir(), "test.db")
	ctx := context.Background()
	s, err := store.Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer s.DB.Close()
	// Only a dedicated test database should be used. Unique IDs prevent collisions.
	chat := time.Now().UnixNano() % 100000000000
	defer s.DB.Exec("DELETE FROM watches WHERE chat_id=?1; ", chat)
	defer s.DB.Exec("DELETE FROM drafts WHERE chat_id=?1", chat)
	defer s.DB.Exec("DELETE FROM outbox WHERE chat_id=?1", chat)
	b := bot.Bot{Store: s, MaxWatches: 10}
	offset, err := s.Offset(ctx)
	if err != nil {
		t.Fatal(err)
	}
	text := func(id int64, v string) telegram.Update {
		m := &telegram.Message{Text: v}
		m.Chat.ID = chat
		m.From.ID = chat
		m.Chat.Type = "private"
		return telegram.Update{ID: id, Message: m}
	}
	tomorrow := time.Now().AddDate(0, 0, 1)
	date := tomorrow.Format("2006-01-02")
	updates := []string{"/new", "LED", "OVB", date, date, "С пересадкой", "8000"}
	for i, v := range updates {
		if err = b.Handle(ctx, text(offset+int64(i), v)); err != nil {
			t.Fatalf("step %d: %v", i, err)
		}
	}
	if err = b.Handle(ctx, text(offset+6, "8000")); err != nil {
		t.Fatal(err)
	}
	var id int64
	var mode string
	var target int64
	if err = s.DB.QueryRow("SELECT id,mode,target FROM watches WHERE chat_id=?1", chat).Scan(&id, &mode, &target); err != nil || mode != "transfer" || target != 8000 {
		t.Fatalf("watch %d mode %s target %d err %v", id, mode, target, err)
	}
	var count int
	if err = s.DB.QueryRow("SELECT count(*) FROM watches WHERE chat_id=?1", chat).Scan(&count); err != nil || count != 1 {
		t.Fatalf("duplicate subscription %d %v", count, err)
	}
	// Verify other chats cannot change this search.
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	ok, err := store.Change(ctx, tx, chat+1, id, "/delete")
	tx.Rollback()
	if ok || err != nil {
		t.Fatalf("ownership error %v %v", ok, err)
	}
	fake := &fakeFlights{flight.Ticket{Price: 7500, Departure: tomorrow, Transfers: 1, OriginAirport: "LED", DestinationAirport: "OVB", Airline: "SU"}}
	m := monitor.Monitor{Store: s, Flights: fake, Interval: 15 * time.Minute, MinDrop: 500, Workers: 2, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	run := func() {
		t.Helper()
		if _, err = s.DB.Exec("UPDATE watches SET next_check=unixepoch() WHERE id=?1", id); err != nil {
			t.Fatal(err)
		}
		if err = m.RunCycle(ctx); err != nil {
			t.Fatal(err)
		}
	}
	alerts := func(want int) {
		t.Helper()
		if err = s.DB.QueryRow("SELECT count(*) FROM outbox WHERE watch_id=?1", id).Scan(&count); err != nil || count != want {
			t.Fatalf("alerts %d want %d err %v", count, want, err)
		}
	}
	run()
	alerts(1)
	run()
	alerts(1)
	fake.ticket.Price = 7000
	run()
	alerts(2)
	if err = s.DB.QueryRow("SELECT count(*) FROM price_history WHERE watch_id=?1", id).Scan(&count); err != nil || count != 2 {
		t.Fatalf("history=%d %v", count, err)
	}
	// Reopen DB to verify history/dedup survives restart.
	reopened, err := store.Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.DB.Close()
	m.Store = reopened
	run()
	alerts(2)
	if err = b.Handle(ctx, text(offset+7, fmt.Sprintf("/pause %d", id))); err != nil {
		t.Fatal(err)
	}
	var active bool
	if err = s.DB.QueryRow("SELECT active FROM watches WHERE id=?1", id).Scan(&active); err != nil || active {
		t.Fatalf("pause %v %v", active, err)
	}
	alerts(0)
	if err = b.Handle(ctx, text(offset+8, fmt.Sprintf("/delete %d", id))); err != nil {
		t.Fatal(err)
	}
	if err = s.DB.QueryRow("SELECT id FROM watches WHERE id=?1", id).Scan(&id); err != sql.ErrNoRows {
		t.Fatalf("delete %v", err)
	}
}
