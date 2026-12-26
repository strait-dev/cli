package login

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/strait-dev/cli/internal/credentials"
)

const (
	startPath    = "/v2/device-codes"
	pollPath     = "/v2/device-codes/token"
	grantType    = "device_code"
	maxBodyBytes = 1 << 20

	wireAuthorizationPending = "authorization_pending"
	wireSlowDown             = "slow_down"
	wireExpiredToken         = "expired_token"
	wireAlreadyExchanged     = "token_already_exchanged"
)

type httpAPI struct {
	baseURL string
	client  *http.Client
}

// NewHTTP returns a DeviceAPI that talks to the /v2 device-code routes at
// baseURL. These routes need no key. A nil client uses a default http.Client.
func NewHTTP(baseURL string, client *http.Client) DeviceAPI {
	if client == nil {
		client = &http.Client{}
	}
	return &httpAPI{baseURL: strings.TrimRight(baseURL, "/"), client: client}
}

type startWire struct {
	DeviceCode      string `json:"device_code"`
	UserCode        string `json:"user_code"`
	VerificationURL string `json:"verification_url"`
	ExpiresIn       int    `json:"expires_in"`
	Interval        int    `json:"interval"`
}

type tokenWire struct {
	APIKey    string     `json:"api_key"`
	ProjectID string     `json:"project_id"`
	Scopes    []string   `json:"scopes"`
	ExpiresAt *time.Time `json:"expires_at"`
}

type errorWire struct {
	Error string `json:"error"`
}

// Start requests a device code.
func (a *httpAPI) Start(ctx context.Context) (DeviceCode, error) {
	status, body, err := a.post(ctx, startPath, nil)
	if err != nil {
		return DeviceCode{}, err
	}
	if status/100 != 2 {
		return DeviceCode{}, fmt.Errorf("request device code: server answered %d", status)
	}
	var w startWire
	if err := json.Unmarshal(body, &w); err != nil {
		return DeviceCode{}, fmt.Errorf("decode device code: %w", err)
	}
	if w.DeviceCode == "" || w.UserCode == "" {
		return DeviceCode{}, errors.New("decode device code: missing device_code or user_code")
	}
	return DeviceCode{
		DeviceCode:      w.DeviceCode,
		UserCode:        w.UserCode,
		VerificationURL: w.VerificationURL,
		ExpiresIn:       time.Duration(w.ExpiresIn) * time.Second,
		Interval:        time.Duration(w.Interval) * time.Second,
	}, nil
}

// Poll exchanges the device code for a key. It returns ErrPending, ErrSlowDown,
// ErrExpired or ErrClaimed while the exchange is not done.
func (a *httpAPI) Poll(ctx context.Context, deviceCode string) (Token, error) {
	req, err := json.Marshal(map[string]string{"device_code": deviceCode, "grant_type": grantType})
	if err != nil {
		return Token{}, fmt.Errorf("encode poll request: %w", err)
	}
	status, body, err := a.post(ctx, pollPath, req)
	if err != nil {
		return Token{}, err
	}
	switch status {
	case http.StatusOK:
		var w tokenWire
		if err := json.Unmarshal(body, &w); err != nil {
			return Token{}, fmt.Errorf("decode token: %w", err)
		}
		if w.APIKey == "" {
			return Token{}, errors.New("decode token: missing api_key")
		}
		return Token{
			Key:       credentials.NewKey(w.APIKey),
			ProjectID: w.ProjectID,
			Scopes:    w.Scopes,
			ExpiresAt: w.ExpiresAt,
		}, nil
	case http.StatusTooManyRequests:
		return Token{}, ErrSlowDown
	case http.StatusBadRequest:
		var e errorWire
		_ = json.Unmarshal(body, &e)
		switch e.Error {
		case wireAuthorizationPending:
			return Token{}, ErrPending
		case wireSlowDown:
			return Token{}, ErrSlowDown
		case wireExpiredToken:
			return Token{}, ErrExpired
		case wireAlreadyExchanged:
			return Token{}, ErrClaimed
		}
	}
	return Token{}, fmt.Errorf("poll device code: server answered %d", status)
}

// post sends payload as JSON, or no body when payload is nil, and returns the status and the body of the answer.
func (a *httpAPI) post(ctx context.Context, path string, payload []byte) (status int, body []byte, err error) {
	var rd io.Reader
	if payload != nil {
		rd = bytes.NewReader(payload)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, a.baseURL+path, rd)
	if err != nil {
		return 0, nil, fmt.Errorf("build request: %w", err)
	}
	req.Header.Set("Accept", "application/json")
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := a.client.Do(req)
	if err != nil {
		return 0, nil, fmt.Errorf("call %s: %w", path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err = io.ReadAll(io.LimitReader(resp.Body, maxBodyBytes))
	if err != nil {
		return 0, nil, fmt.Errorf("read %s response: %w", path, err)
	}
	return resp.StatusCode, body, nil
}
