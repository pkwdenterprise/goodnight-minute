package app

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"goodnight/internal/pilot"
	"goodnight/internal/push"
	"goodnight/internal/store"
)

// Reminders by notification. The browser holds a cookie that stands in for an
// account: it opens this person's settings and nothing else.

const cookieName = "goodnight"

func (a *App) cookie(value string, maxAge int) *http.Cookie {
	return &http.Cookie{Name: cookieName, Value: value, Path: "/", MaxAge: maxAge, HttpOnly: true, Secure: !a.Dev, SameSite: http.SameSiteLaxMode}
}

// member returns the participant this browser belongs to.
func (a *App) member(r *http.Request) (pilot.Participant, bool) {
	c, err := r.Cookie(cookieName)
	if err != nil {
		return pilot.Participant{}, false
	}
	t, err := a.St.Token(c.Value, a.Now())
	if err != nil || t.Kind != "device" {
		return pilot.Participant{}, false
	}
	p, err := a.St.Participant(t.ParticipantID)
	return p, err == nil
}

// times lists clock times a quarter of an hour apart. The schedule on Vercel
// runs on the quarter hour, so these are the times it can keep exactly.
func times(from, to string) (out []string) {
	a, _ := pilot.Clock(from)
	b, _ := pilot.Clock(to)
	if b < a {
		b += 24 * 60
	}
	for m := a; m <= b; m += 15 {
		out = append(out, fmt.Sprintf("%02d:%02d", m/60%24, m%60))
	}
	return
}

func (a *App) remindPage(w http.ResponseWriter, r *http.Request) {
	p, ok := a.member(r)
	if ok && p.Status != pilot.Stopped {
		if _, err := a.St.Device(p.ID); err == nil {
			http.Redirect(w, r, "/me", 303)
			return
		}
	}
	v := view{Title: "Evening reminder", Light: "lamp", NoIndex: true, P: p, Data: joinData{Src: source(r.URL.Query().Get("src")), Overrun: -1, Base: -1}}
	if !ok {
		v.P = pilot.Participant{Evening: "22:00", Morning: "08:00"}
		v.Note = a.closed()
	}
	a.render(w, 200, "remind", v)
}

func answer(w http.ResponseWriter, code int, key, value string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(map[string]string{key: value})
}

func readSub(r *http.Request) (sub push.Subscription, raw []byte, err error) {
	if err = json.Unmarshal([]byte(r.PostFormValue("sub")), &sub); err != nil {
		return
	}
	if err = sub.Check(); err != nil {
		return
	}
	raw, err = json.Marshal(sub) // only the fields we know
	return
}

func (a *App) remind(w http.ResponseWriter, r *http.Request) {
	now := a.Now()
	over, base := nightsField(r, "overrun"), nightsField(r, "baseline")
	p := pilot.Participant{ID: store.NewID(), CreatedAt: now, ConfirmedAt: now, EligibleAt: now, Source: source(r.PostFormValue("src")),
		TZ: r.PostFormValue("tz"), Evening: r.PostFormValue("evening"), QuietEnd: "07:00", Ritual: pilot.RitualIdeas[0].Text,
		MorningOn: r.PostFormValue("morning_on") == "1", Morning: r.PostFormValue("morning"), Baseline: base, Week1: -1, Status: pilot.Active}
	p.PhoneDown = p.Evening
	for _, t := range pilot.Themes {
		p.Themes = append(p.Themes, t.ID)
	}
	// Quiet hours start an hour after the reminder. Settings can change them.
	if m, err := pilot.Clock(p.Evening); err == nil {
		m = (m + 60) % (24 * 60)
		p.QuietStart = fmt.Sprintf("%02d:%02d", m/60, m%60)
	}
	if p.MorningOn && p.Morning < p.QuietEnd {
		p.QuietEnd = p.Morning
	}

	sub, raw, subErr := readSub(r)
	old, back := a.member(r)
	if !back && subErr == nil { // cookies cleared, same phone
		if id, err := a.St.IDByDevice(sub.Endpoint); err == nil {
			old, err = a.St.Participant(id)
			back = err == nil
		}
	}
	timesErr := pilot.CheckTimes(p)
	switch {
	case !back && a.closed() != "":
		answer(w, 422, "error", a.closed())
		return
	case !validZone(p.TZ):
		answer(w, 422, "error", "Choose your time zone.")
		return
	case timesErr != nil:
		answer(w, 422, "error", timesErr.Error())
		return
	case !back && (over < 0 || base < 0):
		answer(w, 422, "error", "Answer both questions about the last seven nights.")
		return
	case r.PostFormValue("adult") != "1":
		answer(w, 422, "error", "Check the box to confirm you're 18 or older and in the US.")
		return
	case !back && over < 3:
		a.countSource(p.Source, "ineligible")
		answer(w, 422, "error", "This pilot is for people who stay on their phones past their stopping time three or more nights a week. It sounds like you already manage most nights, so we haven't kept your answers. The lamp is still yours to use.")
		return
	case subErr != nil:
		answer(w, 422, "error", "This browser didn't give us a way to reach you. Try again, or open the site in Chrome or Safari.")
		return
	case !a.St.Allow("ip:"+a.clientIP(r), 10, time.Hour, now) || !a.St.Allow("all", 200, 24*time.Hour, now):
		answer(w, 429, "error", "Too many tries from here right now. Try again in an hour.")
		return
	}

	err := a.St.Locked(func() error {
		if back {
			// Read again under the lock, then keep their history and answers.
			var err error
			if old, err = a.St.Participant(old.ID); err != nil {
				return err
			}
			old.TZ, old.Evening, old.QuietStart, old.QuietEnd = p.TZ, p.Evening, p.QuietStart, p.QuietEnd
			old.MorningOn, old.Morning = p.MorningOn, p.Morning
			old.Status, old.PauseUntil, old.Ignored, old.EligibleAt = pilot.Active, "", 0, now
			p = old
		}
		if err := a.St.SaveParticipant(p); err != nil {
			return err
		}
		var morning time.Time
		if p.MorningOn {
			morning = now
		}
		return a.St.SetDevice(p.ID, sub.Endpoint, raw, consentVersion, now, morning)
	})
	var tok string
	if err == nil {
		end, _ := time.Parse("2006-01-02", a.Pilot.PurgeOn)
		tok, err = a.St.NewToken(store.Token{ParticipantID: p.ID, Kind: "device", ExpiresAt: end})
		http.SetCookie(w, a.cookie(tok, max(1, int(end.Sub(now).Seconds()))))
	}
	if err != nil {
		answer(w, 500, "error", "That didn't save. Try once more.")
		return
	}
	// Proof that it works, while they are still looking.
	status := a.send(r.Context(), p.ID, "", "welcome", note{push: push.Message{Title: "Reminders are on",
		Body: a.firstText(p), URL: a.PublicURL + "/", Tag: "goodnight"}})
	next := "/on"
	if status != "sent" {
		next = "/on?check=1"
	}
	answer(w, 200, "next", next)
}

func (a *App) remindOn(w http.ResponseWriter, r *http.Request) {
	p, ok := a.member(r)
	if !ok {
		http.Redirect(w, r, "/remind", 303)
		return
	}
	v := view{Title: "Reminders are on", Light: "dim", NoIndex: true, P: p, Note: a.firstText(p)}
	if r.URL.Query().Get("check") != "" {
		v.Err = "The test notification didn't go through. Check that notifications are allowed for this app, then turn reminders on again."
	}
	a.render(w, 200, "on", v)
}

// me opens settings for this browser.
func (a *App) me(w http.ResponseWriter, r *http.Request) {
	p, ok := a.member(r)
	if !ok {
		http.Redirect(w, r, "/remind", 303)
		return
	}
	l, err := a.settingsLink(p.ID)
	if err != nil {
		a.fail(w, err)
		return
	}
	http.Redirect(w, r, l[len(a.PublicURL):], 303)
}

// device stores a renewed subscription. Browsers replace them now and then.
func (a *App) device(w http.ResponseWriter, r *http.Request) {
	p, ok := a.member(r)
	if !ok || p.Status == pilot.Stopped {
		http.Error(w, "no reminders here", 401)
		return
	}
	sub, raw, err := readSub(r)
	if err != nil {
		http.Error(w, "bad subscription", 400)
		return
	}
	if id, err := a.St.IDByDevice(sub.Endpoint); err == nil && id == p.ID {
		w.WriteHeader(204) // nothing changed
		return
	} else if err != nil && !errors.Is(err, store.ErrNotFound) {
		a.fail(w, err)
		return
	}
	var morning time.Time
	if p.MorningOn {
		morning = a.Now()
	}
	if err := a.St.SetDevice(p.ID, sub.Endpoint, raw, consentVersion, a.Now(), morning); err != nil {
		a.fail(w, err)
		return
	}
	w.WriteHeader(204)
}
