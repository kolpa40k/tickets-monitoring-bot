package flight

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

type Ticket struct {
	Price              int64     `json:"price"`
	Airline            string    `json:"airline"`
	Departure          time.Time `json:"departure_at"`
	Transfers          int       `json:"transfers"`
	Link               string    `json:"link"`
	OriginAirport      string    `json:"origin_airport"`
	DestinationAirport string    `json:"destination_airport"`
}

type Query struct {
	Origin, Destination, Month string
	Direct                     bool
}
type Client struct {
	Token   string
	HTTP    *http.Client
	BaseURL string
}

func (c Client) Search(ctx context.Context, q Query) ([]Ticket, error) {
	params := url.Values{"origin": {q.Origin}, "destination": {q.Destination}, "departure_at": {q.Month}, "currency": {"rub"}, "market": {"ru"}, "one_way": {"true"}, "direct": {fmt.Sprint(q.Direct)}, "sorting": {"price"}, "limit": {"1000"}}
	base := c.BaseURL
	if base == "" {
		base = "https://api.travelpayouts.com"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/aviasales/v3/prices_for_dates?"+params.Encode(), nil)
	if err != nil {
		return nil, fmt.Errorf("invalid flight request")
	}
	req.Header.Set("X-Access-Token", c.Token)
	res, err := c.HTTP.Do(req)
	if err != nil {
		return nil, fmt.Errorf("flight API connection failed")
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return nil, fmt.Errorf("flight API HTTP %d", res.StatusCode)
	}
	var payload struct {
		Success  bool     `json:"success"`
		Data     []Ticket `json:"data"`
		Currency string   `json:"currency"`
	}
	if err = json.NewDecoder(io.LimitReader(res.Body, 8<<20)).Decode(&payload); err != nil {
		return nil, fmt.Errorf("invalid flight API response: %w", err)
	}
	if !payload.Success {
		return nil, fmt.Errorf("flight API rejected request")
	}
	if payload.Currency != "" && !strings.EqualFold(payload.Currency, "rub") {
		return nil, fmt.Errorf("unexpected currency")
	}
	return payload.Data, nil
}

func (t Ticket) URL(origin, destination string) string {
	if strings.HasPrefix(t.Link, "/search/") && len(t.Link) <= 450 {
		return "https://www.aviasales.ru" + t.Link
	}
	return "https://www.aviasales.ru/search/" + origin + t.Departure.Format("0201") + destination + "1"
}
