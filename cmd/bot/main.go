package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"github.com/gofrs/flock"
	"github.com/joho/godotenv"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"sort"
	"strconv"
	"sync"
	"syscall"
	"time"

	"flightwatcher/internal/bot"
	"flightwatcher/internal/config"
	"flightwatcher/internal/flight"
	"flightwatcher/internal/monitor"
	"flightwatcher/internal/store"
	"flightwatcher/internal/telegram"
)

func require(key string) (string, error) {
	v := os.Getenv(key)
	if v == "" {
		return "", fmt.Errorf("missing %s", key)
	}
	return v, nil
}
func number(key, fallback string, min, max int64) (int64, error) {
	n, err := strconv.ParseInt(config.Value(key, fallback), 10, 64)
	if err != nil || n < min || n > max {
		return 0, fmt.Errorf("invalid %s (range %d..%d)", key, min, max)
	}
	return n, nil
}
func sleep(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}
func poll(ctx context.Context, s *store.Store, t telegram.Client, b bot.Bot, log *slog.Logger) {
	backoff := time.Second
	for ctx.Err() == nil {
		offset, err := s.Offset(ctx)
		if err != nil {
			log.Warn("read update offset failed", "error", err)
			sleep(ctx, 3*time.Second)
			continue
		}
		updates, err := t.Poll(ctx, offset)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			log.Warn("poll failed", "error", err)
			delay := max(backoff, telegram.RetryAfter(err))
			sleep(ctx, delay)
			backoff = min(backoff*2, time.Minute)
			continue
		}
		backoff = time.Second
		sort.Slice(updates, func(i, j int) bool { return updates[i].ID < updates[j].ID })
		for _, u := range updates {
			if err = b.Handle(ctx, u); err != nil {
				log.Warn("process update failed", "update", u.ID, "error", err)
				sleep(ctx, 2*time.Second)
				break
			}
		}
	}
}
func deliver(ctx context.Context, s *store.Store, t telegram.Client, log *slog.Logger) {
	for ctx.Err() == nil {
		m, err := s.NextMessage(ctx)
		if errors.Is(err, sql.ErrNoRows) {
			sleep(ctx, 500*time.Millisecond)
			continue
		}
		if err != nil {
			log.Warn("outbox read failed", "error", err)
			sleep(ctx, 2*time.Second)
			continue
		}
		err = t.Send(ctx, m.Chat, m.Text, m.Keyboard)
		if ctx.Err() != nil {
			return
		}
		if err == nil || telegram.Permanent(err) {
			if err != nil {
				log.Warn("Telegram permanently rejected message", "message_id", m.ID, "error", err)
			}
			if err = s.Done(ctx, m.ID); err != nil {
				log.Error("outbox acknowledgement failed", "error", err)
				sleep(ctx, 2*time.Second)
			}
		} else {
			retryAfter := telegram.RetryAfter(err)
			delay := max(retryAfter, time.Duration(1<<min(m.Attempts+1, 10))*time.Second)
			log.Warn("delivery retry", "message_id", m.ID, "delay", delay.String(), "error", err)
			if err = s.Retry(ctx, m.ID, delay); err != nil {
				log.Error("outbox retry failed", "error", err)
				sleep(ctx, 2*time.Second)
			}
			wait := min(delay, time.Second)
			if retryAfter > 0 {
				wait = retryAfter
			}
			if !sleep(ctx, wait) {
				return
			}
		}
		// Conservative per-bot throughput limit.
		sleep(ctx, 100*time.Millisecond)
	}
}
func run(ctx context.Context, log *slog.Logger) error {
	tgToken, err := require("TELEGRAM_BOT_TOKEN")
	if err != nil {
		return err
	}
	flightToken, err := require("TRAVELPAYOUTS_TOKEN")
	if err != nil {
		return err
	}
	interval, err := time.ParseDuration(config.Value("CHECK_INTERVAL", "15m"))
	if err != nil || interval < time.Minute || interval > 24*time.Hour {
		return fmt.Errorf("CHECK_INTERVAL must be between 1m and 24h")
	}
	drop, err := number("MIN_DROP", "500", 1, 100000000)
	if err != nil {
		return err
	}
	workers, err := number("WORKERS", "4", 1, 10)
	if err != nil {
		return err
	}
	maxWatches, err := number("MAX_WATCHES_PER_USER", "10", 1, 20)
	if err != nil {
		return err
	}
	tgHTTP, err := config.HTTPClient(os.Getenv("TELEGRAM_PROXY_URL"), 50*time.Second)
	if err != nil {
		return fmt.Errorf("TELEGRAM_PROXY_URL: %w", err)
	}
	flHTTP, err := config.HTTPClient(os.Getenv("FLIGHT_PROXY_URL"), 30*time.Second)
	if err != nil {
		return fmt.Errorf("FLIGHT_PROXY_URL: %w", err)
	}
	defer tgHTTP.CloseIdleConnections()
	defer flHTTP.CloseIdleConnections()
	dbPath, err := filepath.Abs(config.Value("DB_PATH", "data/flightwatcher.db"))
	if err != nil {
		return err
	}
	if err = os.MkdirAll(filepath.Dir(dbPath), 0700); err != nil {
		return err
	}
	lock := flock.New(dbPath + ".lock")
	locked, err := lock.TryLock()
	if err != nil {
		return fmt.Errorf("database lock failed: %w", err)
	}
	if !locked {
		return fmt.Errorf("another bot is already using this database")
	}
	defer lock.Unlock()
	s, err := store.Open(ctx, dbPath)
	if err != nil {
		return err
	}
	defer s.DB.Close()
	t := telegram.Client{Token: tgToken, HTTP: tgHTTP}
	b := bot.Bot{Store: s, Allowed: config.AllowList(os.Getenv("ALLOWED_USER_IDS")), MaxWatches: int(maxWatches)}
	m := monitor.Monitor{Store: s, Flights: flight.Client{Token: flightToken, HTTP: flHTTP}, Interval: interval, MinDrop: drop, Workers: int(workers), Log: log}
	log.Info("bot started", "telegram_proxy", os.Getenv("TELEGRAM_PROXY_URL") != "", "flight_proxy", os.Getenv("FLIGHT_PROXY_URL") != "", "interval", interval.String(), "workers", workers)
	var wg sync.WaitGroup
	wg.Add(3)
	go func() { defer wg.Done(); poll(ctx, s, t, b, log) }()
	go func() { defer wg.Done(); deliver(ctx, s, t, log) }()
	go func() {
		defer wg.Done()
		for ctx.Err() == nil {
			if err := m.RunCycle(ctx); err != nil && ctx.Err() == nil {
				log.Warn("scheduler failed", "error", err)
			}
			sleep(ctx, 5*time.Second)
		}
	}()
	wg.Wait()
	return nil
}
func main() {
	log := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	if err := godotenv.Load(); err != nil && !errors.Is(err, os.ErrNotExist) {
		log.Error("invalid .env configuration")
		os.Exit(1)
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	if err := run(ctx, log); err != nil && !errors.Is(err, context.Canceled) {
		log.Error("startup failed", "error", err)
		os.Exit(1)
	}
}
