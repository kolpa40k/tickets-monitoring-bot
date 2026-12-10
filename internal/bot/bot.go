package bot

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"flightwatcher/internal/store"
	"flightwatcher/internal/telegram"
)

type Bot struct {
	Store      *store.Store
	Allowed    map[string]bool
	MaxWatches int
}

const help = "✈️ FlightWatcher — поиск билетов в одну сторону.\n/new — новый поиск\n/list — мои поиски\n/pause ID — приостановить\n/resume ID — возобновить\n/delete ID — удалить\n/cancel — отмена ввода\nЦены из кеша Aviasales, проверяйте их перед покупкой."

var msk = time.FixedZone("MSK", 3*3600)

func IATA(input string) (string, bool) {
	s := strings.ToUpper(strings.TrimSpace(input))
	if len(s) != 3 {
		return "", false
	}
	for _, r := range s {
		if r < 'A' || r > 'Z' {
			return "", false
		}
	}
	return s, true
}
func Date(input string) (string, bool) {
	for _, layout := range []string{"2006-01-02", "02.01.2006"} {
		if d, err := time.Parse(layout, strings.TrimSpace(input)); err == nil {
			return d.Format("2006-01-02"), true
		}
	}
	return "", false
}
func ModeLabel(mode string) string {
	switch mode {
	case "direct":
		return "Прямой"
	case "transfer":
		return "С пересадкой"
	default:
		return "Любой"
	}
}

func (b Bot) Handle(ctx context.Context, u telegram.Update) error {
	tx, err := b.Store.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var offset int64
	if err = tx.QueryRowContext(ctx, "SELECT next_offset FROM bot_offset WHERE id=1").Scan(&offset); err != nil {
		return err
	}
	if u.ID < offset {
		return nil
	}
	if m := u.Message; m != nil && m.Chat.Type == "private" && m.Chat.ID != 0 && m.From.ID == m.Chat.ID && m.Text != "" {
		if len(b.Allowed) == 0 || b.Allowed[strconv.FormatInt(m.From.ID, 10)] {
			if err = b.handleMessage(ctx, tx, m.Chat.ID, strings.TrimSpace(m.Text)); err != nil {
				return err
			}
		}
	}
	if _, err = tx.ExecContext(ctx, "UPDATE bot_offset SET next_offset=?1 WHERE id=1", u.ID+1); err != nil {
		return err
	}
	return tx.Commit()
}

func (b Bot) handleMessage(ctx context.Context, tx *sql.Tx, chat int64, input string) error {
	reply := func(text, keyboard string) error { return store.Queue(ctx, tx, chat, text, keyboard, nil) }
	parts := strings.Fields(input)
	if len(parts) == 0 {
		return nil
	}
	command := strings.ToLower(strings.SplitN(parts[0], "@", 2)[0])
	switch input {
	case "➕ Новый поиск":
		command = "/new"
	case "📋 Мои поиски":
		command = "/list"
	case "Отмена", "❌ Отмена":
		command = "/cancel"
	}
	switch command {
	case "/start", "/help":
		return reply(help, "menu")
	case "/new":
		ws, err := store.List(ctx, tx, chat)
		if err != nil {
			return err
		}
		if len(ws) >= b.MaxWatches {
			return reply("Лимит поисков достигнут. Удали ненужный через /delete ID.", "menu")
		}
		if err = store.SaveDraft(ctx, tx, chat, store.Draft{Step: 1}); err != nil {
			return err
		}
		return reply("1/6. Введи IATA-код аэропорта вылета (например LED).", "remove")
	case "/cancel":
		if err := store.ClearDraft(ctx, tx, chat); err != nil {
			return err
		}
		return reply("Ввод отменён.", "menu")
	case "/list":
		ws, err := store.List(ctx, tx, chat)
		if err != nil {
			return err
		}
		if len(ws) == 0 {
			return reply("Нет поисков. Нажми ➕ Новый поиск.", "menu")
		}
		var s strings.Builder
		s.WriteString("📋 Мои поиски:\n")
		today := time.Now().In(msk).Format("2006-01-02")
		for _, w := range ws {
			status := "⏸"
			if w.To < today {
				status = "⌛"
			} else if w.Active {
				status = "🟢"
			}
			fmt.Fprintf(&s, "\n%s #%d %s → %s\n%s — %s | %s | до %d ₽\n", status, w.ID, w.Origin, w.Destination, w.From, w.To, ModeLabel(w.Mode), w.Target)
		}
		s.WriteString("\n/pause ID · /resume ID · /delete ID")
		return reply(s.String(), "menu")
	case "/pause", "/resume", "/delete":
		if len(parts) != 2 {
			return reply("Формат: "+command+" ID. Посмотреть ID: /list.", "menu")
		}
		id, err := strconv.ParseInt(parts[1], 10, 64)
		if err != nil || id <= 0 {
			return reply("Некорректный ID.", "menu")
		}
		ok, err := store.Change(ctx, tx, chat, id, command)
		if err != nil {
			return err
		}
		if !ok {
			return reply("Поиск не найден или период уже истёк.", "menu")
		}
		return reply("✅ Готово. /list — актуальный список.", "menu")
	}
	if strings.HasPrefix(input, "/") {
		return reply("Неизвестная команда. /help — список команд.", "")
	}
	d, err := store.DraftFor(ctx, tx, chat)
	if errors.Is(err, sql.ErrNoRows) {
		return reply("Нажми ➕ Новый поиск или /new.", "menu")
	}
	if err != nil {
		return err
	}
	next := func(text, keyboard string) error {
		d.Step++
		if err := store.SaveDraft(ctx, tx, chat, d); err != nil {
			return err
		}
		return reply(text, keyboard)
	}
	switch d.Step {
	case 1:
		value, ok := IATA(input)
		if !ok {
			return reply("Нужен код из трёх латинских букв, например LED.", "")
		}
		d.Origin = value
		return next("2/6. Введи IATA-код аэропорта прилёта (например OVB).", "")
	case 2:
		value, ok := IATA(input)
		if !ok || value == d.Origin {
			return reply("Введи другой IATA-код из трёх латинских букв.", "")
		}
		d.Destination = value
		return next("3/6. Начальная дата вылета: ДД.ММ.ГГГГ или ГГГГ-ММ-ДД.", "")
	case 3:
		value, ok := Date(input)
		if !ok || value < time.Now().In(msk).Format("2006-01-02") {
			return reply("Введи корректную дату не раньше сегодняшней.", "")
		}
		d.From = value
		return next("4/6. Конечная дата вылета (включительно, диапазон до 366 дней).", "")
	case 4:
		value, ok := Date(input)
		from, _ := time.Parse("2006-01-02", d.From)
		to, _ := time.Parse("2006-01-02", value)
		if !ok || value < d.From || to.Sub(from) > 365*24*time.Hour {
			return reply("Конечная дата должна быть не раньше начальной и максимум через 365 дней.", "")
		}
		d.To = value
		return next("5/6. Выбери тип рейса.", "mode")
	case 5:
		switch strings.ToLower(input) {
		case "прямой", "direct":
			d.Mode = "direct"
		case "с пересадкой", "transfer":
			d.Mode = "transfer"
		case "любой", "any":
			d.Mode = "any"
		default:
			return reply("Выбери Прямой, С пересадкой или Любой.", "mode")
		}
		return next("6/6. Целевая цена в рублях за билет в одну сторону. Например: 8000.", "remove")
	case 6:
		n, err := strconv.ParseInt(strings.ReplaceAll(input, " ", ""), 10, 64)
		if err != nil || n <= 0 || n > 100000000 {
			return reply("Введи целую цену от 1 до 100000000 ₽.", "")
		}
		if d.To < time.Now().In(msk).Format("2006-01-02") {
			if err = store.ClearDraft(ctx, tx, chat); err != nil {
				return err
			}
			return reply("Диапазон уже истёк. Начни заново: /new.", "menu")
		}
		ws, err := store.List(ctx, tx, chat)
		if err != nil {
			return err
		}
		if len(ws) >= b.MaxWatches {
			return reply("Лимит поисков достигнут. Удали ненужный через /delete ID.", "menu")
		}
		id, err := store.NewWatch(ctx, tx, chat, d, n)
		if err != nil {
			return err
		}
		if err = store.ClearDraft(ctx, tx, chat); err != nil {
			return err
		}
		return reply(fmt.Sprintf("✅ Поиск #%d запущен!\n%s → %s\n%s — %s\nРейс: %s\nЦель: %d ₽\nПри подходящей цене сразу пришлю сообщение. /list — управление.", id, d.Origin, d.Destination, d.From, d.To, ModeLabel(d.Mode), n), "menu")
	default:
		return store.ClearDraft(ctx, tx, chat)
	}
}
