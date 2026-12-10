package telegram

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestSendAndPoll(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var p map[string]any
		if err := json.NewDecoder(r.Body).Decode(&p); err != nil {
			t.Error(err)
		}
		switch r.URL.Path {
		case "/botTEST/getUpdates":
			if p["offset"] != float64(42) {
				t.Error("offset")
			}
			w.Write([]byte(`{"ok":true,"result":[{"update_id":42,"message":{"text":"/new","from":{"id":123},"chat":{"id":123,"type":"private"}}}]}`))
		case "/botTEST/sendMessage":
			if p["chat_id"] != float64(123) || p["text"] != "Choose" || p["reply_markup"] == nil {
				t.Error("payload")
			}
			w.Write([]byte(`{"ok":true,"result":{"message_id":1}}`))
		default:
			t.Error("method")
			w.WriteHeader(404)
		}
	}))
	defer server.Close()
	c := Client{Token: "TEST", HTTP: server.Client(), BaseURL: server.URL}
	u, err := c.Poll(context.Background(), 42)
	if err != nil || len(u) != 1 || u[0].Message.Text != "/new" {
		t.Fatalf("bad updates %v, %v", u, err)
	}
	if err = c.Send(context.Background(), 123, "Choose", "mode"); err != nil {
		t.Fatal(err)
	}
}
func TestRetryAfter(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(429)
		w.Write([]byte(`{"ok":false,"error_code":429,"parameters":{"retry_after":10}}`))
	}))
	defer s.Close()
	c := Client{Token: "t", HTTP: s.Client(), BaseURL: s.URL}
	err := c.Send(context.Background(), 1, "t", "")
	if RetryAfter(err) != 10*time.Second || Permanent(err) {
		t.Fatal(err)
	}
}
