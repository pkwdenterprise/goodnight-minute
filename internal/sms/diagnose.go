package sms

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
)

var (
	sidShape   = regexp.MustCompile(`^[A-Z]{2}[0-9a-f]{32}$`)
	tokenShape = regexp.MustCompile(`^[0-9a-f]{32}$`)
)

func (v *Verify) get(ctx context.Context, u string, out any) error {
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "GET", u, nil)
	if err != nil {
		return err
	}
	req.SetBasicAuth(v.User, v.Password)
	c := v.Client
	if c == nil {
		c = http.DefaultClient
	}
	res, err := c.Do(req)
	if err != nil {
		return ErrUnknown
	}
	defer res.Body.Close()
	if res.StatusCode >= 300 {
		e := &APIError{}
		_ = json.NewDecoder(res.Body).Decode(e)
		e.Status = res.StatusCode
		return e
	}
	return json.NewDecoder(res.Body).Decode(out)
}

func refusal(err error) string {
	if e, ok := err.(*APIError); ok {
		return fmt.Sprintf("HTTP %d, code %d: %s", e.Status, e.Code, e.Reason())
	}
	return "no answer"
}

// Diagnose tries the settings without texting anyone, and says what it found.
// It never repeats a value, only what is wrong with its shape.
func (v *Verify) Diagnose(ctx context.Context) (out []string) {
	say := func(f string, a ...any) { out = append(out, fmt.Sprintf(f, a...)) }
	token := strings.HasPrefix(v.User, "AC")
	if token {
		say("Login: account SID and auth token.")
	} else {
		say("Login: API key.")
	}
	if !sidShape.MatchString(v.User) {
		say("The login SID has the wrong shape. It should be 2 capital letters and 32 more characters, and this one is %d long.", len(v.User))
	}
	if token && !tokenShape.MatchString(v.Password) {
		say("The auth token has the wrong shape. It should be 32 characters, 0-9 and a-f, and this one is %d long.", len(v.Password))
	}
	if !token && len(v.Password) != 32 {
		say("The API secret should be 32 characters, and this one is %d.", len(v.Password))
	}
	if !sidShape.MatchString(v.ServiceSID) {
		say("The Verify Service SID has the wrong shape. It should be VA and 32 more characters, and this one is %d long.", len(v.ServiceSID))
	}
	base, api := "https://verify.twilio.com", "https://api.twilio.com"
	if v.BaseURL != "" {
		base, api = v.BaseURL, v.BaseURL
	}
	if token {
		var a struct{ Status, Type string }
		if err := v.get(ctx, api+"/2010-04-01/Accounts/"+url.PathEscape(v.User)+".json", &a); err != nil {
			say("Account: refused. %s", refusal(err))
		} else {
			say("Account: login accepted. Type %s, status %s.", a.Type, a.Status)
		}
	}
	var s struct {
		Name string `json:"friendly_name"`
		Len  int    `json:"code_length"`
	}
	err := v.get(ctx, base+"/v2/Services/"+url.PathEscape(v.ServiceSID), &s)
	if e, ok := err.(*APIError); ok && e.Status == 404 {
		say("Verify Service: not found in this account. Check that both come from the same Twilio account.")
	} else if err != nil {
		say("Verify Service: refused. %s", refusal(err))
	} else {
		say("Verify Service: found, named %q.", s.Name)
		if s.Len != 6 {
			say("Its codes are %d digits. Change that to 6 in Twilio, because signup expects 6.", s.Len)
		}
	}
	return
}
