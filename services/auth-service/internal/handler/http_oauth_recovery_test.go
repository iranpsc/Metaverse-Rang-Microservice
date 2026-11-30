package handler

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestPrefersHTML(t *testing.T) {
	for _, test := range []struct {
		accept string
		want   bool
	}{
		{"", false},
		{"*/*", false},
		{"application/json", false},
		{"text/html;q=0, */*", false},
		{"text/html;q=0.5, application/json", false},
		{"application/*;q=1, text/html;q=0.1", false},
		{"*/*;q=1, text/html;q=0.1", false},
		{"text/html, application/json", false},
		{"text/html, */*", true},
		{"text/html, application/xhtml+xml, */*;q=0.8", true},
		{"application/json;q=0, application/*;q=1, text/html;q=0.2", true},
		{"application/*;q=0.1, */*;q=1, text/html;q=0.2", true},
	} {
		t.Run(test.accept, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodGet, "/", nil)
			r.Header.Set("Accept", test.accept)
			if got := prefersHTML(r); got != test.want {
				t.Fatalf("prefersHTML = %t, want %t", got, test.want)
			}
		})
	}
}
