package sms

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Verifier proves that someone can read texts sent to a number.
type Verifier interface {
	Start(ctx context.Context, to string) error
	Check(ctx context.Context, to, code string) (bool, error)
}

// Twilio's codes for things the person can fix.
const (
	Unapproved    = 21608 // the Twilio account can only text numbers it knows
	BadNumber     = 60200
	TooManyChecks = 60202
	TooManySends  = 60203
	Landline      = 60205
)

// Verify is Twilio Verify. Twilio makes, sends and checks the code, so this
// program never sees one until the person types it.
type Verify struct {
	// User and Password are an API key (SK...) and its secret, or the account
	// SID and auth token.
	User, Password string
	ServiceSID     string // VA...
	BaseURL        string // tests only
	Client         *http.Client
}

func (v *Verify) post(ctx context.Context, path string, f url.Values) (status string, err error) {
	base := v.BaseURL
	if base == "" {
		base = "https://verify.twilio.com"
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "POST", base+"/v2/Services/"+url.PathEscape(v.ServiceSID)+"/"+path, strings.NewReader(f.Encode()))
	if err != nil {
		return "", err
	}
	req.SetBasicAuth(v.User, v.Password)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	c := v.Client
	if c == nil {
		c = http.DefaultClient
	}
	res, err := c.Do(req)
	if err != nil {
		return "", ErrUnknown
	}
	defer res.Body.Close()
	if res.StatusCode >= 300 {
		e := &APIError{}
		_ = json.NewDecoder(res.Body).Decode(e)
		e.Status = res.StatusCode
		if e.Code == 0 {
			e.Code = res.StatusCode
		}
		if res.StatusCode == 404 && path == "VerificationCheck" {
			return "", errGone
		}
		return "", e
	}
	var ok struct {
		Status string `json:"status"`
	}
	if err := json.NewDecoder(res.Body).Decode(&ok); err != nil {
		return "", ErrUnknown
	}
	return ok.Status, nil
}

// errGone is Twilio's answer for a code that expired or was already used.
var errGone = errors.New("no code is waiting for this number")

func (v *Verify) Start(ctx context.Context, to string) error {
	_, err := v.post(ctx, "Verifications", url.Values{"To": {to}, "Channel": {"sms"}})
	return err
}

func (v *Verify) Check(ctx context.Context, to, code string) (bool, error) {
	s, err := v.post(ctx, "VerificationCheck", url.Values{"To": {to}, "Code": {code}})
	if errors.Is(err, errGone) {
		return false, nil
	}
	return s == "approved", err
}
