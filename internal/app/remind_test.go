package app

import (
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"goodnight/internal/pilot"
	"goodnight/internal/push"
)

type pushed struct {
	m  push.Message
	to string
	at time.Time
}

type fakePush struct {
	r   *rig
	err error
	got []pushed
}

func (f *fakePush) Send(_ context.Context, s push.Subscription, m push.Message) error {
	if f.err != nil {
		return f.err
	}
	f.got = append(f.got, pushed{m, s.Endpoint, f.r.ph.Now()})
	return nil
}

func (f *fakePush) since(n int) (out []string) {
	for _, g := range f.got[n:] {
		out = append(out, g.at.In(pilot.Loc("America/New_York")).Format("01-02 15:04"))
	}
	return
}

func subJSON(id string) string {
	k, _ := ecdh.P256().GenerateKey(rand.Reader)
	var s push.Subscription
	s.Endpoint = "https://web.push.apple.com/" + id
	s.Keys.P256dh = base64.RawURLEncoding.EncodeToString(k.PublicKey().Bytes())
	s.Keys.Auth = base64.RawURLEncoding.EncodeToString(make([]byte, 16))
	b, _ := json.Marshal(s)
	return string(b)
}

func remindForm(sub string) url.Values {
	return url.Values{"evening": {"22:00"}, "tz": {"America/New_York"}, "src": {"app"}, "sub": {sub}}
}

// phoneRig is a rig without texting and with a browser that keeps cookies.
func phoneRig(t *testing.T, start string) (*rig, *fakePush, *http.Client) {
	r := newRig(t, start)
	r.a.SMS = nil
	r.a.Dev = true // the test server is plain http, so the cookie can't be Secure
	f := &fakePush{r: r}
	r.a.Push = f
	jar, _ := cookiejar.New(nil)
	return r, f, &http.Client{Jar: jar}
}

func do(t *testing.T, c *http.Client, r *rig, path string, f url.Values) (int, string, string) {
	t.Helper()
	var res *http.Response
	var err error
	if f == nil {
		res, err = c.Get(r.srv.URL + path)
	} else {
		res, err = c.PostForm(r.srv.URL+path, f)
	}
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(b), res.Request.URL.Path
}

// path turns a notification's address into one on the test server.
func (p pushed) path() string { return strings.TrimPrefix(p.m.URL, "https://gnm.test") }

func TestReminderFromSignupToMorning(t *testing.T) {
	r, f, c := phoneRig(t, "2027-01-02 12:00")
	fm := remindForm(subJSON("one"))
	if code, b, _ := do(t, c, r, "/remind", fm); code != 200 || !strings.Contains(b, `"/on"`) {
		t.Fatal(code, b)
	}
	if _, b, _ := do(t, c, r, "/on", url.Values{}); !strings.Contains(b, "at 8:00 AM the next morning") {
		t.Fatal(b)
	}
	if len(f.got) != 1 || !strings.Contains(f.got[0].m.Body, "tonight at 10:00 PM") {
		t.Fatalf("%+v", f.got)
	}
	r.until("2027-01-03 08:30")
	eq(t, f.since(1), []string{"01-02 22:00", "01-03 08:00"})
	if code, b, _ := do(t, http.DefaultClient, r, f.got[1].path(), nil); code != 200 || !strings.Contains(b, "lamp-button") {
		t.Fatal("the reminder should open on the lamp", code)
	}
	if _, b, _ := do(t, http.DefaultClient, r, f.got[2].path(), nil); !strings.Contains(b, "How did last night go") {
		t.Fatal(b)
	}
	if _, b, at := do(t, c, r, "/me", nil); !strings.HasSuffix(at, "/settings") || !strings.Contains(b, "Your evening reminder") {
		t.Fatal(at)
	}
	if _, b, _ := do(t, c, r, "/", nil); !strings.Contains(b, `aria-label="Settings"`) {
		t.Fatal("home page doesn't know this browser")
	}
}

func TestIgnoredRemindersGoQuiet(t *testing.T) {
	r, f, c := phoneRig(t, "2027-01-02 12:00")
	do(t, c, r, "/remind", remindForm(subJSON("one")))
	r.until("2027-01-31 23:59")
	eq(t, f.since(1), []string{"01-02 22:00", "01-03 22:00", "01-07 22:00"})
	if !strings.Contains(f.got[3].m.Body, "stay quiet") {
		t.Fatal(f.got[3].m)
	}
	r.until("2027-03-01 12:00")
	if _, err := r.a.St.IDByDevice("https://web.push.apple.com/one"); err == nil {
		t.Fatal("device kept after the purge")
	}
}

func TestTurnedOffMeansStop(t *testing.T) {
	r, f, c := phoneRig(t, "2027-01-02 12:00")
	do(t, c, r, "/remind", remindForm(subJSON("one")))
	f.err = push.ErrGone
	r.until("2027-01-02 22:30")
	ps, _ := r.a.St.Participants()
	if ps[0].Status != pilot.Stopped {
		t.Fatal(ps[0].Status)
	}
	if r.a.St.CountDevices(ps[0].ID) != 0 {
		t.Fatal("dead address kept")
	}
	// Coming back keeps the same history.
	f.err = nil
	n := len(f.got)
	r.until("2027-01-04 12:00")
	fm := remindForm(subJSON("two"))
	if code, b, _ := do(t, c, r, "/remind", fm); code != 200 {
		t.Fatal(b)
	}
	r.until("2027-01-04 22:30")
	if ps, _ = r.a.St.Participants(); len(ps) != 1 || ps[0].Status != pilot.Active {
		t.Fatalf("%+v", ps)
	}
	eq(t, f.since(n), []string{"01-04 12:00", "01-04 22:00"})
}

func TestStopResumeAndDeleteInSettings(t *testing.T) {
	r, f, c := phoneRig(t, "2027-01-02 12:00")
	do(t, c, r, "/remind", remindForm(subJSON("one")))
	_, _, at := do(t, c, r, "/me", nil)
	do(t, c, r, at, url.Values{"action": {"stop"}})
	r.until("2027-01-04 12:00")
	if len(f.got) != 1 {
		t.Fatal("reminded after stopping", f.since(1))
	}
	_, _, at = do(t, c, r, "/me", nil)
	if _, b, _ := do(t, c, r, at, url.Values{"action": {"resume"}}); !strings.Contains(b, "Resumed. Your next reminder comes today") && !strings.Contains(b, "Resumed. Your next reminder comes tonight") {
		t.Fatal(b)
	}
	r.until("2027-01-04 22:30")
	if len(f.got) != 2 {
		t.Fatal(f.since(1))
	}
	_, _, at = do(t, c, r, "/me", nil)
	do(t, c, r, at, url.Values{"action": {"delete"}, "sure": {"1"}})
	if ps, _ := r.a.St.Participants(); len(ps) != 0 {
		t.Fatal("kept")
	}
	if _, err := r.a.St.IDByDevice("https://web.push.apple.com/one"); err == nil {
		t.Fatal("device kept")
	}
	if _, b, _ := do(t, c, r, "/", nil); !strings.Contains(b, "Remind me each evening") {
		t.Fatal("still treated as a member")
	}
}

func TestRemindRefusals(t *testing.T) {
	r, f, c := phoneRig(t, "2027-01-02 12:00")
	for k, v := range map[string]string{"tz": "Nowhere/Land", "evening": "12:00",
		"sub": `{"endpoint":"https://127.0.0.1/x","keys":{}}`} {
		fm := remindForm(subJSON("one"))
		fm.Set(k, v)
		if code, b, _ := do(t, c, r, "/remind", fm); code != 422 || !strings.Contains(b, `"error"`) {
			t.Error(k, code, b)
		}
	}
	r.a.Pilot.Cap = 0
	if code, _, _ := do(t, c, r, "/remind", remindForm(subJSON("one"))); code != 422 {
		t.Error("cap")
	}
	if len(f.got) != 0 {
		t.Error("notified someone who didn't join")
	}
}

func TestRenewedSubscription(t *testing.T) {
	r, f, c := phoneRig(t, "2027-01-02 12:00")
	if code, _, _ := do(t, c, r, "/device", url.Values{"sub": {subJSON("x")}}); code != 401 {
		t.Fatal(code)
	}
	do(t, c, r, "/remind", remindForm(subJSON("one")))
	if code, _, _ := do(t, c, r, "/device", url.Values{"sub": {subJSON("two")}, "old": {"https://web.push.apple.com/one"}}); code != 204 {
		t.Fatal(code)
	}
	r.until("2027-01-02 22:30")
	if len(f.got) != 2 || !strings.HasSuffix(f.got[1].to, "/two") {
		t.Fatalf("%+v", f.got)
	}
}

func TestDeviceIsNotReadableOnDiskOrInAddresses(t *testing.T) {
	r, _, c := phoneRig(t, "2027-01-02 12:00")
	do(t, c, r, "/remind", remindForm(subJSON("secret-device-address")))
	fs, _ := filepath.Glob(filepath.Join(r.dir, "*"))
	for _, p := range fs {
		if b, _ := os.ReadFile(p); strings.Contains(string(b), "secret-device-address") {
			t.Fatal("address in ", p)
		}
	}
	u, _ := url.Parse(r.srv.URL)
	for _, k := range c.Jar.Cookies(u) {
		if code, _, _ := do(t, http.DefaultClient, r, "/n/"+k.Value+"/settings", nil); code != 404 {
			t.Fatal("the cookie works as a link", code)
		}
	}
}

func TestQuestionsWaitForDaylight(t *testing.T) {
	r, _, c := phoneRig(t, "2027-01-02 12:00")
	do(t, c, r, "/remind", remindForm(subJSON("one")))
	home := func() bool { _, b, _ := do(t, c, r, "/", nil); return strings.Contains(b, "One quick question") }
	answer := func(n string) {
		_, b, at := do(t, c, r, "/question", nil)
		if !strings.Contains(b, `type="range"`) {
			t.Fatal(b)
		}
		do(t, c, r, at, url.Values{"nights": {n}})
	}
	if home() {
		t.Fatal("asked on the first day")
	}
	r.until("2027-01-02 23:00")
	if home() {
		t.Fatal("asked at bedtime")
	}
	r.until("2027-01-03 10:00")
	if !home() {
		t.Fatal("not asked the next day")
	}
	answer("2")
	if home() {
		t.Fatal("asked twice")
	}
	r.until("2027-01-08 18:00")
	if home() {
		t.Fatal("asked in the evening")
	}
	r.until("2027-01-09 10:00")
	if !home() {
		t.Fatal("week not asked")
	}
	answer("5")
	rep, _ := r.a.Report()
	if home() || rep.Paired != 1 || rep.MedianGain != 3 {
		t.Fatalf("%+v", rep)
	}
}

func TestReminderFollowsThePhonesClock(t *testing.T) {
	r, f, c := phoneRig(t, "2027-01-02 12:00")
	do(t, c, r, "/remind", remindForm(subJSON("one")))
	r.until("2027-01-03 12:00")
	do(t, c, r, "/device", url.Values{"sub": {subJSON("one")}, "tz": {"America/Los_Angeles"}})
	r.until("2027-01-04 03:00")
	eq(t, f.since(1), []string{"01-02 22:00", "01-04 01:00"}) // 10 PM in Los Angeles
}

func TestAwakePage(t *testing.T) {
	r, _, c := phoneRig(t, "2027-01-02 12:00")
	if code, b, _ := do(t, c, r, "/awake", nil); code != 200 || !strings.Contains(b, "/audio/awake.mp3") {
		t.Fatal(code)
	}
	do(t, c, r, "/awake", url.Values{})
	if rep, _ := r.a.Report(); rep.Awake != 1 {
		t.Fatal(rep.Awake)
	}
}

func TestLongAudioComesInPieces(t *testing.T) {
	r, _, _ := phoneRig(t, "2027-01-02 12:00")
	whole, _ := files.ReadFile("audio/awake.mp3")
	if len(whole) < 3<<20 {
		t.Fatal("no long session", len(whole))
	}
	var got []byte
	for len(got) < len(whole) {
		q := httptest.NewRequest("GET", "/audio/awake.mp3", nil)
		q.Header.Set("Range", fmt.Sprintf("bytes=%d-", len(got)))
		w := httptest.NewRecorder()
		r.a.Handler().ServeHTTP(w, q)
		if w.Code != 206 || w.Body.Len() == 0 || w.Body.Len() > 3<<20 {
			t.Fatal(w.Code, w.Body.Len())
		}
		got = append(got, w.Body.Bytes()...)
	}
	if string(got) != string(whole) {
		t.Fatal("pieces don't add up")
	}
}

func TestInstallPage(t *testing.T) {
	r, _, c := phoneRig(t, "2027-01-02 12:00")
	for _, p := range []string{"/install", "/remind"} {
		if code, b, _ := do(t, c, r, p, nil); code != 200 || !strings.Contains(b, "Add to Home Screen") || !strings.Contains(b, "</html>") {
			t.Fatal(p, code)
		}
	}
	w := httptest.NewRecorder()
	r.a.Handler().ServeHTTP(w, httptest.NewRequest("GET", "/app?src=Flyer%0A1", nil))
	if to := w.Header().Get("Location"); w.Code != 302 || to != "/install?src=flyer1" {
		t.Fatal(w.Code, to)
	}
}

func TestEveryNotificationAlerts(t *testing.T) {
	r, f, c := phoneRig(t, "2027-01-02 12:00")
	do(t, c, r, "/remind", remindForm(subJSON("one")))
	do(t, c, r, "/on", url.Values{})
	r.until("2027-01-03 09:00")
	do(t, c, r, "/test", url.Values{})
	if len(f.got) != 4 {
		t.Fatal(len(f.got)) // welcome, evening, morning, test
	}
	seen := map[string]bool{}
	for _, g := range f.got {
		if g.m.ID == "" || seen[g.m.ID] {
			t.Fatal("a repeated tag replaces the last one silently")
		}
		seen[g.m.ID] = true
	}
	if f.got[2].m.TTL != 2*time.Hour {
		t.Fatal("morning", f.got[2].m)
	}
	do(t, c, r, "/shown", url.Values{"id": {f.got[2].m.ID}})
	do(t, c, r, "/shown", url.Values{"id": {"nonsense"}})
	ts, _ := r.a.St.MessageTally()
	n := 0
	for _, x := range ts {
		if x.B == "delivered" {
			n += x.N
			if x.A != "morning" {
				t.Fatal(x)
			}
		}
	}
	if n != 1 {
		t.Fatal(ts)
	}
}

func TestNightCard(t *testing.T) {
	r, f, c := phoneRig(t, "2027-01-02 12:00")
	r.a.NightCard = true
	do(t, c, r, "/remind", remindForm(subJSON("one")))
	r.until("2027-01-03 03:00")
	eq(t, f.since(1), []string{"01-02 22:00", "01-02 23:00"})
	if m := f.got[2].m; !m.Silent || !strings.HasSuffix(m.URL, "/night") || f.got[1].m.Silent {
		t.Fatalf("%+v", m)
	}
	lands := func(at, want string) {
		t.Helper()
		r.until(at)
		if code, b, _ := do(t, c, r, "/night", nil); code != 200 || !strings.Contains(b, want) {
			t.Fatal(at, code, b)
		}
	}
	lands("2027-01-03 03:00", "Slow body scan")
	lands("2027-01-03 05:30", "Slow body scan") // less than 8 hours
	if _, b, _ := do(t, c, r, "/awake", nil); !strings.Contains(b, "/night?up=1") {
		t.Fatal("no way to say I'm up")
	}
	if _, b, _ := do(t, c, r, "/night?up=1", nil); !strings.Contains(b, "How did last night go?") {
		t.Fatal(b)
	}
	lands("2027-01-03 06:15", "How did last night go?")
	if _, b, _ := do(t, c, r, "/bell/"+f.got[2].m.ID, nil); !strings.Contains(b, "How did last night go?") {
		t.Fatal("from the list", b)
	}
	if _, b, _ := do(t, newClient(), r, "/night", nil); !strings.Contains(b, "Slow body scan") {
		t.Fatal("someone unknown")
	}

	do(t, c, r, "/overnight", url.Values{"on": {"0"}})
	n := len(f.got)
	r.until("2027-01-04 02:00")
	eq(t, f.since(n), []string{"01-03 22:00"})
	if _, b, _ := do(t, c, r, "/awake", nil); !strings.Contains(b, "Leave this on my lock screen") {
		t.Fatal("not offered again")
	}
	do(t, c, r, "/awake", url.Values{}) // listening counts as using it
	do(t, c, r, "/overnight", url.Values{"on": {"1"}, "from": {"awake"}})
	n = len(f.got)
	r.until("2027-01-05 02:00")
	eq(t, f.since(n), []string{"01-04 22:00", "01-04 23:00"})
}

func TestBell(t *testing.T) {
	r, f, c := phoneRig(t, "2027-01-02 12:00")
	do(t, c, r, "/remind", remindForm(subJSON("one")))
	do(t, c, r, "/on", url.Values{})
	r.until("2027-01-03 09:00")
	count := func() string { _, b, _ := do(t, c, r, "/bell/count", nil); return jsonField(b, "unread") }
	if n := count(); n != "3" {
		t.Fatal("unread", n)
	}
	if _, b, _ := do(t, c, r, "/", nil); !strings.Contains(b, "Notifications, 3 new") {
		t.Fatal("no badge")
	}
	do(t, c, r, "/shown", url.Values{"id": {f.got[2].m.ID}})
	_, b, _ := do(t, c, r, "/bell", nil)
	for _, want := range []string{"How did last night go?", "Shown on your phone", "not confirmed", "Coming up", "Today at 10:00 PM"} {
		if !strings.Contains(b, want) {
			t.Fatal("missing", want, b)
		}
	}
	if count() != "0" {
		t.Fatal("looking didn't clear it")
	}
	if _, b, _ := do(t, c, r, "/bell/"+f.got[2].m.ID, nil); !strings.Contains(b, "last night") {
		t.Fatal("morning entry didn't open", b)
	}
	// Someone else can't open it, and strangers have no bell.
	x := newClient()
	if _, b, _ := do(t, x, r, "/", nil); strings.Contains(b, `class="bell"`) {
		t.Fatal("bell for a stranger")
	}
	if _, _, at := do(t, x, r, "/bell/"+f.got[2].m.ID, nil); !strings.HasSuffix(at, "/remind") {
		t.Fatal(at)
	}
	do(t, c, r, "/bell/clear", url.Values{})
	if _, b, _ := do(t, c, r, "/bell", nil); strings.Contains(b, "How did last night go?") || !strings.Contains(b, "Nothing here") || !strings.Contains(b, "Today at 10:00 PM") {
		t.Fatal("not cleared", b)
	}
	if ts, _ := r.a.St.MessageTally(); len(ts) != 3 {
		t.Fatal("clearing the list lost delivery records", ts)
	}
	r.until("2027-01-03 09:15")
	do(t, c, r, "/test", url.Values{"from": {"bell"}})
	if _, b, _ := do(t, c, r, "/bell", nil); len(f.got) != 4 || !strings.Contains(b, "This is a test") {
		t.Fatal("no test sent, or not listed")
	}
}

func TestTrafficCountsDevices(t *testing.T) {
	r, _, c := phoneRig(t, "2027-01-02 12:00")
	did := func(step, src, first string) {
		do(t, c, r, "/did", url.Values{"step": {step}, "src": {src}, "first": {first}})
	}
	did("visit", "reddit", "1")
	did("visit", "reddit", "1")
	did("start", "reddit", "1")
	did("visit", "", "1")
	did("nonsense", "reddit", "1")
	r.until("2027-01-03 12:00")
	did("visit", "Reddit", "")
	rep, err := r.a.Report()
	if err != nil {
		t.Fatal(err)
	}
	if e := rep.Everyone; e.N["visit"] != 3 || e.N["start"] != 1 || e.N["nonsense"] != 0 {
		t.Fatal(e)
	}
	if rep.From[0].Name != "reddit" || rep.From[0].N["visit"] != 2 {
		t.Fatal(rep.From)
	}
	if d := rep.Days; len(d) != 2 || d[0].Name != "Sun Jan 3" || d[0].N["visit"] != 1 || d[0].New != 0 || d[1].New != 3 {
		t.Fatal(d)
	}
}

func TestOldAddressSendsPeopleOn(t *testing.T) {
	r, _, _ := phoneRig(t, "2027-01-02 12:00")
	r.a.PublicURL = "https://goodnight.example.com"
	try := func(host, method, path string) (int, string) {
		q := httptest.NewRequest(method, path, nil)
		q.Host = host
		w := httptest.NewRecorder()
		r.a.Handler().ServeHTTP(w, q)
		return w.Code, w.Header().Get("Location")
	}
	if code, _ := try("x.vercel.app", "GET", "/"); code != 200 {
		t.Fatal("redirected before the new address was ready", code)
	}
	r.a.Moved = true
	if code, to := try("x.vercel.app", "GET", "/remind?src=reddit"); code != 307 || to != "https://goodnight.example.com/remind?src=reddit" {
		t.Fatal(code, to)
	}
	if code, _ := try("goodnight.example.com", "GET", "/"); code != 200 {
		t.Fatal("new address must not redirect", code)
	}
	for _, p := range []string{"/cron/tick", "/sw.js", "/healthz", "/static/style.css"} {
		if code, to := try("x.vercel.app", "GET", p); code == 307 {
			t.Fatal(p, to)
		}
	}
	if code, _ := try("x.vercel.app", "GET", "//evil.example/"); code == 307 {
		if _, to := try("x.vercel.app", "GET", "//evil.example/"); !strings.HasPrefix(to, "https://goodnight.example.com/") {
			t.Fatal(to)
		}
	}
}

func TestAutomaticVisitsAreKeptApart(t *testing.T) {
	r, _, _ := phoneRig(t, "2027-01-02 12:00")
	h := r.a.Handler()
	did := func(ua, step, auto string) {
		q := httptest.NewRequest("POST", "/did", strings.NewReader(url.Values{"step": {step}, "first": {"1"}, "auto": {auto}}.Encode()))
		q.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		q.Header.Set("User-Agent", ua)
		h.ServeHTTP(httptest.NewRecorder(), q)
	}
	phone := "Mozilla/5.0 (iPhone; CPU iPhone OS 18_5 like Mac OS X) AppleWebKit/605.1.15 Version/18.5 Mobile/15E148 Safari/604.1"
	did(phone, "visit", "")
	did("Mozilla/5.0 (Linux; Android 14; CUBOT P80) Chrome/130.0 Mobile Safari/537.36", "visit", "")
	did(phone, "visit", "")
	did(phone, "try", "")
	did(phone, "visit", "1")
	did("Mozilla/5.0 (X11; Linux x86_64) HeadlessChrome/130.0", "visit", "")
	did("Mozilla/5.0 (compatible; Googlebot/2.1)", "visit", "")
	rep, err := r.a.Report()
	if err != nil {
		t.Fatal(err)
	}
	if e := rep.Everyone; e.N["visit"] != 3 || e.Left() != 2 || e.New != 3 || len(rep.From) != 1 {
		t.Fatal(e, rep.From)
	}
}

func TestLimitsAreKeptPerVisitor(t *testing.T) {
	a := &App{Options: Options{TrustProx: true, OnVercel: true}}
	from := func(client string) string {
		q := httptest.NewRequest("POST", "/did", nil)
		q.Header.Set("X-Vercel-Forwarded-For", client)
		q.Header.Set("X-Forwarded-For", client+", 10.0.0.1")
		return a.clientIP(q)
	}
	if from("203.0.113.5") == from("203.0.113.6") {
		t.Fatal("two visitors share a limit")
	}
	if from("2001:db8:1:2::1") != from("2001:db8:1:2:ffff::9") || from("2001:db8:1:2::1") == from("2001:db8:1:3::1") {
		t.Fatal("an IPv6 network should share one limit")
	}
	a.OnVercel = false
	q := httptest.NewRequest("POST", "/did", nil)
	q.Header.Set("X-Vercel-Forwarded-For", "1.1.1.1") // made up by the visitor
	q.Header.Set("X-Forwarded-For", "1.1.1.1, 203.0.113.7")
	if ip := a.clientIP(q); ip != "203.0.113.7" {
		t.Fatal(ip)
	}
}

func TestSuggestions(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("needs Node")
	}
	if out, err := exec.Command(node, "--test", "testdata/suggest_test.js").CombinedOutput(); err != nil {
		t.Fatalf("%s", out)
	}
	// Every recording the rules can name has to exist.
	b, _ := files.ReadFile("static/suggest.js")
	n := 0
	for _, id := range regexp.MustCompile(`"([a-z]+(?:-[a-z]+)+)"`).FindAllStringSubmatch(string(b), -1) {
		if _, ok := pilot.ClipByID(id[1]); !ok {
			t.Fatal("no recording called", id[1])
		}
		n++
	}
	if n < 7 {
		t.Fatal("found only", n)
	}
}

func TestSleepAnswersStayOnThePhone(t *testing.T) {
	r, _, c := phoneRig(t, "2027-01-02 12:00")
	_, b, _ := do(t, c, r, "/", nil)
	if !strings.Contains(b, "How did you sleep?") || strings.Count(b, `name="slept"`) != strings.Count(b, `name="slept" value="well" form="none"`)*3 ||
		strings.Count(b, `form="none"`) != 7 {
		t.Fatal("an answer could be sent with a form")
	}
}

func TestReminderHalfAnHourEarlier(t *testing.T) {
	r, _, c := phoneRig(t, "2027-01-02 12:00")
	if code, _, _ := do(t, c, r, "/earlier", url.Values{}); code != 401 {
		t.Fatal(code)
	}
	form := remindForm(subJSON("one"))
	form.Set("evening", "00:15")
	do(t, c, r, "/remind", form)
	if code, b, _ := do(t, c, r, "/earlier", url.Values{}); code != 200 || !strings.Contains(b, "11:45 PM") {
		t.Fatal(code, b)
	}
	form.Set("evening", "17:15")
	do(t, c, r, "/remind", form)
	if code, b, _ := do(t, c, r, "/earlier", url.Values{}); code != 422 || !strings.Contains(b, "as early as") {
		t.Fatal(code, b)
	}
}
