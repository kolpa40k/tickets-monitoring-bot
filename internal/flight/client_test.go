package flight

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestSearch(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if r.URL.Path != "/aviasales/v3/prices_for_dates" || q.Get("origin") != "LED" || q.Get("destination") != "OVB" || q.Get("departure_at") != "2027-01" || q.Get("direct") != "true" || q.Get("one_way") != "true" || r.Header.Get("X-Access-Token") != "test" {
			t.Error("unexpected request")
		}
		w.Write([]byte(`{"success":true,"currency":"rub","data":[{"price":7490,"airline":"SU","departure_at":"2027-01-15T15:30:00+03:00","transfers":0,"origin_airport":"LED","destination_airport":"OVB"}]}`))
	}))
	defer s.Close()
	c := Client{Token: "test", HTTP: s.Client(), BaseURL: s.URL}
	tickets, err := c.Search(context.Background(), Query{"LED", "OVB", "2027-01", true})
	if err != nil || len(tickets) != 1 || tickets[0].Price != 7490 {
		t.Fatalf("tickets=%v err=%v", tickets, err)
	}
}
