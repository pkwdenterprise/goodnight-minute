package app

import (
	"bytes"
	"context"
	"database/sql"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"goodnight/internal/pilot"
	"goodnight/internal/sms"
	"goodnight/internal/store"
)

const phone = "+12125550123"

type rig struct {
	t   *testing.T
	a   *App
	ph  *Phone
	srv *httptest.Server
	dir string
}

func newRig(t *testing.T, start string) *rig {
	t.Helper()
	dir := t.TempDir()
	var st *store.Store
	var err error
	if dsn := os.Getenv("TEST_DATABASE_URL"); dsn != "" {
		// Each test starts from nothing, so only ever point this at a scratch database.
		raw, e := sql.Open("postgres", dsn)
		if e != nil {
			t.Fatal(e)
		}
		if _, e = raw.Exec(`DROP SCHEMA IF EXISTS vault CASCADE; DROP TABLE IF EXISTS participants, nights, tokens, messages, counts, limits, seen, cleared, overnight, daily`); e != nil {
			t.Fatal(e)
		}
		raw.Close()
		st, err = store.OpenPostgres(dsn, make([]byte, 32))
	} else {
		st, err = store.Open(dir, make([]byte, 32))
	}
	if err != nil {
		t.Fatal(err)
	}
	a := New(Options{Pilot: pilot.Config{Start: "2027-01-01", End: "2027-01-31", EnrollClose: "2027-01-24", PurgeOn: "2027-03-01", Cap: 10},
		PublicURL: "https://gnm.test", Operator: "Op", Support: "s@example.com", Number: "(555) 010-0199", Price: "$9.99",
		AuthToken: "tok", AdminPass: "secret"}, st, nil)
	at, err := time.ParseInLocation("2006-01-02 15:04", start, pilot.Loc("America/New_York"))
	if err != nil {
		t.Fatal(err)
	}
	ph := NewPhone(at)
	a.UseDevPhone(ph)
	srv := httptest.NewServer(a.Handler())
	t.Cleanup(func() { srv.Close(); st.Close() })
	return &rig{t, a, ph, srv, dir}
}

func form() url.Values {
	return url.Values{"phone": {"(212) 555-0123"}, "tz": {"America/New_York"}, "evening": {"22:00"}, "quiet_start": {"23:00"},
		"quiet_end": {"07:00"}, "phone_down": {"22:00"}, "overrun": {"5"}, "baseline": {"1"}, "ritual": {"read two pages"},
		"path": {""}, "themes": {"breathing", "tomorrow"}, "morning_on": {"1"}, "morning": {"08:00"}, "adult": {"1"}, "consent": {"1"}, "src": {"linkedin"}}
}

func (r *rig) post(path string, f url.Values) (int, string) {
	r.t.Helper()
	res, err := http.PostForm(r.srv.URL+path, f)
	if err != nil {
		r.t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(b)
}

func (r *rig) get(path string) (int, string) {
	r.t.Helper()
	res, err := http.Get(r.srv.URL + path)
	if err != nil {
		r.t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(b)
}

func (r *rig) join(f url.Values) {
	r.t.Helper()
	if c, b := r.post("/join", f); c != 200 || !strings.Contains(b, "Check your texts") {
		r.t.Fatal(c, b)
	}
}

func (r *rig) start() {
	r.t.Helper()
	r.join(form())
	if out := r.a.Inbound(phone, "Yes", ""); !strings.Contains(out, "You're in") {
		r.t.Fatal(out)
	}
}

func (r *rig) person() pilot.Participant {
	r.t.Helper()
	id, err := r.a.St.IDByPhone(phone)
	if err != nil {
		r.t.Fatal(err)
	}
	p, err := r.a.St.Participant(id)
	if err != nil {
		r.t.Fatal(err)
	}
	return p
}

// until runs the clock to a New York time and returns the texts sent on the way.
func (r *rig) until(at string) []DevText {
	r.t.Helper()
	end, err := time.ParseInLocation("2006-01-02 15:04", at, pilot.Loc("America/New_York"))
	if err != nil {
		r.t.Fatal(err)
	}
	n := len(r.ph.Texts())
	r.a.Forward(context.Background(), end.Sub(r.ph.Now()), false)
	return r.ph.Texts()[n:]
}

var tokRE = regexp.MustCompile(`/n/[a-z0-9]+`)

func days(ts []DevText) (out []string) {
	for _, t := range ts {
		out = append(out, t.At.In(pilot.Loc("America/New_York")).Format("01-02 15"))
	}
	return
}

func eq(t *testing.T, got, want []string) {
	t.Helper()
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("got  %v\nwant %v", got, want)
	}
}

func TestIgnoredInvitations(t *testing.T) {
	r := newRig(t, "2027-01-02 12:00")
	f := form()
	f.Del("morning_on")
	r.join(f)
	r.a.Inbound(phone, "YES", "")
	got := r.until("2027-01-31 23:59")
	// Two ignored, three quiet days, one gentle, then silence for good.
	eq(t, days(got), []string{"01-02 22", "01-03 22", "01-07 22"})
	if !strings.Contains(got[2].Body, "we'll stay quiet") {
		t.Fatal(got[2].Body)
	}
	if s := r.person().Status; s != pilot.Waiting {
		t.Fatal(s)
	}
}

func TestResumeAfterWaiting(t *testing.T) {
	r := newRig(t, "2027-01-02 12:00")
	r.start()
	r.until("2027-01-15 12:00")
	r.a.Inbound(phone, "resume", "")
	got := r.until("2027-01-16 07:00")
	eq(t, days(got), []string{"01-15 22"})
}

func TestEngagedPersonHearsEveryNightAndOneMorning(t *testing.T) {
	r := newRig(t, "2027-01-02 12:00")
	r.start()
	for d := 2; d <= 4; d++ {
		day := time.Date(2027, 1, d, 0, 0, 0, 0, time.UTC).Format("2006-01-02")
		got := r.until(day + " 22:30")
		if len(got) != 1 {
			t.Fatal(day, days(got))
		}
		link := tokRE.FindString(got[0].Link)
		c, b := r.post(link, url.Values{"action": {"start"}, "path": {"mine"}, "ritual": {"own"}, "ritual_own": {"water <b>plants</b>"}})
		if c != 200 || !strings.Contains(b, "water &lt;b&gt;plants") {
			t.Fatal(c, b)
		}
		next := time.Date(2027, 1, d+1, 0, 0, 0, 0, time.UTC).Format("2006-01-02")
		got = r.until(next + " 08:30")
		if len(got) != 1 || !strings.Contains(got[0].Body, "How did last night go") {
			t.Fatal(days(got))
		}
		if d == 2 {
			if out := r.a.Inbound(phone, "1", ""); out != "Thanks, saved." {
				t.Fatal(out)
			}
		} else {
			r.post(tokRE.FindString(got[0].Link)+"/morning", url.Values{"phone_down": {"yes"}, "tried": {"yes"}, "felt": {"better"}})
		}
	}
	rep, err := r.a.Report()
	if err != nil {
		t.Fatal(err)
	}
	if rep.FirstUse != 1 || rep.Repeat != 1 || rep.Down["yes"] != 3 || rep.Felt[0].Better != 2 {
		t.Fatalf("%+v", rep)
	}
}

func TestStopBeatsEverything(t *testing.T) {
	for _, w := range []string{"STOP", " stop. ", "Unsubscribe", "stop please"} {
		r := newRig(t, "2027-01-02 12:00")
		r.start()
		r.until("2027-01-02 22:30")
		if out := r.a.Inbound(phone, w, ""); out != "" {
			t.Fatal(out)
		}
		if got := r.until("2027-01-20 12:00"); len(got) != 0 {
			t.Fatal(w, days(got))
		}
		// Signing up again on the web must not undo a STOP.
		r.join(form())
		if n := len(r.ph.Texts()); n != 2 {
			t.Fatal("texted after STOP", n)
		}
		if r.person().Status != pilot.Stopped {
			t.Fatal("STOP undone")
		}
	}
}

func TestPauseThreeNights(t *testing.T) {
	r := newRig(t, "2027-01-02 12:00")
	f := form()
	f.Del("morning_on")
	r.join(f)
	r.a.Inbound(phone, "YES", "")
	got := r.until("2027-01-02 22:30")
	if c, b := r.post(tokRE.FindString(got[0].Link), url.Values{"action": {"pause"}}); c != 200 || !strings.Contains(b, "January 6") {
		t.Fatal(c, b)
	}
	eq(t, days(r.until("2027-01-06 23:00")), []string{"01-06 22"})
}

func TestLinkExpiry(t *testing.T) {
	r := newRig(t, "2027-01-02 12:00")
	r.start()
	link := tokRE.FindString(r.until("2027-01-02 22:30")[0].Link)
	if c, _ := r.get(link); c != 200 {
		t.Fatal(c)
	}
	r.until("2027-01-03 12:05")
	for _, p := range []string{link, link + "/settings", "/n/nonsense"} {
		if c, b := r.get(p); c != 404 || !strings.Contains(b, "expired") {
			t.Fatal(p, c)
		}
	}
}

func TestDeletionLeavesNothing(t *testing.T) {
	r := newRig(t, "2027-01-02 12:00")
	r.start()
	r.until("2027-01-03 09:00")
	id := r.person().ID
	r.a.Inbound(phone, "delete", "")
	if _, err := r.a.St.IDByPhone(phone); err != nil {
		t.Fatal("deleted without confirming")
	}
	r.a.Inbound(phone, "Delete me", "")
	if _, err := r.a.St.IDByPhone(phone); err == nil {
		t.Fatal("still there")
	}
	if ns, _ := r.a.St.Nights(id); len(ns) != 0 {
		t.Fatal("history kept")
	}
	if got := r.until("2027-01-05 12:00"); len(got) != 0 {
		t.Fatal("texted after deletion")
	}
}

func TestPurge(t *testing.T) {
	r := newRig(t, "2027-01-30 12:00")
	r.a.Pilot.EnrollClose = "2027-01-31"
	r.start()
	r.until("2027-01-30 22:30")
	id := r.person().ID
	if got := r.until("2027-02-28 12:00"); len(got) != 2 { // Jan 31 morning and evening; nothing in February
		t.Fatal(days(got))
	}
	r.until("2027-03-01 12:00")
	if _, err := r.a.St.IDByPhone(phone); err == nil {
		t.Fatal("number kept")
	}
	p, _ := r.a.St.Participant(id)
	if p.Ritual != "" || p.TZ != "" {
		t.Fatalf("%+v", p)
	}
	if _, err := r.a.Report(); err != nil {
		t.Fatal(err)
	}
}

func TestUnconfirmedSignupIsForgotten(t *testing.T) {
	r := newRig(t, "2027-01-02 12:00")
	r.join(form())
	if got := r.until("2027-01-04 13:00"); len(got) != 0 {
		t.Fatal("texted without a YES")
	}
	if _, err := r.a.St.IDByPhone(phone); err == nil {
		t.Fatal("kept")
	}
}

func TestSignupRules(t *testing.T) {
	r := newRig(t, "2027-01-02 12:00")
	for k, v := range map[string]string{"consent": "", "adult": "", "phone": "12", "tz": "Nowhere/Land", "evening": "23:30", "baseline": "", "morning": "06:00"} {
		f := form()
		f.Set(k, v)
		if c, b := r.post("/join", f); c != 422 || !strings.Contains(b, `role="alert"`) {
			t.Errorf("%s=%q got %d", k, v, c)
		}
	}
	f := form()
	f.Set("overrun", "2")
	if _, b := r.post("/join", f); !strings.Contains(b, "You may not need this") {
		t.Fatal("eligibility")
	}
	if len(r.ph.Texts()) != 0 {
		t.Fatal("texted someone who didn't join")
	}
	r.a.Pilot.Cap = 0
	if c, _ := r.post("/join", form()); c != 422 {
		t.Fatal("cap", c)
	}
}

func TestPhoneIsNotReadableOnDisk(t *testing.T) {
	r := newRig(t, "2027-01-02 12:00")
	r.start()
	r.until("2027-01-02 22:30")
	fs, _ := filepath.Glob(filepath.Join(r.dir, "*"))
	for _, f := range fs {
		b, _ := os.ReadFile(f)
		if bytes.Contains(b, []byte("2125550123")) {
			t.Fatal("number in ", f)
		}
		if tok := strings.TrimPrefix(tokRE.FindString(r.ph.Texts()[1].Link), "/n/"); bytes.Contains(b, []byte(tok)) {
			t.Fatal("link token in ", f)
		}
	}
}

type failing struct{ err error }

func (f failing) Send(context.Context, string, string, string) (string, error) { return "", f.err }

func TestFailedTextsAreNotIgnoredInvitations(t *testing.T) {
	r := newRig(t, "2027-01-02 12:00")
	r.start()
	r.a.SMS = failing{&sms.APIError{Code: 30034}}
	r.until("2027-01-06 12:00")
	if p := r.person(); p.Status != pilot.Active || p.Ignored != 0 {
		t.Fatalf("%+v", p)
	}
	r.a.SMS = failing{&sms.APIError{Code: sms.OptedOut}}
	r.until("2027-01-06 23:00")
	if s := r.person().Status; s != pilot.Stopped {
		t.Fatal(s)
	}
}

func TestWebhookSignature(t *testing.T) {
	r := newRig(t, "2027-01-02 12:00")
	r.join(form())
	f := url.Values{"From": {phone}, "Body": {"YES"}}
	send := func(sig string) (int, string) {
		q, _ := http.NewRequest("POST", r.srv.URL+"/sms/in", strings.NewReader(f.Encode()))
		q.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		q.Header.Set("X-Twilio-Signature", sig)
		res, err := http.DefaultClient.Do(q)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		b, _ := io.ReadAll(res.Body)
		return res.StatusCode, string(b)
	}
	if c, _ := send("forged"); c != 403 {
		t.Fatal(c)
	}
	if c, b := send(sms.Signature("tok", "https://gnm.test/sms/in", f)); c != 200 || !strings.Contains(b, "<Message>You&#39;re in.") {
		t.Fatal(c, b)
	}
}

func TestWeeklyQuestion(t *testing.T) {
	r := newRig(t, "2027-01-02 12:00")
	r.start()
	asked := false
	for d := 2; d <= 9; d++ {
		at := func(n int, c string) string {
			return time.Date(2027, 1, n, 0, 0, 0, 0, time.UTC).Format("2006-01-02 ") + c
		}
		ev := r.until(at(d, "22:30"))
		r.post(tokRE.FindString(ev[0].Link), url.Values{"action": {"skip"}})
		mo := r.until(at(d+1, "08:30"))
		link := tokRE.FindString(mo[0].Link)
		if _, b := r.post(link+"/morning", url.Values{"phone_down": {"no"}}); strings.Contains(b, `type="range"`) {
			asked = true
			if d != 8 {
				t.Fatal("asked on night", d)
			}
			r.post(link+"/week", url.Values{"nights": {"4"}})
		}
	}
	rep, _ := r.a.Report()
	if !asked || rep.Paired != 1 || rep.MedianGain != 3 {
		t.Fatalf("%v %+v", asked, rep)
	}
}

func TestAdminNeedsPassword(t *testing.T) {
	r := newRig(t, "2027-01-02 12:00")
	if c, _ := r.get("/admin"); c != 401 {
		t.Fatal(c)
	}
}

func TestTwilioRequest(t *testing.T) {
	var got url.Values
	code, body := 201, `{"sid":"SM1"}`
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.ParseForm()
		got = r.PostForm
		w.WriteHeader(code)
		io.WriteString(w, body)
	}))
	defer s.Close()
	tw := &sms.Twilio{AccountSID: "AC1", AuthToken: "x", From: "MG1", PublicURL: "https://gnm.test", BaseURL: s.URL}
	if sid, err := tw.Send(context.Background(), phone, "hi", "m1"); err != nil || sid != "SM1" || got.Get("MessagingServiceSid") != "MG1" {
		t.Fatal(sid, err, got)
	}
	code, body = 400, `{"code":21610,"message":"opted out"}`
	if _, err := tw.Send(context.Background(), phone, "hi", "m1"); err == nil || !strings.Contains(err.Error(), "21610") {
		t.Fatal(err)
	}
	code = 503
	if _, err := tw.Send(context.Background(), phone, "hi", "m1"); err != sms.ErrUnknown {
		t.Fatal(err)
	}
}

func TestCron(t *testing.T) {
	r := newRig(t, "2027-01-02 21:55")
	r.start()
	call := func(auth string) int {
		q, _ := http.NewRequest("GET", r.srv.URL+"/cron/tick", nil)
		q.Header.Set("Authorization", auth)
		res, err := http.DefaultClient.Do(q)
		if err != nil {
			t.Error(err)
			return 0
		}
		res.Body.Close()
		return res.StatusCode
	}
	if c := call("Bearer "); c != 401 { // no secret set: closed to everyone
		t.Fatal(c)
	}
	r.a.CronKey = "0123456789abcdef"
	r.ph.advance(10 * time.Minute)
	before := len(r.ph.Texts())
	if c := call("Bearer wrong"); c != 401 || len(r.ph.Texts()) != before {
		t.Fatal(c)
	}
	// Schedulers can deliver twice, even at once. Only one text may go out.
	done := make(chan int)
	for range 6 {
		go func() { done <- call("Bearer 0123456789abcdef") }()
	}
	for range 6 {
		if c := <-done; c != 200 {
			t.Error(c)
		}
	}
	if n := len(r.ph.Texts()) - before; n != 1 {
		t.Fatal("texts", n)
	}
}

func TestTwoCopiesSendOneText(t *testing.T) {
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("needs Postgres")
	}
	r := newRig(t, "2027-01-02 21:55")
	r.start()
	st2, err := store.OpenPostgres(dsn, make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	defer st2.Close()
	b := New(r.a.Options, st2, nil)
	b.UseDevPhone(r.ph)
	r.ph.advance(10 * time.Minute)
	before := len(r.ph.Texts())
	done := make(chan bool)
	for _, a := range []*App{r.a, b, r.a, b} {
		go func() { a.Tick(context.Background()); done <- true }()
	}
	for range 4 {
		<-done
	}
	if n := len(r.ph.Texts()) - before; n != 1 {
		t.Fatal("texts", n)
	}
}

func TestSiteBeforeTexting(t *testing.T) {
	r := newRig(t, "2027-01-02 12:00")
	r.a.SMS = nil
	// Number reviewers must be able to see the consent box and the policy.
	if _, b := r.get("/join"); !strings.Contains(b, `name="consent"`) || !strings.Contains(b, "disabled>Text me") {
		t.Fatal("signup form hidden")
	}
	if _, b := r.get("/privacy"); !strings.Contains(b, "third parties or affiliates") {
		t.Fatal("non-sharing statement missing")
	}
	if c, b := r.get("/"); c != 200 || !strings.Contains(b, "Remind me each evening") {
		t.Fatal(c)
	}
	if c, _ := r.post("/join", form()); c != 422 {
		t.Fatal(c)
	}
}

func TestIcons(t *testing.T) {
	r := newRig(t, "2027-01-02 12:00")
	for _, p := range []string{"/favicon.ico", "/apple-touch-icon.png", "/static/icon.svg", "/static/site.webmanifest", "/sw.js", "/static/share.png"} {
		if c, b := r.get(p); c != 200 || len(b) < 100 {
			t.Error(p, c)
		}
	}
}

func TestAfterTheMinuteOnlyTheMoon(t *testing.T) {
	r := newRig(t, "2027-01-02 12:00")
	r.start()
	link := tokRE.FindString(r.until("2027-01-02 22:30")[0].Link)
	_, b := r.post(link, url.Values{"action": {"start"}, "path": {"guide"}, "clip": {"breathing-a"}})
	if !strings.Contains(b, `class="moon"`) || strings.Contains(b, "<p") {
		t.Fatal(b)
	}
	if _, b = r.post(link, url.Values{"action": {"start"}, "path": {"mine"}, "ritual": {"read two pages"}}); strings.Contains(b, `class="moon"`) || !strings.Contains(b, "read two pages") {
		t.Fatal(b)
	}
}
