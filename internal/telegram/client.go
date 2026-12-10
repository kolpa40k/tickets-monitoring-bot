package telegram

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"
)

type Message struct {
	Text string `json:"text"`
	Chat struct {
		ID   int64  `json:"id"`
		Type string `json:"type"`
	} `json:"chat"`
	From struct {
		ID int64 `json:"id"`
	} `json:"from"`
}
type Update struct {
	ID      int64    `json:"update_id"`
	Message *Message `json:"message"`
}
type Client struct {
	Token   string
	HTTP    *http.Client
	BaseURL string
}
type APIError struct {
	Code  int
	Retry time.Duration
}

func (e *APIError) Error() string { return fmt.Sprintf("Telegram API error %d", e.Code) }
func Permanent(err error) bool {
	var e *APIError
	return errors.As(err, &e) && (e.Code == 400 || e.Code == 403)
}
func RetryAfter(err error) time.Duration {
	var e *APIError
	if errors.As(err, &e) {
		return e.Retry
	}
	return 0
}

func (c Client) call(ctx context.Context, method string, payload any, out any) error {
	b, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	base := c.BaseURL
	if base == "" {
		base = "https://api.telegram.org"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/bot"+c.Token+"/"+method, bytes.NewReader(b))
	if err != nil {
		return fmt.Errorf("invalid Telegram request")
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := c.HTTP.Do(req)
	if err != nil {
		return fmt.Errorf("Telegram connection failed")
	}
	defer res.Body.Close()
	var r struct {
		OK         bool            `json:"ok"`
		ErrorCode  int             `json:"error_code"`
		Result     json.RawMessage `json:"result"`
		Parameters struct {
			RetryAfter int `json:"retry_after"`
		} `json:"parameters"`
	}
	if err = json.NewDecoder(io.LimitReader(res.Body, 4<<20)).Decode(&r); err != nil {
		return fmt.Errorf("invalid Telegram response HTTP %d", res.StatusCode)
	}
	if !r.OK || res.StatusCode != 200 {
		code := r.ErrorCode
		if code == 0 {
			code = res.StatusCode
		}
		return &APIError{code, time.Duration(r.Parameters.RetryAfter) * time.Second}
	}
	if out != nil {
		return json.Unmarshal(r.Result, out)
	}
	return nil
}
func (c Client) Poll(ctx context.Context, offset int64) ([]Update, error) {
	var updates []Update
	err := c.call(ctx, "getUpdates", map[string]any{"offset": offset, "timeout": 30, "allowed_updates": []string{"message"}, "limit": 100}, &updates)
	return updates, err
}
func (c Client) Send(ctx context.Context, chat int64, text string, keyboard string) error {
	p := map[string]any{"chat_id": chat, "text": text, "link_preview_options": map[string]bool{"is_disabled": true}}
	switch keyboard {
	case "mode":
		p["reply_markup"] = map[string]any{"keyboard": [][]string{{"Прямой", "С пересадкой", "Любой"}, {"Отмена"}}, "resize_keyboard": true, "one_time_keyboard": true}
	case "menu":
		p["reply_markup"] = map[string]any{"keyboard": [][]string{{"➕ Новый поиск", "📋 Мои поиски"}, {"❌ Отмена"}}, "resize_keyboard": true}
	case "remove":
		p["reply_markup"] = map[string]bool{"remove_keyboard": true}
	}
	return c.call(ctx, "sendMessage", p, nil)
}
