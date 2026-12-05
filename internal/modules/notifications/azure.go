package notifications

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/pmrg-solution/pmrg-backend/internal/platform/config"
	"github.com/pmrg-solution/pmrg-backend/internal/platform/database/db"
)

const (
	defaultAzureTokenBaseURL = "https://login.microsoftonline.com"
	defaultAzureGraphBaseURL = "https://graph.microsoft.com"
	azureTokenRefreshMargin  = 60 * time.Second
	maxAzureResponseBytes    = 64 * 1024
)

type azureSender struct {
	cfg          config.SMTPConfig
	client       *http.Client
	tokenBaseURL string
	graphBaseURL string

	mu        sync.Mutex
	token     string
	expiresAt time.Time
}

func newAzureSender(cfg config.SMTPConfig) *azureSender {
	timeout := cfg.DeliveryTimeout
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	return &azureSender{
		cfg:          cfg,
		tokenBaseURL: defaultAzureTokenBaseURL,
		graphBaseURL: defaultAzureGraphBaseURL,
		client: &http.Client{
			Timeout: timeout,
			Transport: &http.Transport{
				TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12},
			},
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}
}

func (s *azureSender) Send(ctx context.Context, message db.ClaimEmailNotificationRow) smtpFailure {
	to, message, failure := prepareEmail(s.cfg, message)
	if failure.code != "" {
		return failure
	}
	token, reused, failure := s.accessToken(ctx)
	if failure.code != "" {
		return failure
	}
	status, failure := s.sendMail(ctx, token, to.Address, message)
	if status == http.StatusUnauthorized && reused {
		s.invalidateToken()
		token, _, failure = s.accessToken(ctx)
		if failure.code != "" {
			return failure
		}
		_, failure = s.sendMail(ctx, token, to.Address, message)
	}
	return failure
}

func (s *azureSender) accessToken(ctx context.Context) (string, bool, smtpFailure) {
	s.mu.Lock()
	if s.token != "" && time.Now().Add(azureTokenRefreshMargin).Before(s.expiresAt) {
		tok := s.token
		s.mu.Unlock()
		return tok, true, smtpFailure{}
	}
	s.mu.Unlock()

	form := url.Values{
		"client_id":     {s.cfg.AzureClientID},
		"client_secret": {s.cfg.AzureClientSecret},
		"scope":         {"https://graph.microsoft.com/.default"},
		"grant_type":    {"client_credentials"},
	}
	endpoint := strings.TrimRight(s.tokenBaseURL, "/") + "/" + url.PathEscape(s.cfg.AzureTenantID) + "/oauth2/v2.0/token"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return "", false, smtpFailure{code: "azure_token_failed", permanent: true}
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	resp, err := s.client.Do(req)
	if err != nil {
		return "", false, classifyAzureTransportError("token", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxAzureResponseBytes))
	if err != nil {
		return "", false, smtpFailure{code: "azure_token_failed"}
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", false, classifyAzureHTTPFailure("token", resp.StatusCode)
	}

	var parsed struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int64  `json:"expires_in"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil || strings.TrimSpace(parsed.AccessToken) == "" {
		return "", false, smtpFailure{code: "azure_token_invalid"}
	}
	ttl := time.Duration(parsed.ExpiresIn) * time.Second
	if ttl <= 0 {
		ttl = 5 * time.Minute
	}

	s.mu.Lock()
	s.token = parsed.AccessToken
	s.expiresAt = time.Now().Add(ttl)
	s.mu.Unlock()

	return parsed.AccessToken, false, smtpFailure{}
}

func (s *azureSender) invalidateToken() {
	s.mu.Lock()
	s.token = ""
	s.expiresAt = time.Time{}
	s.mu.Unlock()
}

func (s *azureSender) sendMail(ctx context.Context, token, recipient string, message db.ClaimEmailNotificationRow) (int, smtpFailure) {
	subject := strings.Join(strings.Fields(strings.NewReplacer("\r", " ", "\n", " ").Replace(message.Title)), " ")
	payload := struct {
		Message struct {
			Subject string `json:"subject"`
			Body    struct {
				ContentType string `json:"contentType"`
				Content     string `json:"content"`
			} `json:"body"`
			ToRecipients []struct {
				EmailAddress struct {
					Address string `json:"address"`
				} `json:"emailAddress"`
			} `json:"toRecipients"`
		} `json:"message"`
		SaveToSentItems bool `json:"saveToSentItems"`
	}{
		SaveToSentItems: true,
	}
	payload.Message.Subject = subject
	payload.Message.Body.ContentType = "HTML"
	payload.Message.Body.Content = renderEmailHTML(message)
	payload.Message.ToRecipients = make([]struct {
		EmailAddress struct {
			Address string `json:"address"`
		} `json:"emailAddress"`
	}, 1)
	payload.Message.ToRecipients[0].EmailAddress.Address = recipient

	raw, err := json.Marshal(payload)
	if err != nil {
		return 0, smtpFailure{code: "azure_send_failed", permanent: true}
	}

	endpoint := strings.TrimRight(s.graphBaseURL, "/") + "/v1.0/users/" + url.PathEscape(s.cfg.From.Address) + "/sendMail"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(raw))
	if err != nil {
		return 0, smtpFailure{code: "azure_send_failed", permanent: true}
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")

	resp, err := s.client.Do(req)
	if err != nil {
		return 0, classifyAzureTransportError("send", err)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxAzureResponseBytes))

	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return resp.StatusCode, smtpFailure{}
	}
	return resp.StatusCode, classifyAzureHTTPFailure("send", resp.StatusCode)
}

func classifyAzureTransportError(stage string, err error) smtpFailure {
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return smtpFailure{code: "azure_" + stage + "_timeout"}
	}
	return smtpFailure{code: "azure_" + stage + "_failed"}
}

func classifyAzureHTTPFailure(stage string, status int) smtpFailure {
	permanent := status >= 400 && status < 500 && status != http.StatusTooManyRequests
	return smtpFailure{code: "azure_" + stage + "_" + strconv.Itoa(status), permanent: permanent}
}
