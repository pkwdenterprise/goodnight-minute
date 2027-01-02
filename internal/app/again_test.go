package app

import (
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"strings"
	"testing"
	"time"
)

// textRig has texting and codes, as once Twilio has approved the number.
func textRig(t *testing.T, start string) (*rig, *http.Client) {
	r := newRig(t, start)
	r.a.Dev = true
	r.a.Verify = DevCodes{r.ph}
	jar, _ := cookiejar.New(nil)
	return r, &http.Client{Jar: jar}
}

const testPhone = "+12125550123"

func textForm(r *rig) url.Values {
	return url.Values{"phone": {"(212) 555-0123"}, "evening": {"22:00"}, "tz": {"America/New_York"}, "src": {"reddit"}, "consent": {"1"},
		"proof": {r.a.proof(testPhone, r.a.Now().Add(time.Minute))}}
}

func TestRemindersByText(t *testing.T) {
	r, c := textRig(t, "2027-01-05 20:00")
	for field, v := range map[string]string{"consent": "", "proof": "1.x", "tz": "Mars/Base", "evening": "12:00", "phone": "555"} {
		f := textForm(r)
		f.Set(field, v)
		if code, b, _ := do(t, c, r, "/text", f); code != 422 {
			t.Fatal(field, code, b)
		}
	}
	if n := len(r.ph.Texts()); n != 0 {
		t.Fatal("texted someone who didn't finish", n)
	}
	if code, b, _ := do(t, c, r, "/text", textForm(r)); code != 200 || !strings.Contains(b, `"/on"`) {
		t.Fatal(code, b)
	}
	if _, b, _ := do(t, c, r, "/on", nil); !strings.Contains(b, "We just texted you") || strings.Contains(b, "test notification") {
		t.Fatal(b)
	}
	// Signing up twice changes the time, and never makes a second person.
	f := textForm(r)
	f.Set("evening", "21:30")
	do(t, c, r, "/text", f)
	ps, _ := r.a.St.Participants()
	if len(ps) != 1 || ps[0].Evening != "21:30" || ps[0].Source != "reddit" || ps[0].MorningOn {
		t.Fatal(ps)
	}
	before := len(r.ph.Texts())
	r.a.Forward(t.Context(), 20*time.Hour, false)
	got := r.ph.Texts()[before:]
	if len(got) != 1 { // no morning text, and no silent card by text
		t.Fatal(got)
	}
	if code, _, _ := do(t, c, r, got[0].Link[strings.Index(got[0].Link, "/n/"):], nil); code != 200 && code != 410 && code != 404 {
		t.Fatal(code)
	}
	r.a.Inbound(testPhone, "STOP", "")
	if code, b, _ := do(t, c, r, "/text", textForm(r)); code != 422 || !strings.Contains(b, "text START") {
		t.Fatal(code, b)
	}
}

func TestTextsFitInOneSegment(t *testing.T) {
	r, c := textRig(t, "2027-01-05 20:00")
	r.a.PublicURL = "https://goodnight.miratus.biz"
	do(t, c, r, "/text", textForm(r))
	r.a.Forward(t.Context(), 7*24*time.Hour, false)
	for _, x := range r.ph.Texts() {
		s := x.Before + x.Link + x.After
		if len(s) > 160 || strings.ContainsFunc(s, func(c rune) bool { return c > 126 }) {
			t.Error(len(s), s)
		}
		if !strings.Contains(s, "STOP") {
			t.Error("no way out:", s)
		}
	}
	if len(r.ph.Texts()) < 3 {
		t.Fatal(r.ph.Texts())
	}
}

func TestTextSignupWaitsForApproval(t *testing.T) {
	r, c := textRig(t, "2027-01-05 20:00")
	r.a.SMS = nil
	_, b, _ := do(t, c, r, "/text", nil)
	if !strings.Contains(b, "aren&#39;t open yet") || !strings.Contains(b, "Reply STOP to end") || !strings.Contains(b, "data-send disabled") {
		t.Fatal(b) // reviewers need to read it, nobody can use it
	}
	if code, _, _ := do(t, c, r, "/text", textForm(r)); code != 422 {
		t.Fatal(code)
	}
	if _, b, _ := do(t, c, r, "/tomorrow", nil); strings.Contains(b, "Text me") || !strings.Contains(b, "calendar") {
		t.Fatal(b)
	}
}

func TestCalendar(t *testing.T) {
	r, c := textRig(t, "2027-01-05 20:00")
	_, b, _ := do(t, c, r, "/minute.ics?at=22:15&on=2027-01-06", nil)
	for _, want := range []string{"DTSTART:20270106T221500\r\n", "RRULE:FREQ=DAILY;UNTIL=20270131T221500\r\n", "TRIGGER:PT0S\r\n", "/?src=calendar\r\n"} {
		if !strings.Contains(b, want) {
			t.Fatal(want, b)
		}
	}
	for _, l := range strings.Split(b, "\r\n") {
		if len(l) > 75 {
			t.Fatal("long line", l)
		}
	}
	// Half past midnight belongs to the night before, so the last one is on February 1.
	if _, b, _ := do(t, c, r, "/minute.ics?at=00:30&on=2027-01-07", nil); !strings.Contains(b, "UNTIL=20270201T003000") {
		t.Fatal(b)
	}
	for _, bad := range []string{"?at=12:00%0D%0AX:1&on=x", "?on=2031-01-01", ""} {
		if _, b, _ := do(t, c, r, "/minute.ics"+bad, nil); !strings.Contains(b, "DTSTART:20270106T220000\r\n") {
			t.Fatal(bad, b)
		}
	}
	r.ph.advance(40 * 24 * time.Hour)
	if code, _, _ := do(t, c, r, "/minute.ics", nil); code != 410 {
		t.Fatal(code)
	}
}
