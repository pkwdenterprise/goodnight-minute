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

func TestSignupConfirmsTheNumber(t *testing.T) {
	r, _, c := phoneRig(t, "2027-01-02 12:00")
	codes := &fakeCodes{}
	r.a.Verify = codes
	if _, b, _ := do(t, c, r, "/remind", nil); !strings.Contains(b, "Mobile number") || strings.Contains(b, "No phone number") {
		t.Fatal(b)
	}
	f := remindForm(subJSON("one"))
	f.Set("name", "  Ada   Lovelace ")
	f.Set("phone", "(415) 555-0123")
	refused := func(why string) {
		t.Helper()
		if code, b, _ := do(t, c, r, "/remind", f); code != 422 {
			t.Fatal(why, code, b)
		}
	}
	refused("no proof")
	for _, bad := range []string{"", "555", "+44 20 7946 0958", "123 456 7890"} {
		if code, _, _ := do(t, c, r, "/code", url.Values{"phone": {bad}}); code != 422 {
			t.Fatal(bad, code)
		}
	}
	if len(codes.sent) != 0 {
		t.Fatal("texted a bad number")
	}
	do(t, c, r, "/code", url.Values{"phone": {"415-555-0123"}})
	eq(t, codes.sent, []string{"+14155550123"})
	if code, _, _ := do(t, c, r, "/code/check", url.Values{"phone": {"4155550123"}, "code": {"000000"}}); code != 422 {
		t.Fatal("accepted a wrong code")
	}
	_, b, _ := do(t, c, r, "/code/check", url.Values{"phone": {"4155550123"}, "code": {"424242"}})
	proof := jsonField(b, "proof")
	f.Set("proof", proof)
	f.Set("phone", "415 555 0199")
	refused("proof for another number")
	f.Set("phone", "415 555 0123")
	f.Set("proof", "9999999999."+strings.Split(proof, ".")[1])
	refused("altered proof")
	f.Set("proof", proof)
	f.Set("name", " ")
	refused("no name")
	f.Set("name", "Ada Lovelace")
	if code, b, _ := do(t, c, r, "/remind", f); code != 200 {
		t.Fatal(code, b)
	}
	rep, err := r.a.Report()
	if err != nil || len(rep.Testers) != 1 || rep.Testers[0].Name != "Ada Lovelace" || rep.Testers[0].Phone != "(415) 555-0123" {
		t.Fatalf("%+v %v", rep.Testers, err)
	}
	// Nothing readable on disk.
	fs, _ := filepath.Glob(filepath.Join(r.dir, "*"))
	for _, n := range fs {
		if raw, _ := os.ReadFile(n); strings.Contains(string(raw), "Lovelace") || strings.Contains(string(raw), "5550123") {
			t.Fatal("plain text in", n)
		}
	}
	// The same number on a new phone is the same person, not a second place.
	f.Set("sub", subJSON("two"))
	f.Set("evening", "21:30")
	if code, b, _ := do(t, newClient(), r, "/remind", f); code != 200 {
		t.Fatal(code, b)
	}
	if ps, _ := r.a.St.Participants(); len(ps) != 1 || ps[0].Evening != "21:30" {
		t.Fatalf("%+v", ps)
	}
	// Proof runs out.
	f.Set("sub", subJSON("three"))
	r.until("2027-01-02 12:45")
	if code, _, _ := do(t, newClient(), r, "/remind", f); code != 422 {
		t.Fatal("old proof accepted")
	}
	// Deleting takes the name and number too.
	ps, _ := r.a.St.Participants()
	if err := r.a.St.Delete(ps[0].ID); err != nil {
		t.Fatal(err)
	}
	if m, _ := r.a.St.People(); len(m) != 0 {
		t.Fatal(m)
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
