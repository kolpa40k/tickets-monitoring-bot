package bot

import "testing"

func TestInput(t *testing.T) {
	for _, s := range []string{"LED", " led ", "ovb"} {
		if _, ok := IATA(s); !ok {
			t.Errorf("rejected %s", s)
		}
	}
	for _, s := range []string{"ПУЛ", "AB", "A12", "1234"} {
		if _, ok := IATA(s); ok {
			t.Errorf("accepted %s", s)
		}
	}
	for _, s := range []string{"29.02.2028", "2028-02-29"} {
		if d, ok := Date(s); !ok || d != "2028-02-29" {
			t.Errorf("rejected %s", s)
		}
	}
	for _, s := range []string{"29.02.2027", "2028-13-01", "2028-02-31"} {
		if _, ok := Date(s); ok {
			t.Errorf("accepted %s", s)
		}
	}
}
