package serverurl

import "testing"

func TestParse(t *testing.T) {
	cases := []struct{ in, http, ws string }{
		{"host", "https://host", "wss://host/ws"},
		{"host:8080", "https://host:8080", "wss://host:8080/ws"},
		{"http://host", "http://host", "ws://host/ws"},
		{"http://host:9000/", "http://host:9000", "ws://host:9000/ws"},
		{"https://pumice.flask.moe/", "https://pumice.flask.moe", "wss://pumice.flask.moe/ws"},
		{"  https://host  ", "https://host", "wss://host/ws"},
	}
	for _, c := range cases {
		got, err := Parse(c.in)
		if err != nil {
			t.Fatalf("Parse(%q): %v", c.in, err)
		}
		if got.HTTP != c.http || got.WS != c.ws {
			t.Errorf("Parse(%q) = %+v, want http=%s ws=%s", c.in, got, c.http, c.ws)
		}
	}
}

func TestParseRejectsEmptyAndOtherSchemes(t *testing.T) {
	for _, in := range []string{"", "   ", "ftp://host", "https://"} {
		if _, err := Parse(in); err == nil {
			t.Errorf("Parse(%q) should fail", in)
		}
	}
}
