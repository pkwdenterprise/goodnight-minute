package app

import (
	"context"
	"net/http"
	"regexp"
	"sync"
	"time"

	"goodnight/internal/push"
	"goodnight/internal/sms"
)

// Phone is a pretend phone for running the whole pilot without sending a real
// text. It also owns a clock that can jump forward, so a week of evenings
// takes a minute to try. It exists only in dev mode.
type Phone struct {
	mu     sync.Mutex
	offset time.Duration
	log    []DevText
	last   string
}

type DevText struct {
	Phone, Body, Link string
	Before, After     string
	Mine              bool
	At                time.Time
}

func NewPhone(start time.Time) *Phone { return &Phone{offset: time.Until(start)} }

func (d *Phone) Now() time.Time {
	d.mu.Lock()
	defer d.mu.Unlock()
	return time.Now().Add(d.offset)
}

func (d *Phone) advance(by time.Duration) { d.mu.Lock(); d.offset += by; d.mu.Unlock() }

var linkRE = regexp.MustCompile(`https?://\S+`)

func (d *Phone) add(phone, body string, mine bool) {
	t := DevText{Phone: phone, Body: body, Before: body, Mine: mine, At: d.Now()}
	if i := linkRE.FindStringIndex(body); i != nil && !mine {
		t.Before, t.Link, t.After = body[:i[0]], body[i[0]:i[1]], body[i[1]:]
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.log, d.last = append(d.log, t), phone
}

func (d *Phone) Send(_ context.Context, to, body, _ string) (string, error) {
	d.add(to, body, false)
	return "dev", nil
}

// devPush shows notifications on the pretend phone.
type devPush struct{ d *Phone }

func (p devPush) Send(_ context.Context, _ push.Subscription, m push.Message) error {
	p.d.add("notification", m.Title+" "+m.Body+" "+m.URL, false)
	return nil
}

func (d *Phone) Texts() []DevText {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]DevText(nil), d.log...)
}

// UseDevPhone swaps in the pretend phone and its clock.
func (a *App) UseDevPhone(d *Phone) { a.dev, a.SMS, a.Push, a.Now = d, d, devPush{d}, d.Now }

// Forward moves the pretend clock in five-minute steps, sending what comes
// due. With untilText set it stops at the first new text.
func (a *App) Forward(ctx context.Context, by time.Duration, untilText bool) {
	n := len(a.dev.Texts())
	for t := time.Duration(0); t < by; t += 5 * time.Minute {
		a.dev.advance(5 * time.Minute)
		a.Tick(ctx)
		if untilText && len(a.dev.Texts()) > n {
			return
		}
	}
}

func (a *App) devRoutes(m *http.ServeMux) {
	m.HandleFunc("GET /dev/phone", func(w http.ResponseWriter, r *http.Request) {
		ts := a.dev.Texts()
		v := view{Title: "Pretend phone", Light: "plain", NoIndex: true}
		phone, status := "", ""
		if len(ts) > 0 {
			phone = ts[len(ts)-1].Phone
			if id, err := a.St.IDByPhone(phone); err == nil {
				v.P, _ = a.St.Participant(id)
				status = string(v.P.Status)
			}
		}
		loc, _ := time.LoadLocation("America/New_York")
		if v.P.TZ != "" {
			loc, _ = time.LoadLocation(v.P.TZ)
		}
		for i := range ts {
			ts[i].At = ts[i].At.In(loc)
		}
		if len(ts) > 12 {
			ts = ts[len(ts)-12:]
		}
		v.Data = map[string]any{"Texts": ts, "Now": a.Now().In(loc), "Phone": phone, "Status": status}
		a.render(w, 200, "phone", v)
	})
	m.HandleFunc("POST /dev/reply", func(w http.ResponseWriter, r *http.Request) {
		if p, b := sms.Normalize(r.PostFormValue("phone")), r.PostFormValue("body"); p != "" && b != "" {
			a.dev.add(p, b, true)
			if out := a.Inbound(p, b, ""); out != "" {
				a.dev.add(p, out, false)
			}
		}
		http.Redirect(w, r, "/dev/phone#end", 303)
	})
	m.HandleFunc("POST /dev/clock", func(w http.ResponseWriter, r *http.Request) {
		if r.PostFormValue("to") == "text" {
			a.Forward(r.Context(), 10*24*time.Hour, true)
		} else {
			a.Forward(r.Context(), time.Hour, false)
		}
		http.Redirect(w, r, "/dev/phone#end", 303)
	})
}
