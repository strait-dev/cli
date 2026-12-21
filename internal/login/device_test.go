package login_test

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/strait-dev/cli/internal/credentials"
	"github.com/strait-dev/cli/internal/login"
)

const secretKey = "strait_live_0123456789abcdefSECRET"

type fakeAPI struct {
	code    login.DeviceCode
	answers []error
	token   login.Token
	polls   int
}

func (f *fakeAPI) Start(context.Context) (login.DeviceCode, error) { return f.code, nil }

func (f *fakeAPI) Poll(context.Context, string) (login.Token, error) {
	i := f.polls
	f.polls++
	if i < len(f.answers) && f.answers[i] != nil {
		return login.Token{}, f.answers[i]
	}
	return f.token, nil
}

type clock struct {
	now    time.Time
	sleeps []time.Duration
}

func (c *clock) Now() time.Time { return c.now }

func (c *clock) Sleep(_ context.Context, d time.Duration) error {
	c.sleeps = append(c.sleeps, d)
	c.now = c.now.Add(d)
	return nil
}

func newFake(answers ...error) (*fakeAPI, *clock, login.Options, *bytes.Buffer) {
	out := &bytes.Buffer{}
	clk := &clock{now: time.Unix(1_700_000_000, 0)}
	api := &fakeAPI{
		code: login.DeviceCode{
			DeviceCode: "dc", UserCode: "ABCD2345", VerificationURL: "/cli/authorize",
			ExpiresIn: 900 * time.Second, Interval: 7 * time.Second,
		},
		answers: answers,
		token: login.Token{
			Key: credentials.NewKey(secretKey), ProjectID: "proj_1", Scopes: []string{"jobs:read", "runs:write"},
		},
	}
	opts := login.Options{
		Interactive: true, DashboardURL: "https://app.example.com/", Out: out, Now: clk.Now, Sleep: clk.Sleep,
	}
	return api, clk, opts, out
}

func TestDeviceFlowStoresKeyOnce(t *testing.T) {
	t.Parallel()
	api, _, opts, out := newFake(login.ErrPending, login.ErrPending)
	var opened []string
	opts.OpenBrowser = func(_ context.Context, u string) error { opened = append(opened, u); return nil }
	res, err := login.Run(context.Background(), api, opts)
	if err != nil {
		t.Fatal(err)
	}
	if res.Key.Reveal() != secretKey || res.ProjectID != "proj_1" {
		t.Fatalf("result = %+v", res)
	}
	if api.polls != 3 {
		t.Fatalf("polls = %d, want 3 (the key is fetched once, then polling stops)", api.polls)
	}
	wantURL := "https://app.example.com/cli/authorize"
	if len(opened) != 1 || opened[0] != wantURL {
		t.Fatalf("opened = %v", opened)
	}
	if !strings.Contains(out.String(), wantURL) || !strings.Contains(out.String(), "ABCD2345") {
		t.Fatalf("out = %q", out.String())
	}
	if strings.Contains(out.String(), secretKey) {
		t.Fatal("output leaks the key")
	}
}

func TestPollHonorsIntervalAndSlowDown(t *testing.T) {
	t.Parallel()
	api, clk, opts, _ := newFake(login.ErrPending, login.ErrSlowDown, login.ErrPending)
	if _, err := login.Run(context.Background(), api, opts); err != nil {
		t.Fatal(err)
	}
	want := []time.Duration{7 * time.Second, 7 * time.Second, 12 * time.Second, 12 * time.Second}
	if len(clk.sleeps) != len(want) {
		t.Fatalf("sleeps = %v", clk.sleeps)
	}
	for i := range want {
		if clk.sleeps[i] != want[i] {
			t.Fatalf("sleeps = %v, want %v", clk.sleeps, want)
		}
	}
}

func TestPollStopsAtExpiresIn(t *testing.T) {
	t.Parallel()
	api, clk, opts, _ := newFake()
	api.code.ExpiresIn = 20 * time.Second
	api.answers = []error{login.ErrPending, login.ErrPending, login.ErrPending, login.ErrPending}
	_, err := login.Run(context.Background(), api, opts)
	var le *login.Error
	if !errors.As(err, &le) || le.Code() != login.CodeExpired {
		t.Fatalf("err = %v", err)
	}
	if api.polls != 2 || len(clk.sleeps) != 3 {
		t.Fatalf("polls = %d, sleeps = %v", api.polls, clk.sleeps)
	}
}

func TestPollExpiredOrClaimed(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		answer   error
		wantCode string
	}{
		{"expired", login.ErrExpired, login.CodeExpired},
		{"claimed", login.ErrClaimed, login.CodeClaimed},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			api, _, opts, _ := newFake(login.ErrPending, tt.answer)
			_, err := login.Run(context.Background(), api, opts)
			var le *login.Error
			if !errors.As(err, &le) {
				t.Fatalf("err = %v", err)
			}
			if le.Code() != tt.wantCode || !strings.Contains(le.Hint(), "strait login") {
				t.Fatalf("code = %q, hint = %q", le.Code(), le.Hint())
			}
			if api.polls != 2 {
				t.Fatalf("polls = %d", api.polls)
			}
		})
	}
}

func TestNoKeyInCIExits4NoBrowser(t *testing.T) {
	t.Parallel()
	env := func(k string) string {
		if k == "CI" {
			return "true"
		}
		return ""
	}
	if login.Interactive(env, true, true) {
		t.Fatal("CI=true must not be interactive")
	}
	if login.Interactive(func(string) string { return "" }, true, false) {
		t.Fatal("no stdout terminal must not be interactive")
	}
	if !login.Interactive(func(string) string { return "" }, true, true) {
		t.Fatal("terminals and no CI must be interactive")
	}
	api, _, opts, _ := newFake()
	opts.Interactive = login.Interactive(env, true, true)
	browser := 0
	opts.OpenBrowser = func(context.Context, string) error { browser++; return nil }
	_, err := login.Run(context.Background(), api, opts)
	var le *login.Error
	if !errors.As(err, &le) {
		t.Fatalf("err = %v", err)
	}
	if le.ExitCode() != 4 || !strings.Contains(le.Error(), "STRAIT_API_KEY") || !strings.Contains(le.Hint(), "STRAIT_API_KEY") {
		t.Fatalf("exit = %d, err = %v, hint = %q", le.ExitCode(), err, le.Hint())
	}
	if browser != 0 || api.polls != 0 {
		t.Fatalf("browser = %d, polls = %d", browser, api.polls)
	}
}

func TestLoginPrintsPermissions(t *testing.T) {
	t.Parallel()
	api, _, opts, _ := newFake()
	exp := time.Unix(1_800_000_000, 0).UTC()
	api.token.ExpiresAt = &exp
	res, err := login.Run(context.Background(), api, opts)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(res.Scopes, ",") != "jobs:read,runs:write" {
		t.Fatalf("scopes = %v", res.Scopes)
	}
	if res.ExpiresAt == nil || !res.ExpiresAt.Equal(exp) {
		t.Fatalf("expiry = %v", res.ExpiresAt)
	}
}

func TestContextCancelStopsRun(t *testing.T) {
	t.Parallel()
	api, _, opts, _ := newFake()
	opts.Sleep = nil
	opts.Now = nil
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := login.Run(ctx, api, opts); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
}

func TestHTTPAdapter(t *testing.T) {
	t.Parallel()
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v2/device-codes", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			t.Error("start must send no key")
		}
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"device_code":"dc","user_code":"ABCD2345","verification_url":"/cli/authorize","expires_in":900,"interval":7}`))
	})
	mux.HandleFunc("POST /v2/device-codes/token", func(w http.ResponseWriter, r *http.Request) {
		body := new(bytes.Buffer)
		_, _ = body.ReadFrom(r.Body)
		if !strings.Contains(body.String(), `"grant_type":"device_code"`) {
			t.Errorf("body = %s", body)
		}
		switch {
		case strings.Contains(body.String(), `"pending"`):
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":"authorization_pending"}`))
		case strings.Contains(body.String(), `"expired"`):
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":"expired_token"}`))
		case strings.Contains(body.String(), `"claimed"`):
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":"token_already_exchanged"}`))
		case strings.Contains(body.String(), `"limited"`):
			w.WriteHeader(http.StatusTooManyRequests)
		case strings.Contains(body.String(), `"broken"`):
			w.WriteHeader(http.StatusInternalServerError)
		default:
			_, _ = w.Write([]byte(`{"api_key":"` + secretKey + `","project_id":"proj_1","scopes":["jobs:read"]}`))
		}
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	api := login.NewHTTP(srv.URL+"/", srv.Client())
	ctx := context.Background()
	dc, err := api.Start(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if dc.DeviceCode != "dc" || dc.UserCode != "ABCD2345" || dc.VerificationURL != "/cli/authorize" ||
		dc.ExpiresIn != 900*time.Second || dc.Interval != 7*time.Second {
		t.Fatalf("code = %+v", dc)
	}
	for _, tt := range []struct {
		code string
		want error
	}{
		{"pending", login.ErrPending},
		{"expired", login.ErrExpired},
		{"claimed", login.ErrClaimed},
		{"limited", login.ErrSlowDown},
	} {
		if _, err := api.Poll(ctx, tt.code); !errors.Is(err, tt.want) {
			t.Errorf("poll %s: err = %v, want %v", tt.code, err, tt.want)
		}
	}
	if _, err := api.Poll(ctx, "broken"); err == nil || errors.Is(err, login.ErrPending) {
		t.Errorf("a 500 must be a plain error, got %v", err)
	}
	tok, err := api.Poll(ctx, "ok")
	if err != nil {
		t.Fatal(err)
	}
	if tok.Key.Reveal() != secretKey || tok.ProjectID != "proj_1" || len(tok.Scopes) != 1 {
		t.Fatalf("token = %+v", tok)
	}
}
