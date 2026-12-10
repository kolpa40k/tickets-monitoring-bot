package store

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	_ "modernc.org/sqlite"
)

type Store struct{ DB *sql.DB }

const schema = `
CREATE TABLE IF NOT EXISTS bot_offset (id integer PRIMARY KEY CHECK(id=1), next_offset bigint NOT NULL);
INSERT INTO bot_offset VALUES (1,0) ON CONFLICT DO NOTHING;
CREATE TABLE IF NOT EXISTS drafts (
 chat_id bigint PRIMARY KEY, step integer NOT NULL, origin text NOT NULL DEFAULT '', destination text NOT NULL DEFAULT '',
 date_from text NOT NULL DEFAULT '', date_to text NOT NULL DEFAULT '', mode text NOT NULL DEFAULT ''
);
CREATE TABLE IF NOT EXISTS watches (
 id INTEGER PRIMARY KEY AUTOINCREMENT, chat_id bigint NOT NULL, origin text NOT NULL, destination text NOT NULL,
 date_from text NOT NULL, date_to text NOT NULL, mode text NOT NULL CHECK(mode IN ('direct','transfer','any')),
 target bigint NOT NULL CHECK(target>0), active boolean NOT NULL DEFAULT true,
 next_check integer NOT NULL DEFAULT (unixepoch()), created_at integer NOT NULL DEFAULT (unixepoch()),
 CHECK(date_to>=date_from)
);
CREATE INDEX IF NOT EXISTS watches_due ON watches(next_check) WHERE active;
CREATE INDEX IF NOT EXISTS watches_chat ON watches(chat_id);
CREATE TABLE IF NOT EXISTS prices (
 watch_id bigint NOT NULL REFERENCES watches(id) ON DELETE CASCADE, departure text NOT NULL,
 last_price bigint NOT NULL, alert_price bigint, checked_at integer NOT NULL DEFAULT (unixepoch()),
 PRIMARY KEY(watch_id,departure)
);
CREATE TABLE IF NOT EXISTS price_history (
 watch_id bigint NOT NULL REFERENCES watches(id) ON DELETE CASCADE, departure text NOT NULL,
 price bigint NOT NULL, checked_at integer NOT NULL DEFAULT (unixepoch())
);
CREATE INDEX IF NOT EXISTS history_watch ON price_history(watch_id,departure);
CREATE TABLE IF NOT EXISTS outbox (
 id INTEGER PRIMARY KEY AUTOINCREMENT, chat_id bigint NOT NULL, text text NOT NULL, keyboard text NOT NULL DEFAULT '',
 watch_id bigint REFERENCES watches(id) ON DELETE CASCADE,
 attempts integer NOT NULL DEFAULT 0, next_try integer NOT NULL DEFAULT (unixepoch())
);
CREATE INDEX IF NOT EXISTS outbox_due ON outbox(next_try,id);
CREATE INDEX IF NOT EXISTS outbox_chat ON outbox(chat_id,id);
`

func Open(ctx context.Context, dsn string) (*Store, error) {
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	db.SetConnMaxLifetime(0)
	if err = db.PingContext(ctx); err != nil {
		db.Close()
		return nil, fmt.Errorf("database unavailable")
	}
	if _, err = db.ExecContext(ctx, "PRAGMA foreign_keys=ON; PRAGMA journal_mode=WAL; PRAGMA busy_timeout=5000;"); err != nil {
		db.Close()
		return nil, err
	}
	if _, err = db.ExecContext(ctx, schema); err != nil {
		db.Close()
		return nil, fmt.Errorf("schema: %w", err)
	}
	return &Store{db}, nil
}

type Draft struct {
	Step                                int
	Origin, Destination, From, To, Mode string
}
type Watch struct {
	ID, ChatID                          int64
	Origin, Destination, From, To, Mode string
	Target                              int64
	Active                              bool
}

const watchFields = "id,chat_id,origin,destination,date_from,date_to,mode,target,active"

func scanWatch(r interface{ Scan(...any) error }) (w Watch, err error) {
	err = r.Scan(&w.ID, &w.ChatID, &w.Origin, &w.Destination, &w.From, &w.To, &w.Mode, &w.Target, &w.Active)
	return
}
func (s *Store) Offset(ctx context.Context) (int64, error) {
	var n int64
	err := s.DB.QueryRowContext(ctx, "SELECT next_offset FROM bot_offset WHERE id=1").Scan(&n)
	return n, err
}
func DraftFor(ctx context.Context, tx *sql.Tx, chat int64) (Draft, error) {
	var d Draft
	err := tx.QueryRowContext(ctx, "SELECT step,origin,destination,date_from,date_to,mode FROM drafts WHERE chat_id=?1", chat).Scan(&d.Step, &d.Origin, &d.Destination, &d.From, &d.To, &d.Mode)
	return d, err
}
func SaveDraft(ctx context.Context, tx *sql.Tx, chat int64, d Draft) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO drafts(chat_id,step,origin,destination,date_from,date_to,mode) VALUES(?1,?2,?3,?4,?5,?6,?7)
 ON CONFLICT(chat_id) DO UPDATE SET step=excluded.step,origin=excluded.origin,destination=excluded.destination,date_from=excluded.date_from,date_to=excluded.date_to,mode=excluded.mode`, chat, d.Step, d.Origin, d.Destination, d.From, d.To, d.Mode)
	return err
}
func ClearDraft(ctx context.Context, tx *sql.Tx, chat int64) error {
	_, err := tx.ExecContext(ctx, "DELETE FROM drafts WHERE chat_id=?1", chat)
	return err
}
func NewWatch(ctx context.Context, tx *sql.Tx, chat int64, d Draft, target int64) (int64, error) {
	var id int64
	err := tx.QueryRowContext(ctx, `INSERT INTO watches(chat_id,origin,destination,date_from,date_to,mode,target) VALUES(?1,?2,?3,?4,?5,?6,?7) RETURNING id`, chat, d.Origin, d.Destination, d.From, d.To, d.Mode, target).Scan(&id)
	return id, err
}
func List(ctx context.Context, tx *sql.Tx, chat int64) ([]Watch, error) {
	rows, err := tx.QueryContext(ctx, "SELECT "+watchFields+" FROM watches WHERE chat_id=?1 ORDER BY id", chat)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []Watch
	for rows.Next() {
		w, err := scanWatch(rows)
		if err != nil {
			return nil, err
		}
		result = append(result, w)
	}
	return result, rows.Err()
}
func Change(ctx context.Context, tx *sql.Tx, chat, id int64, action string) (bool, error) {
	var q string
	switch action {
	case "/pause":
		q = "UPDATE watches SET active=false WHERE chat_id=?1 AND id=?2"
	case "/resume":
		q = "UPDATE watches SET active=true,next_check=unixepoch() WHERE chat_id=?1 AND id=?2 AND date_to >= date('now','+3 hours')"
	case "/delete":
		q = "DELETE FROM watches WHERE chat_id=?1 AND id=?2"
	default:
		return false, fmt.Errorf("bad action")
	}
	res, err := tx.ExecContext(ctx, q, chat, id)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	if action == "/pause" && n > 0 {
		_, err = tx.ExecContext(ctx, "DELETE FROM outbox WHERE watch_id=?1", id)
	}
	return n > 0, err
}
func Queue(ctx context.Context, tx *sql.Tx, chat int64, text, keyboard string, watchID *int64) error {
	_, err := tx.ExecContext(ctx, "INSERT INTO outbox(chat_id,text,keyboard,watch_id) VALUES(?1,?2,?3,?4)", chat, text, keyboard, watchID)
	return err
}
func (s *Store) Due(ctx context.Context) ([]Watch, error) {
	rows, err := s.DB.QueryContext(ctx, "SELECT "+watchFields+" FROM watches WHERE active AND next_check<=unixepoch() ORDER BY next_check,id LIMIT 200")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []Watch
	for rows.Next() {
		w, err := scanWatch(rows)
		if err != nil {
			return nil, err
		}
		result = append(result, w)
	}
	return result, rows.Err()
}

type Outgoing struct {
	ID, Chat       int64
	Text, Keyboard string
	Attempts       int
}

func (s *Store) NextMessage(ctx context.Context) (Outgoing, error) {
	var m Outgoing
	err := s.DB.QueryRowContext(ctx, "SELECT o.id,o.chat_id,o.text,o.keyboard,o.attempts FROM outbox o WHERE o.next_try<=unixepoch() AND NOT EXISTS (SELECT 1 FROM outbox earlier WHERE earlier.chat_id=o.chat_id AND earlier.id<o.id) ORDER BY o.id LIMIT 1").Scan(&m.ID, &m.Chat, &m.Text, &m.Keyboard, &m.Attempts)
	return m, err
}
func (s *Store) Done(ctx context.Context, id int64) error {
	_, err := s.DB.ExecContext(ctx, "DELETE FROM outbox WHERE id=?1", id)
	return err
}
func (s *Store) Retry(ctx context.Context, id int64, delay time.Duration) error {
	_, err := s.DB.ExecContext(ctx, "UPDATE outbox SET attempts=attempts+1,next_try=unixepoch()+?2 WHERE id=?1", id, int64(delay.Seconds()))
	return err
}
