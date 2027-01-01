package app

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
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

// signIn makes this browser belong to a participant.
func (a *App) signIn(w http.ResponseWriter, pid string) error {
	end, _ := time.Parse("2006-01-02", a.Pilot.PurgeOn)
	tok, err := a.St.NewToken(store.Token{ParticipantID: pid, Kind: "device", ExpiresAt: end})
	if err == nil {
		http.SetCookie(w, a.cookie(tok, max(1, int(end.Sub(a.Now()).Seconds()))))
	}
	return err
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
	here := r.URL.Query().Get("here") != "" // signed in on another device
	if ok && !here && p.Status != pilot.Stopped && a.St.CountDevices(p.ID) > 0 {
		http.Redirect(w, r, "/me", 303)
		return
	}
	v := view{Title: "Evening reminder", Light: "lamp", NoIndex: true, P: p, Data: source(r.URL.Query().Get("src"))}
	if !ok {
		v.P = pilot.Participant{Evening: "22:00"}
		v.Note = a.closed()
	}
	v.Here = ok && here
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
	p := pilot.Participant{ID: store.NewID(), CreatedAt: now, ConfirmedAt: now, EligibleAt: now, Source: source(r.PostFormValue("src")),
		TZ: r.PostFormValue("tz"), Evening: r.PostFormValue("evening"), QuietEnd: "07:00", Ritual: pilot.RitualIdeas[0].Text,
		Morning: "08:00", Baseline: -1, Week1: -1, Status: pilot.Active}
	p.PhoneDown = p.Evening
	for _, t := range pilot.Themes {
		p.Themes = append(p.Themes, t.ID)
	}
	// Quiet hours start an hour after the reminder. Settings can change them.
	if m, err := pilot.Clock(p.Evening); err == nil {
		m = (m + 60) % (24 * 60)
		p.QuietStart = fmt.Sprintf("%02d:%02d", m/60, m%60)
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
		answer(w, 422, "error", "Your phone didn't tell us its time zone. Check its date and time settings, then try again.")
		return
	case timesErr != nil:
		answer(w, 422, "error", timesErr.Error())
		return
	case subErr != nil:
		answer(w, 422, "error", "This browser didn't give us a way to reach you. Try again, or open the site in Chrome or Safari.")
		return
	case !a.St.Allow("ip:"+a.clientIP(r), 20, time.Hour, now) || !a.St.Allow("all", 1000, 24*time.Hour, now):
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
			if old.Evening != p.Evening {
				old.Evening, old.QuietStart, old.QuietEnd = p.Evening, p.QuietStart, p.QuietEnd
			}
			old.TZ = p.TZ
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
	if err == nil {
		err = a.signIn(w, p.ID)
	}
	if err != nil {
		answer(w, 500, "error", "That didn't save. Try once more.")
		return
	}
	// Proof that it works, while they are still looking.
	status := a.send(r.Context(), p.ID, "", "welcome", note{only: [][]byte{raw}, push: push.Message{Title: "Reminders are on",
		Body: a.firstText(p), URL: a.PublicURL + "/"}})
	if status == "failed" && !back {
		// Apple or Google turned the address away, so nobody can be reached
		// there. A made-up one must not take up a place.
		if err := a.St.Delete(p.ID); err != nil {
			slog.Error("undo signup", "err", err)
		}
		http.SetCookie(w, a.cookie("", -1))
		answer(w, 422, "error", "Your phone didn't accept our test notification. Check that notifications are allowed for this app, then try again.")
		return
	}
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
	v := view{Title: "Reminders are on", Light: "dim", NoIndex: true, P: p, Note: a.firstText(p), Overnight: a.St.Overnight(p.ID)}
	if r.URL.Query().Get("check") != "" {
		v.Err = "The test notification didn't go through. Check that notifications are allowed for this app, then turn reminders on again."
	}
	a.render(w, 200, "on", v)
}

// test sends a notification now, so nobody has to wait for bedtime to find out.
func (a *App) test(w http.ResponseWriter, r *http.Request) {
	p, ok := a.member(r)
	if !ok {
		http.Redirect(w, r, "/remind", 303)
		return
	}
	next := "/on"
	if !a.St.Allow("test:"+p.ID, 6, time.Hour, a.Now()) || a.send(r.Context(), p.ID, "", "test", note{push: push.Message{
		Title: "This is a test", Body: "Your reminders will look like this.", URL: a.PublicURL + "/"}}) != "sent" {
		next = "/on?check=1"
	} else if r.PostFormValue("from") == "bell" {
		next = "/bell"
	}
	http.Redirect(w, r, next, 303)
}

// shown is the phone reporting that it displayed a notification.
func (a *App) shown(w http.ResponseWriter, r *http.Request) {
	if id := r.PostFormValue("id"); id != "" {
		a.Delivery(id, "delivered", "")
	}
	w.WriteHeader(204)
}

// me opens settings for this browser.
// earlier moves the evening reminder half an hour, for someone who keeps going
// to bed later than they meant to.
func (a *App) earlier(w http.ResponseWriter, r *http.Request) {
	p, ok := a.member(r)
	if !ok {
		answer(w, 401, "error", "Open Settings to change your reminder.")
		return
	}
	m, err := pilot.Clock(p.Evening)
	if err == nil {
		m = (m + 24*60 - 30) % (24 * 60)
		p.Evening = fmt.Sprintf("%02d:%02d", m/60, m%60)
		err = pilot.CheckTimes(p)
	}
	if err != nil {
		answer(w, 422, "error", "Your reminder is already as early as it can go.")
		return
	}
	now := a.Now()
	if err := a.update(p.ID, func(q *pilot.Participant) { q.Evening, q.EligibleAt = p.Evening, now }); err != nil {
		slog.Error("earlier", "err", err)
		answer(w, 500, "error", "That didn't save. You can change the time in Settings.")
		return
	}
	answer(w, 200, "at", pilot.Pretty(p.Evening))
}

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
	// The address this one replaces, so the same phone isn't counted twice.
	if was := r.PostFormValue("old"); was != "" && was != sub.Endpoint {
		if id, err := a.St.IDByDevice(was); err == nil && id == p.ID {
			if err := a.St.DropEndpoint(was); err != nil {
				a.fail(w, err)
				return
			}
		}
	}
	// Follow the phone's clock, so a trip doesn't move bedtime.
	if tz := r.PostFormValue("tz"); validZone(tz) && tz != p.TZ {
		if err := a.update(p.ID, func(p *pilot.Participant) { p.TZ = tz }); err != nil {
			a.fail(w, err)
			return
		}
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

// dueQuestion names the one question this person could be asked now, if any.
func (a *App) dueQuestion(p pilot.Participant) string {
	now := a.Now()
	if pilot.StartDue(p, now) {
		return "start"
	}
	if ns, _ := a.St.Nights(p.ID); len(ns) > 0 && pilot.WeekDue(p, ns[0].Date, pilot.NightOf(now.In(pilot.Loc(p.TZ)))) {
		return "week"
	}
	return ""
}

// asking is dueQuestion for the home page, where questions wait for daytime.
func (a *App) asking(p pilot.Participant) string {
	if h := a.Now().In(pilot.Loc(p.TZ)).Hour(); h < 6 || h >= 17 || p.Status == pilot.Stopped {
		return ""
	}
	return a.dueQuestion(p)
}

func (a *App) question(w http.ResponseWriter, r *http.Request) {
	p, ok := a.member(r)
	if !ok || a.dueQuestion(p) == "" {
		http.Redirect(w, r, "/", 303)
		return
	}
	t, err := a.St.NewToken(store.Token{ParticipantID: p.ID, Kind: "settings", ExpiresAt: a.Now().Add(time.Hour)})
	if err != nil {
		a.fail(w, err)
		return
	}
	http.Redirect(w, r, "/n/"+t+"/week", 303)
}

// morningOn adds the optional morning question, with its own consent.
func (a *App) morningOn(w http.ResponseWriter, r *http.Request) {
	p, ok := a.member(r)
	if !ok {
		http.Redirect(w, r, "/remind", 303)
		return
	}
	err := a.update(p.ID, func(p *pilot.Participant) {
		p.MorningOn, p.Morning = true, "08:00"
		if m, _ := pilot.Clock(p.Morning); pilot.InQuiet(m, p.QuietStart, p.QuietEnd) {
			p.QuietEnd = p.Morning
		}
	})
	if err == nil {
		err = a.St.SetMorningConsent(p.ID, a.Now())
	}
	if err != nil {
		a.fail(w, err)
		return
	}
	http.Redirect(w, r, "/on", 303)
}

// saveDevice stores a subscription that has already been checked.
func (a *App) saveDevice(p pilot.Participant, raw []byte) error {
	var sub push.Subscription
	if err := json.Unmarshal(raw, &sub); err != nil {
		return err
	}
	var morning time.Time
	if p.MorningOn {
		morning = a.Now()
	}
	return a.St.SetDevice(p.ID, sub.Endpoint, raw, consentVersion, a.Now(), morning)
}

// overnight turns the card for wakeful nights on or off.
func (a *App) overnight(w http.ResponseWriter, r *http.Request) {
	p, ok := a.member(r)
	if !ok {
		http.Redirect(w, r, "/remind", 303)
		return
	}
	if err := a.St.SetOvernight(p.ID, r.PostFormValue("on") == "1"); err != nil {
		a.fail(w, err)
		return
	}
	next := "/me"
	switch r.PostFormValue("from") {
	case "awake", "on":
		next = "/" + r.PostFormValue("from")
	}
	http.Redirect(w, r, next, 303)
}
