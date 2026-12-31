package app

import (
	"context"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"goodnight/internal/pilot"
	"goodnight/internal/push"
	"goodnight/internal/sms"
)

type fakeCodes struct {
	sent []string
	err  error
}

func (f *fakeCodes) Start(_ context.Context, to string) error {
	f.sent = append(f.sent, to)
	return f.err
}
func (f *fakeCodes) Check(_ context.Context, _, code string) (bool, error) {
	return code == "424242", f.err
}

func jsonField(b, k string) string {
	_, s, _ := strings.Cut(b, `"`+k+`":"`)
	s, _, _ = strings.Cut(s, `"`)
	return s
}

func newClient() *http.Client { j, _ := cookiejar.New(nil); return &http.Client{Jar: j} }

func TestProfileIsOptionalAndJoinsDevices(t *testing.T) {
	r, f, c := phoneRig(t, "2027-01-02 12:00")
	codes := &fakeCodes{}
	r.a.Verify = codes
	if _, b, _ := do(t, c, r, "/remind", nil); strings.Contains(b, "Mobile number") || !strings.Contains(b, "No name, no phone number") {
		t.Fatal(b)
	}
	fm := remindForm(subJSON("one"))
	if code, b, _ := do(t, c, r, "/remind", fm); code != 200 {
		t.Fatal(code, b)
	}
	proof := func(phone string) string {
		_, b, _ := do(t, c, r, "/code/check", url.Values{"phone": {phone}, "code": {"424242"}})
		return jsonField(b, "proof")
	}
	save := func(c *http.Client, name, phone, proof string) (int, string) {
		code, b, _ := do(t, c, r, "/profile", url.Values{"name": {name}, "phone": {phone}, "proof": {proof}})
		return code, b
	}
	for _, bad := range []string{"", "555", "+44 20 7946 0958", "123 456 7890"} {
		if code, _, _ := do(t, c, r, "/code", url.Values{"phone": {bad}}); code != 422 {
			t.Fatal(bad, code)
		}
	}
	do(t, c, r, "/code", url.Values{"phone": {"415-555-0123"}})
	eq(t, codes.sent, []string{"+14155550123"})
	if code, _, _ := do(t, c, r, "/code/check", url.Values{"phone": {"4155550123"}, "code": {"000000"}}); code != 422 {
		t.Fatal("accepted a wrong code")
	}
	pr := proof("4155550123")
	for _, x := range [][3]string{{"Ada", "4155550123", ""}, {"Ada", "4155550199", pr}, {"Ada", "4155550123", "9999999999." + strings.Split(pr, ".")[1]}, {" ", "4155550123", pr}} {
		if code, b := save(c, x[0], x[1], x[2]); code != 422 {
			t.Fatal(x, code, b)
		}
	}
	if code, b := save(c, "  Ada   Lovelace ", "(415) 555-0123", pr); code != 200 {
		t.Fatal(code, b)
	}
	rep, err := r.a.Report()
	if err != nil || len(rep.Testers) != 1 || rep.Testers[0].Name != "Ada Lovelace" || rep.Testers[0].Phone != "(415) 555-0123" {
		t.Fatalf("%+v %v", rep.Testers, err)
	}
	fs, _ := filepath.Glob(filepath.Join(r.dir, "*"))
	for _, n := range fs {
		if raw, _ := os.ReadFile(n); strings.Contains(string(raw), "Lovelace") || strings.Contains(string(raw), "5550123") {
			t.Fatal("plain text in", n)
		}
	}

	// An unknown number can't sign in anywhere.
	x := newClient()
	if code, _ := save(x, "", "4155550199", proof("4155550199")); code != 422 {
		t.Fatal("signed in to nothing")
	}
	// A new device signs in with the number, then turns on its own reminders.
	if code, b := save(x, "", "4155550123", pr); code != 200 || !strings.Contains(b, "/remind?here=1") {
		t.Fatal(code, b)
	}
	if _, b, _ := do(t, x, r, "/remind?here=1", nil); !strings.Contains(b, "this device too") {
		t.Fatal(b)
	}
	fm.Set("sub", subJSON("two"))
	do(t, x, r, "/remind", fm)

	// Another one started anonymously. Adding the number joins it to the profile.
	y := newClient()
	fm.Set("sub", subJSON("three"))
	fm.Set("evening", "23:00")
	do(t, y, r, "/remind", fm)
	if ps, _ := r.a.St.Participants(); len(ps) != 2 {
		t.Fatal(len(ps))
	}
	if code, b := save(y, "Someone", "4155550123", pr); code != 200 || !strings.Contains(b, "joined=1") {
		t.Fatal(code, b)
	}
	ps, _ := r.a.St.Participants()
	if len(ps) != 1 || ps[0].Evening != "22:00" || r.a.St.CountDevices(ps[0].ID) != 3 {
		t.Fatalf("%+v %d", ps, r.a.St.CountDevices(ps[0].ID))
	}
	if _, b, _ := do(t, y, r, "/profile", nil); !strings.Contains(b, "3 devices") || !strings.Contains(b, "Ada Lovelace") {
		t.Fatal(b)
	}

	// One evening reminder, on every device, counted once.
	n := len(f.got)
	r.until("2027-01-02 23:30")
	to := map[string]bool{}
	for _, g := range f.got[n:] {
		to[g.to] = true
	}
	if len(to) != 3 || len(f.got)-n != 3 {
		t.Fatal(to, len(f.got)-n)
	}
	if ns, _ := r.a.St.Nights(ps[0].ID); len(ns) != 1 {
		t.Fatal(len(ns))
	}

	// Proof runs out, and deleting takes everything.
	if code, _ := save(newClient(), "", "4155550123", pr); code != 422 {
		t.Fatal("old proof accepted")
	}
	if err := r.a.St.Delete(ps[0].ID); err != nil {
		t.Fatal(err)
	}
	if m, _ := r.a.St.People(); len(m) != 0 || r.a.St.CountDevices(ps[0].ID) != 0 {
		t.Fatal(m)
	}
}

type gonePush struct{ dead map[string]bool }

func (g *gonePush) Send(_ context.Context, s push.Subscription, _ push.Message) error {
	if g.dead[s.Endpoint] {
		return push.ErrGone
	}
	return nil
}

func TestLosingOneDeviceKeepsTheOthers(t *testing.T) {
	r, _, c := phoneRig(t, "2027-01-02 12:00")
	do(t, c, r, "/remind", remindForm(subJSON("one")))
	do(t, c, r, "/device", url.Values{"sub": {subJSON("two")}})
	id := func() pilot.Participant { ps, _ := r.a.St.Participants(); return ps[0] }
	if r.a.St.CountDevices(id().ID) != 2 {
		t.Fatal(r.a.St.CountDevices(id().ID))
	}
	g := &gonePush{map[string]bool{"https://web.push.apple.com/one": true}}
	r.a.Push = g
	r.until("2027-01-02 22:30")
	if r.a.St.CountDevices(id().ID) != 1 || id().Status != pilot.Active {
		t.Fatal(r.a.St.CountDevices(id().ID), id().Status)
	}
	g.dead["https://web.push.apple.com/two"] = true
	do(t, c, r, "/test", url.Values{})
	if r.a.St.CountDevices(id().ID) != 0 || id().Status != pilot.Stopped {
		t.Fatal("off everywhere should stop", id().Status)
	}
}

func TestCodesAreLimitedAndErrorsExplained(t *testing.T) {
	r, _, c := phoneRig(t, "2027-01-02 12:00")
	if code, _, _ := do(t, c, r, "/code", url.Values{"phone": {"4155550123"}}); code != 404 {
		t.Fatal("codes should be off", code)
	}
	f := &fakeCodes{err: &sms.APIError{Code: sms.Landline}}
	r.a.Verify = f
	if _, b, _ := do(t, c, r, "/code", url.Values{"phone": {"4155550123"}}); !strings.Contains(b, "landline") {
		t.Fatal(b)
	}
	f.err = nil
	last := 0
	for range 5 {
		last, _, _ = do(t, c, r, "/code", url.Values{"phone": {"4155550123"}})
	}
	if last != 429 || len(f.sent) != 4 {
		t.Fatal(last, len(f.sent))
	}
	if rep, _ := r.a.Report(); !strings.Contains(strings.Join(rep.Codes, ","), "error 60205: 1") {
		t.Fatal(rep.Codes)
	}
}

func TestVerifyTalksToTwilio(t *testing.T) {
	var path, to string
	status, body := 201, `{"status":"pending"}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		u, p, _ := q.BasicAuth()
		if u != "SK1" || p != "tok" {
			t.Error("auth")
		}
		path, to = q.URL.Path, q.PostFormValue("To")
		w.WriteHeader(status)
		w.Write([]byte(body))
	}))
	defer srv.Close()
	v := &sms.Verify{User: "SK1", Password: "tok", ServiceSID: "VA1", BaseURL: srv.URL}
	if err := v.Start(context.Background(), "+14155550123"); err != nil || path != "/v2/Services/VA1/Verifications" || to != "+14155550123" {
		t.Fatal(err, path, to)
	}
	if ok, err := v.Check(context.Background(), "+14155550123", "1"); ok || err != nil {
		t.Fatal("pending is not approved")
	}
	body = `{"status":"approved"}`
	if ok, _ := v.Check(context.Background(), "+14155550123", "1"); !ok || path != "/v2/Services/VA1/VerificationCheck" {
		t.Fatal(path)
	}
	status, body = 404, `{"code":20404}`
	if ok, err := v.Check(context.Background(), "+14155550123", "1"); ok || err != nil {
		t.Fatal("an expired code is just a wrong code", err)
	}
	if err := v.Start(context.Background(), "+14155550123"); err == nil {
		t.Fatal("a missing service must be an error")
	}
}

func TestTwilioReasonsHideNumbers(t *testing.T) {
	e := &sms.APIError{Message: "The number +14155550123 or (415) 555-0123 is unverified for VA" + strings.Repeat("0a", 16) + ". See code 21608"}
	if got := e.Reason(); got != "The number [number] or ([number] is unverified for VA.... See code 21608" && strings.Contains(got, "555") || strings.Contains(got, "0a0a") || !strings.Contains(got, "21608") {
		t.Fatal(got)
	}
}

func TestRefusedLoginsDontUseUpTries(t *testing.T) {
	r, _, c := phoneRig(t, "2027-01-02 12:00")
	f := &fakeCodes{err: &sms.APIError{Code: 8001, Status: 401}}
	r.a.Verify = f
	for range 8 {
		if code, _, _ := do(t, c, r, "/code", url.Values{"phone": {"4155550123"}}); code != 422 {
			t.Fatal("limited by our own fault", code)
		}
	}
	f.err = nil
	last := 0
	for range 5 {
		last, _, _ = do(t, c, r, "/code", url.Values{"phone": {"4155550123"}})
	}
	if last != 429 {
		t.Fatal("real sends must still be limited", last)
	}
}

func TestTwilioCheck(t *testing.T) {
	ac, va, tok := "AC"+strings.Repeat("a1", 16), "VA"+strings.Repeat("b2", 16), strings.Repeat("c3", 16)
	accountOK, service := true, 200
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		if q.Method != "GET" {
			t.Error("the check must not send anything")
		}
		if strings.Contains(q.URL.Path, "/Accounts/") {
			if !accountOK {
				w.WriteHeader(401)
				w.Write([]byte(`{"code":20003,"message":"Authenticate"}`))
				return
			}
			w.Write([]byte(`{"status":"active","type":"Trial"}`))
			return
		}
		w.WriteHeader(service)
		if service == 200 {
			w.Write([]byte(`{"friendly_name":"Goodnight","code_length":4}`))
		} else {
			w.Write([]byte(`{"code":8001,"message":"actor doesn't have any assertions"}`))
		}
	}))
	defer srv.Close()
	v := &sms.Verify{User: ac, Password: tok, ServiceSID: va, BaseURL: srv.URL}
	check := func(want ...string) {
		t.Helper()
		got := strings.Join(v.Diagnose(context.Background()), "\n")
		for _, w := range want {
			if !strings.Contains(got, w) {
				t.Fatalf("missing %q in\n%s", w, got)
			}
		}
		if strings.Contains(got, tok) || strings.Contains(got, va) || strings.Contains(got, ac) {
			t.Fatal("leaked a value")
		}
	}
	check("Type Trial, status active", `named "Goodnight"`, "4 digits")
	service = 401
	check("login accepted", "HTTP 401, code 8001: actor")
	service = 404
	check("not found in this account")
	accountOK = false
	v.Password = tok + " x"
	check("Account: refused. HTTP 401, code 20003", "auth token has the wrong shape")
}

func TestFakeSignupsDontTakePlaces(t *testing.T) {
	r, _, c := phoneRig(t, "2027-01-02 12:00")
	g := &gonePush{map[string]bool{"https://web.push.apple.com/fake": true}}
	r.a.Push = g
	if code, b, _ := do(t, c, r, "/remind", remindForm(subJSON("fake"))); code != 422 || !strings.Contains(b, "test notification") {
		t.Fatal(code, b)
	}
	if ps, _ := r.a.St.Participants(); len(ps) != 0 {
		t.Fatal("a rejected address took a place")
	}
	if _, b, _ := do(t, c, r, "/", nil); !strings.Contains(b, "Remind me each evening") {
		t.Fatal("still treated as signed up")
	}
	// Someone real, whose phone has a bad moment later, keeps their history.
	do(t, c, r, "/remind", remindForm(subJSON("real")))
	g.dead["https://web.push.apple.com/real"] = true
	do(t, c, r, "/remind", remindForm(subJSON("real")))
	if ps, _ := r.a.St.Participants(); len(ps) != 1 {
		t.Fatal("lost a returning person", len(ps))
	}
}
