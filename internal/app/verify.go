package app

import (
	"context"
	"crypto/hmac"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode"

	"goodnight/internal/pilot"
	"goodnight/internal/sms"
)

// Reminders need no name or number. People who want them on more than one
// device can add a number later; a code texted to it proves it is theirs.
// Reminders still go out as notifications.

const proofLife = 30 * time.Minute

// proof says that whoever holds it confirmed phone, so signup can finish later
// without asking Twilio twice.
func (a *App) proof(phone string, until time.Time) string {
	u := strconv.FormatInt(until.Unix(), 10)
	return u + "." + a.St.Sign("phone:"+phone+":"+u)
}

func (a *App) proven(phone, proof string) bool {
	u, _, _ := strings.Cut(proof, ".")
	n, err := strconv.ParseInt(u, 10, 64)
	if err != nil || phone == "" || a.Now().Unix() > n {
		return false
	}
	return hmac.Equal([]byte(a.proof(phone, time.Unix(n, 0))), []byte(proof))
}

// personName tidies a typed name, or returns "" if there isn't one.
func personName(s string) string {
	s = strings.Join(strings.Fields(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s)), " ")
	if len([]rune(s)) > 60 || !strings.ContainsFunc(s, unicode.IsLetter) {
		return ""
	}
	return s
}

func prettyPhone(p string) string {
	if len(p) != 12 {
		return p
	}
	return "(" + p[2:5] + ") " + p[5:8] + "-" + p[8:]
}

// codeError turns Twilio's refusal into something the person can act on, and
// counts it for the results page. It never logs the number.
func (a *App) codeError(err error) string {
	var e *sms.APIError
	if !errors.As(err, &e) {
		a.St.Count("twilio", "code no answer")
		return "We couldn't reach the texting service. Wait a minute and try again."
	}
	slog.Error("twilio verify", "code", e.Code, "http", e.Status, "reason", e.Reason())
	a.St.Count("twilio", "code error "+strconv.Itoa(e.Code))
	switch e.Code {
	case sms.BadNumber:
		return "That number can't get texts. Check it and try again."
	case sms.Unapproved:
		return "We can't text every number yet. Try again in a few days. Your reminders work without it."
	case sms.Landline:
		return "That looks like a landline. Enter a mobile number."
	case sms.TooManyChecks, sms.TooManySends:
		return "Too many tries for this number. Wait 10 minutes, then ask for a new code."
	}
	return "We couldn't text that number. Check it, or write to " + a.Support + "."
}

func (a *App) codeSend(w http.ResponseWriter, r *http.Request) {
	if a.Verify == nil {
		http.NotFound(w, r)
		return
	}
	now, phone := a.Now(), sms.Normalize(r.PostFormValue("phone"))
	if now.UTC().Format("2006-01-02") > pilot.AddDays(a.Pilot.End, 1) {
		answer(w, 422, "error", "The pilot has ended.")
		return
	}
	if phone == "" {
		answer(w, 422, "error", "Enter a 10-digit US mobile number.")
		return
	}
	// Each text costs money, and strangers could be sent codes they didn't ask for.
	byIP, byPhone := "sendip:"+a.clientIP(r), "sendto:"+phone
	if !a.St.Allow(byIP, 6, time.Hour, now) || !a.St.Allow(byPhone, 4, time.Hour, now) || !a.St.Allow("sends", 60, 24*time.Hour, now) {
		answer(w, 429, "error", "Too many codes for now. Try again in an hour.")
		return
	}
	if err := a.Verify.Start(r.Context(), phone); err != nil {
		// Our setup or Twilio is at fault, so nothing was sent. Don't use up their tries.
		var e *sms.APIError
		if errors.As(err, &e) && (e.Status == 401 || e.Status == 403 || e.Status >= 500) {
			a.St.Refund(byIP, now)
			a.St.Refund(byPhone, now)
			a.St.Refund("sends", now)
		}
		answer(w, 422, "error", a.codeError(err))
		return
	}
	a.St.Count("twilio", "code sent")
	answer(w, 200, "sent", prettyPhone(phone))
}

func (a *App) codeCheck(w http.ResponseWriter, r *http.Request) {
	if a.Verify == nil {
		http.NotFound(w, r)
		return
	}
	now, phone, code := a.Now(), sms.Normalize(r.PostFormValue("phone")), strings.TrimSpace(r.PostFormValue("code"))
	if phone == "" || len(code) != 6 || strings.Trim(code, "0123456789") != "" {
		answer(w, 422, "error", "The code is six digits.")
		return
	}
	if !a.St.Allow("tryip:"+a.clientIP(r), 20, time.Hour, now) || !a.St.Allow("tryto:"+phone, 12, time.Hour, now) {
		answer(w, 429, "error", "Too many tries for now. Try again in an hour.")
		return
	}
	ok, err := a.Verify.Check(r.Context(), phone, code)
	if err != nil {
		answer(w, 422, "error", a.codeError(err))
		return
	}
	if !ok {
		answer(w, 422, "error", "That code didn't match. Check it, or ask for a new one.")
		return
	}
	a.St.Count("twilio", "code confirmed")
	answer(w, 200, "proof", a.proof(phone, now.Add(proofLife)))
}

// testerRow is one person on the results page.
type testerRow struct {
	Name, Phone, Tel, Joined, Status, Last string
	Nights                                 int
}

func (a *App) testers(ps []pilot.Participant, nights map[string][]pilot.Night) (out []testerRow, err error) {
	people, err := a.St.People()
	if err != nil {
		return nil, err
	}
	for _, p := range ps {
		w, ok := people[p.ID]
		if !ok {
			continue
		}
		t := testerRow{Name: w.Name, Phone: prettyPhone(w.Phone), Tel: w.Phone, Status: string(p.Status), Joined: w.Confirmed.In(pilot.Loc(p.TZ)).Format("Jan 2")}
		for _, n := range nights[p.ID] {
			if !n.StartedAt.IsZero() {
				t.Nights++
				if d, err := time.Parse("2006-01-02", n.Date); err == nil {
					t.Last = d.Format("Jan 2")
				}
			}
		}
		out = append(out, t)
	}
	return
}

// DevCodes pretends to be Twilio Verify. The code shows up on the pretend phone.
type DevCodes struct{ Phone *Phone }

const devCode = "123456"

func (d DevCodes) Start(_ context.Context, to string) error {
	d.Phone.add(to, fmt.Sprintf("Your code is %s", devCode), false)
	return nil
}
func (d DevCodes) Check(_ context.Context, _, code string) (bool, error) { return code == devCode, nil }
