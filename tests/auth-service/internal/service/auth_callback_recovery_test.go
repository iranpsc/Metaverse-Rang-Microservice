package service_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"

	"metarang/auth-service/internal/handler"
	"metarang/auth-service/internal/middleware"
	"metarang/auth-service/internal/models"
	"metarang/auth-service/internal/repository"
	"metarang/auth-service/internal/service"
	sharedauth "metarang/shared/pkg/auth"
)

type recoveryTokenValidator struct{}

func (recoveryTokenValidator) ValidateToken(_ context.Context, token string) (*sharedauth.UserContext, error) {
	if token != "existing-session" {
		return nil, errors.New("invalid test token")
	}
	return &sharedauth.UserContext{UserID: 1}, nil
}

func TestOAuthCallbackRecoveryAfterDisconnect(t *testing.T) {
	redisServer := miniredis.RunT(t)
	redisClient := redis.NewClient(&redis.Options{Addr: redisServer.Addr()})
	t.Cleanup(func() { require.NoError(t, redisClient.Close()) })
	tokenExchangeStarted := make(chan struct{}, 1)
	sso := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/oauth/token":
			switch r.PostFormValue("code") {
			case "interrupted-code":
				w.WriteHeader(http.StatusOK)
				w.(http.Flusher).Flush()
				tokenExchangeStarted <- struct{}{}
				<-r.Context().Done()
			case "new-code":
				_, _ = io.WriteString(w, `{"access_token":"test-access","token_type":"Bearer","expires_in":3600}`)
			default:
				w.WriteHeader(http.StatusServiceUnavailable)
			}
		case r.Method == http.MethodGet && r.URL.Path == "/api/user":
			_, _ = io.WriteString(w, `{"name":"Test User","email":"test@example.com","code":"USER123"}`)
		default:
			w.WriteHeader(http.StatusNotImplemented)
		}
	}))
	t.Cleanup(sso.Close)
	users := &extendedFakeUserRepository{fakeUserRepository: newFakeUserRepository(nil)}
	users.findByEmailFunc = func(context.Context, string) (*models.User, error) {
		return &models.User{ID: 1}, nil
	}
	users.updateFunc = func(context.Context, *models.User) error { return nil }
	users.getSettingsFunc = func(context.Context, uint64) (*models.Settings, error) {
		return &models.Settings{AutomaticLogout: 55}, nil
	}
	const frontend = "https://frontend.example"
	cache := repository.NewCacheRepository(redisClient)
	auth := service.NewAuthService(users, newFakeTokenRepository(), cache,
		nil, nil, nil, sso.URL, "test-client", "test-secret", "https://app.example", frontend)
	server := handler.NewAuthHandler(auth, nil, nil, "en")
	clients := handler.NewLocalClients(server, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	authHTTP := handler.NewHTTPAuthHandler(clients, nil, "en")
	callbackFinished := make(chan struct{}, 1)
	mux := http.NewServeMux()
	validator := recoveryTokenValidator{}
	mux.Handle("/api/auth/redirect", authHTTP.OAuthRedirectHandler(middleware.GuestMiddleware(validator), middleware.OptionalAuthMiddleware(validator), frontend))
	mux.HandleFunc("/api/auth/callback", func(w http.ResponseWriter, r *http.Request) {
		authHTTP.Callback(w, r)
		if r.Context().Err() != nil {
			callbackFinished <- struct{}{}
		}
	})
	app := httptest.NewServer(mux)
	t.Cleanup(app.Close)
	client := app.Client()
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	client.Timeout = 5 * time.Second

	request := func(path, accept string) (*http.Response, string) {
		t.Helper()
		req, err := http.NewRequest(http.MethodGet, app.URL+path, nil)
		require.NoError(t, err)
		req.Header.Set("Accept", accept)
		resp, err := client.Do(req)
		require.NoError(t, err)
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		return resp, string(body)
	}
	callbackPath := func(state, code string) string {
		return "/api/auth/callback?" + url.Values{"state": {state}, "code": {code}}.Encode()
	}
	const browserAccept = "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8"
	resp, body := request("/api/auth/redirect?"+url.Values{"redirect_to": {frontend}}.Encode(), "application/json")
	require.Equal(t, http.StatusOK, resp.StatusCode)
	var login struct{ URL string }
	require.NoError(t, json.Unmarshal([]byte(body), &login))
	initialURL, err := url.Parse(login.URL)
	require.NoError(t, err)
	initialState := initialURL.Query().Get("state")
	require.NotEmpty(t, initialState)
	interruptedPath := callbackPath(initialState, "interrupted-code")

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, app.URL+interruptedPath, nil)
	require.NoError(t, err)
	req.Header.Set("Accept", browserAccept)
	firstResult := make(chan error, 1)
	go func() {
		response, err := client.Do(req)
		if response != nil {
			response.Body.Close()
		}
		firstResult <- err
	}()
	select {
	case <-tokenExchangeStarted:
	case <-ctx.Done():
		t.Fatal("callback did not reach the SSO token exchange")
	}
	cancel()
	require.ErrorIs(t, <-firstResult, context.Canceled)
	select {
	case <-callbackFinished:
	case <-time.After(5 * time.Second):
		t.Fatal("interrupted callback did not return")
	}

	recovery, body := request(interruptedPath, browserAccept)
	require.Equal(t, http.StatusUnprocessableEntity, recovery.StatusCode)
	require.Equal(t, "text/html; charset=utf-8", recovery.Header.Get("Content-Type"))
	require.Equal(t, "no-store", recovery.Header.Get("Cache-Control"))
	require.Equal(t, "no-referrer", recovery.Header.Get("Referrer-Policy"))
	require.Equal(t, "Accept", recovery.Header.Get("Vary"))
	require.Empty(t, recovery.Header.Get("Location"))
	require.Contains(t, body, "Sign in again")
	require.Contains(t, body, `action="/api/auth/redirect"`)
	require.Contains(t, body, `name="browser" value="1"`)
	require.NotContains(t, body, initialState)
	require.NotContains(t, body, "interrupted-code")

	resp, body = request(interruptedPath, "application/json")
	require.Equal(t, http.StatusUnprocessableEntity, resp.StatusCode)
	require.True(t, strings.HasPrefix(resp.Header.Get("Content-Type"), "application/json"))
	require.JSONEq(t, `{"message":"invalid state value: invalid state value: state not found or already consumed","errors":{}}`, body)

	fa := handler.NewHTTPAuthHandler(clients, nil, "fa")
	faReq := httptest.NewRequest(http.MethodGet, interruptedPath, nil)
	faReq.Header.Set("Accept", browserAccept)
	faResponse := httptest.NewRecorder()
	fa.Callback(faResponse, faReq)
	require.Equal(t, http.StatusUnprocessableEntity, faResponse.Code)
	require.Contains(t, faResponse.Body.String(), `lang="fa" dir="rtl"`)
	require.Contains(t, faResponse.Body.String(), "ورود دوباره")

	resp, _ = request("/api/auth/redirect?browser=1", "application/json")
	require.Equal(t, http.StatusOK, resp.StatusCode)
	require.Empty(t, resp.Header.Get("Location"))

	const restartPath = "/api/auth/redirect?browser=1"
	denied, body := request(restartPath+"&redirect_to=https%3A%2F%2Fother.example", browserAccept)
	require.Equal(t, http.StatusForbidden, denied.StatusCode)
	require.Empty(t, denied.Header.Get("Location"))
	require.JSONEq(t, `{"error":"unauthorized redirect"}`, body)
	restart, _ := request(restartPath, browserAccept)
	require.Equal(t, http.StatusFound, restart.StatusCode)
	require.Equal(t, "no-store", restart.Header.Get("Cache-Control"))
	newURL, err := restart.Location()
	require.NoError(t, err)
	require.Equal(t, sso.URL+"/oauth/authorize", newURL.Scheme+"://"+newURL.Host+newURL.Path)
	newState := newURL.Query().Get("state")
	require.NotEmpty(t, newState)
	require.NotEqual(t, initialState, newState)

	finished, _ := request(callbackPath(newState, "new-code"), browserAccept)
	require.Equal(t, http.StatusFound, finished.StatusCode)
	location, err := finished.Location()
	require.NoError(t, err)
	require.Equal(t, "frontend.example", location.Host)
	require.NotEmpty(t, location.Query().Get("token"))
	require.Equal(t, "no-referrer", finished.Header.Get("Referrer-Policy"))

	for _, accept := range []string{browserAccept, "application/json"} {
		signedInReq := httptest.NewRequest(http.MethodGet, restartPath, nil)
		signedInReq.Header.Set("Accept", accept)
		signedInReq.AddCookie(&http.Cookie{Name: "token", Value: "existing-session"})
		signedInResponse := httptest.NewRecorder()
		mux.ServeHTTP(signedInResponse, signedInReq)
		if accept == browserAccept {
			require.Equal(t, http.StatusFound, signedInResponse.Code)
			require.Equal(t, frontend, signedInResponse.Header().Get("Location"))
		} else {
			require.Equal(t, http.StatusForbidden, signedInResponse.Code)
		}
	}

	const legacyState = "legacy-state"
	require.NoError(t, cache.SetState(context.Background(), legacyState, time.Minute))
	require.NoError(t, cache.SetRedirectTo(context.Background(), legacyState, frontend, time.Minute))
	require.NoError(t, cache.SetBackURL(context.Background(), legacyState, "https://other.example", time.Minute))
	denied, body = request(callbackPath(legacyState, "other-error"), browserAccept)
	require.Equal(t, http.StatusForbidden, denied.StatusCode)
	require.Empty(t, denied.Header.Get("Location"))
	require.JSONEq(t, `{"error":"unauthorized redirect"}`, body)

	resp, _ = request(restartPath, browserAccept)
	require.Equal(t, http.StatusFound, resp.StatusCode)
	failedURL, err := resp.Location()
	require.NoError(t, err)
	resp, body = request(callbackPath(failedURL.Query().Get("state"), "other-error"), browserAccept)
	require.Equal(t, http.StatusInternalServerError, resp.StatusCode)
	require.NotContains(t, body, "Sign in again")
}
