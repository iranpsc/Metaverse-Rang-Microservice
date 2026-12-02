package handler

import (
	"html/template"
	"log"
	"mime"
	"net/http"
	"strconv"
	"strings"

	"google.golang.org/grpc/status"

	"metarang/auth-service/internal/lang"
)

// invalidOAuthStateError carries the failure type through the in-process auth client
// while preserving the status sent to gRPC callers.
type invalidOAuthStateError struct {
	status *status.Status
}

func (e *invalidOAuthStateError) Error() string              { return e.status.Err().Error() }
func (e *invalidOAuthStateError) GRPCStatus() *status.Status { return e.status }

func prefersHTML(r *http.Request) bool {
	var htmlQuality float64
	jsonQualities := [3]float64{-1, -1, -1} // any type, application wildcard, exact JSON
	for _, accept := range r.Header.Values("Accept") {
		for value := range strings.SplitSeq(accept, ",") {
			mediaType, params, err := mime.ParseMediaType(value)
			if err != nil {
				continue
			}
			quality := 1.0
			if q, ok := params["q"]; ok {
				quality, err = strconv.ParseFloat(q, 64)
				if err != nil || !(quality >= 0 && quality <= 1) {
					continue
				}
			}
			switch mediaType {
			case "text/html":
				htmlQuality = max(htmlQuality, quality)
			case "application/json":
				jsonQualities[2] = max(jsonQualities[2], quality)
			case "application/*":
				jsonQualities[1] = max(jsonQualities[1], quality)
			case "*/*":
				jsonQualities[0] = max(jsonQualities[0], quality)
			}
		}
	}
	if htmlQuality == 0 {
		return false
	}
	if jsonQualities[2] >= 0 {
		return htmlQuality > jsonQualities[2]
	}
	if jsonQualities[1] >= 0 {
		return htmlQuality >= jsonQualities[1]
	}
	return htmlQuality >= jsonQualities[0]
}

// OAuthRedirectHandler routes browser recovery through optional authentication so
// an existing browser session can return directly to the configured frontend.
func (h *HTTPAuthHandler) OAuthRedirectHandler(guest, optionalAuth func(http.Handler) http.Handler, frontendURL string) http.Handler {
	apiRedirect := guest(http.HandlerFunc(h.Redirect))
	browserRedirect := optionalAuth(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.redirectOAuth(w, r, true, frontendURL)
	}))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Query().Get("browser") == "1" {
			w.Header().Add("Vary", "Accept")
			if prefersHTML(r) {
				browserRedirect.ServeHTTP(w, r)
				return
			}
		}
		apiRedirect.ServeHTTP(w, r)
	})
}

func setOAuthRecoveryHeaders(w http.ResponseWriter) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
}

var oauthRecoveryPage = template.Must(template.New("oauth-recovery").Parse(`<!doctype html>
<html lang="{{.Locale}}" dir="{{.Direction}}">
<head>
  <meta charset="utf-8">
  <meta name="viewport" content="width=device-width, initial-scale=1">
  <title>{{.Title}}</title>
</head>
<body>
  <main>
    <h1>{{.Title}}</h1>
    <p>{{.Message}}</p>
    <form method="get" action="/api/auth/redirect">
      <input type="hidden" name="browser" value="1">
      <button type="submit">{{.Action}}</button>
    </form>
  </main>
</body>
</html>`))

func writeOAuthRecoveryPage(w http.ResponseWriter, locale string) {
	locale = lang.NormalizeLocale(locale)
	direction := "ltr"
	if locale == "fa" {
		direction = "rtl"
	}
	page := struct {
		Locale, Direction, Title, Message, Action string
	}{
		Locale:    locale,
		Direction: direction,
		Title:     lang.T(locale, "oauth_recovery.title"),
		Message:   lang.T(locale, "oauth_recovery.message"),
		Action:    lang.T(locale, "oauth_recovery.action"),
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusUnprocessableEntity)
	if err := oauthRecoveryPage.Execute(w, page); err != nil {
		log.Printf("write OAuth recovery page: %v", err)
	}
}
