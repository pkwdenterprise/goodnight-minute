// Package sms sends texts through Twilio and checks that inbound webhooks
// really came from Twilio.
package sms

import (
	"context"
	"crypto/hmac"
	"crypto/sha1"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"time"
)

type Sender interface {
	// Send returns the provider's message ID. msgID is ours, and comes back on
	// delivery reports.
	Send(ctx context.Context, to, body, msgID string) (sid string, err error)
}

// ErrUnknown means the request may or may not have gone through. Callers must
// not retry, because a second text is worse than a missing one.
var ErrUnknown = errors.New("send outcome unknown")

// APIError is a definite refusal from the provider.
type APIError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Status  int    `json:"status"`
}

var private = regexp.MustCompile(`\+?\d[\d ().-]{6,}\d|\b[A-Z]{2}[0-9a-fA-F]{32}\b`)

// Reason is Twilio's explanation without phone numbers or account codes, so it
// is safe to log.
func (e *APIError) Reason() string {
	m := private.ReplaceAllStringFunc(e.Message, func(s string) string {
		if len(s) == 34 && s[0] >= 'A' {
			return s[:2] + "..."
		}
		return "[number]"
	})
	return m[:min(len(m), 400)]
}

func (e *APIError) Error() string { return fmt.Sprintf("twilio %d: %s", e.Code, e.Message) }

// OptedOut is Twilio's code for a number that has replied STOP.
const OptedOut = 21610

type Twilio struct {
	AccountSID, AuthToken string
	// From is a phone number (+1...) or a Messaging Service SID (MG...).
	From      string
	PublicURL string
	BaseURL   string // tests only
	Client    *http.Client
}

func (t *Twilio) Send(ctx context.Context, to, body, msgID string) (string, error) {
	base := t.BaseURL
	if base == "" {
		base = "https://api.twilio.com"
	}
	f := url.Values{"To": {to}, "Body": {body}}
	if strings.HasPrefix(t.From, "MG") {
		f.Set("MessagingServiceSid", t.From)
	} else {
		f.Set("From", t.From)
	}
	f.Set("StatusCallback", t.PublicURL+"/sms/status?m="+url.QueryEscape(msgID))
	// An evening text that is stuck in a queue should expire, not arrive at 2 AM.
	f.Set("ValidityPeriod", "1800")
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "POST",
		base+"/2010-04-01/Accounts/"+url.PathEscape(t.AccountSID)+"/Messages.json", strings.NewReader(f.Encode()))
	if err != nil {
		return "", err
	}
	req.SetBasicAuth(t.AccountSID, t.AuthToken)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	c := t.Client
	if c == nil {
		c = http.DefaultClient
	}
	res, err := c.Do(req)
	if err != nil {
		return "", ErrUnknown
	}
	defer res.Body.Close()
	if res.StatusCode >= 500 {
		return "", ErrUnknown
	}
	if res.StatusCode >= 300 {
		e := &APIError{Code: res.StatusCode}
		_ = json.NewDecoder(res.Body).Decode(e)
		return "", e
	}
	var ok struct {
		SID string `json:"sid"`
	}
	_ = json.NewDecoder(res.Body).Decode(&ok)
	return ok.SID, nil
}

// Signature computes X-Twilio-Signature for a form POST.
func Signature(token, fullURL string, form url.Values) string {
	keys := make([]string, 0, len(form))
	for k := range form {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	b.WriteString(fullURL)
	for _, k := range keys {
		for _, v := range form[k] {
			b.WriteString(k)
			b.WriteString(v)
		}
	}
	m := hmac.New(sha1.New, []byte(token))
	m.Write([]byte(b.String()))
	return base64.StdEncoding.EncodeToString(m.Sum(nil))
}

func Valid(token, fullURL string, form url.Values, got string) bool {
	return hmac.Equal([]byte(Signature(token, fullURL, form)), []byte(got))
}

// Normalize turns what people type into +1XXXXXXXXXX, or returns "".
func Normalize(s string) string {
	var d strings.Builder
	for _, r := range s {
		if r >= '0' && r <= '9' {
			d.WriteRune(r)
		}
	}
	n := strings.TrimPrefix(d.String(), "1")
	if len(n) != 10 || n[0] < '2' || n[3] < '2' {
		return ""
	}
	return "+1" + n
}
