package app

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"goodnight/internal/pilot"
	"goodnight/internal/sms"
	"goodnight/internal/store"
)

// Coming back a second night. When the minute ends, the dark screen asks once
// whether to do it again tomorrow. Someone who says yes picks a time and how to
// be reminded: a text, a nightly event in their own calendar, or a notification.
// Only the last one can need the app installed.

const textConsent = "text-2027-01-02"

// TextReady reports whether reminders by text can be signed up for.
func (a *App) TextReady() bool { return a.SMS != nil && a.Verify != nil }

// eveningField reads a reminder time from an address, or falls back to 10 PM.
func eveningField(r *http.Request) string {
	at := r.URL.Query().Get("at")
	p := pilot.Participant{Evening: at, QuietStart: "04:00", QuietEnd: "07:00", Morning: "08:00"}
	if _, err := pilot.Clock(at); err != nil || pilot.CheckTimes(p) != nil {
		return "22:00"
	}
	return at
}

func (a *App) tomorrow(w http.ResponseWriter, r *http.Request) {
	if p, ok := a.member(r); ok && p.Status != pilot.Stopped {
		http.Redirect(w, r, "/me", 303)
		return
	}
	a.render(w, 200, "tomorrow", view{Title: "Same again tomorrow?", Light: "dim", NoIndex: true,
		P: pilot.Participant{Evening: eveningField(r)}, Data: source(r.URL.Query().Get("src")), Note: a.closed()})
}

// calendar is a nightly event for the phone's own calendar, ending with the
// pilot. Times have no zone on purpose: 10 PM stays 10 PM wherever they are.
func (a *App) calendar(w http.ResponseWriter, r *http.Request) {
	at := eveningField(r)
	m, _ := pilot.Clock(at)
	today := a.Now().In(pilot.Loc("America/New_York")).Format("2006-01-02")
	on := r.URL.Query().Get("on")
	if _, err := time.Parse("2006-01-02", on); err != nil || on < pilot.AddDays(today, -1) || on > pilot.AddDays(today, 7) {
		on = pilot.AddDays(today, 1)
	}
	last := a.Pilot.End
	if m < 12*60 { // after midnight still belongs to the night before
		last = pilot.AddDays(last, 1)
	}
	if on > last {
		a.render(w, 410, "message", view{Title: "The pilot has ended", Light: "dim", NoIndex: true, Note: "There are no more nights to remind you about. Thank you for trying it."})
		return
	}
	stamp := func(day string, min int) string {
		return fmt.Sprintf("%sT%02d%02d00", strings.ReplaceAll(day, "-", ""), min/60, min%60)
	}
	link := a.PublicURL + "/?src=calendar"
	lines := []string{
		"BEGIN:VCALENDAR", "VERSION:2.0", "PRODID:-//The Goodnight Minute//EN", "CALSCALE:GREGORIAN", "METHOD:PUBLISH",
		"BEGIN:VEVENT", "UID:evening-minute@" + a.Host(), "DTSTAMP:" + a.Now().UTC().Format("20060102T150405Z"),
		"DTSTART:" + stamp(on, m), "DURATION:PT5M", "RRULE:FREQ=DAILY;UNTIL=" + stamp(last, m),
		"SUMMARY:Your goodnight minute", "DESCRIPTION:Pull the cord and unwind: " + link, "URL:" + link, "TRANSP:TRANSPARENT",
		"BEGIN:VALARM", "ACTION:DISPLAY", "DESCRIPTION:Your goodnight minute", "TRIGGER:PT0S", "END:VALARM",
		"END:VEVENT", "END:VCALENDAR", "",
	}
	w.Header().Set("Content-Type", "text/calendar; charset=utf-8")
	w.Header().Set("Content-Disposition", `inline; filename="goodnight.ics"`)
	w.Header().Set("Cache-Control", "no-store")
	w.Write([]byte(strings.Join(lines, "\r\n")))
}

// textPage is the signup for reminders by text. It can be read before texting
// is switched on, because the carriers' reviewers have to see it first.
func (a *App) textPage(w http.ResponseWriter, r *http.Request) {
	if p, ok := a.member(r); ok && p.Status != pilot.Stopped {
		http.Redirect(w, r, "/me", 303)
		return
	}
	v := view{Title: "A text each evening", Light: "dim", P: pilot.Participant{Evening: eveningField(r)}, Data: source(r.URL.Query().Get("src")), Note: a.closed()}
	if v.Note == "" && !a.TextReady() {
		v.Note = "Reminders by text aren't open yet. This is how signing up will work."
	}
	a.render(w, 200, "text", v)
}

// newcomer is a participant with everything but a way to reach them.
func newcomer(r *http.Request, now time.Time) pilot.Participant {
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
	return p
}

// textSave finishes a signup by text. The code already proved the number is
// theirs, so nobody can sign up someone else.
func (a *App) textSave(w http.ResponseWriter, r *http.Request) {
	now, phone := a.Now(), sms.Normalize(r.PostFormValue("phone"))
	p := newcomer(r, now)
	timesErr := pilot.CheckTimes(p)
	switch {
	case !a.TextReady():
		answer(w, 422, "error", "Reminders by text aren't open yet.")
		return
	case r.PostFormValue("consent") != "1":
		answer(w, 422, "error", "Check the box so we can text you.")
		return
	case !validZone(p.TZ):
		answer(w, 422, "error", "Your phone didn't tell us its time zone. Check its date and time settings, then try again.")
		return
	case timesErr != nil:
		answer(w, 422, "error", timesErr.Error())
		return
	case !a.proven(phone, r.PostFormValue("proof")):
		answer(w, 422, "error", "Confirm your number again. The last code has run out.")
		return
	case !a.St.Allow("ip:"+a.clientIP(r), 20, time.Hour, now) || !a.St.Allow("all", 1000, 24*time.Hour, now):
		answer(w, 429, "error", "Too many tries from here right now. Try again in an hour.")
		return
	}
	bad, next, fresh := "", "/on", false
	err := a.St.Locked(func() error {
		id, err := a.St.IDByPhone(phone)
		if errors.Is(err, store.ErrNotFound) {
			if owner, err := a.St.IDByPerson(phone); err == nil {
				// They gave this number with a profile, and get notifications already.
				p.ID, next = owner, "/remind?here=1"
				return nil
			} else if !errors.Is(err, store.ErrNotFound) {
				return err
			}
			if bad = a.closed(); bad != "" {
				return nil
			}
			fresh = true
			if err := a.St.SaveParticipant(p); err != nil {
				return err
			}
			return a.St.AddContact(p.ID, phone, textConsent, now, time.Time{})
		}
		if err != nil {
			return err
		}
		old, err := a.St.Participant(id)
		if err != nil {
			return err
		}
		if old.Status == pilot.Stopped {
			bad = "You ended texts to this number. To turn them back on, text START to " + a.Number + "."
			return nil
		}
		if old.Status == pilot.Pending {
			old.ConfirmedAt = now
		}
		old.Evening, old.QuietStart, old.QuietEnd, old.TZ = p.Evening, p.QuietStart, p.QuietEnd, p.TZ
		old.Status, old.PauseUntil, old.Ignored, old.EligibleAt = pilot.Active, "", 0, now
		p = old
		return a.St.SaveParticipant(p)
	})
	if err == nil && bad == "" && next == "/on" {
		// Carriers want the first text to say all of this.
		status := a.send(r.Context(), p.ID, "", "welcome", note{text: "The Goodnight Minute: You're set for one text each evening at " + pilot.Pretty(p.Evening) +
			". Msg & data rates may apply. Reply HELP for help, STOP to end."})
		if status == "failed" {
			bad = "We couldn't text that number. Check it, or write to " + a.Support + "."
			if fresh {
				if err := a.St.Delete(p.ID); err != nil {
					slog.Error("undo signup", "err", err)
				}
			}
		}
	}
	if err == nil && bad == "" {
		err = a.signIn(w, p.ID)
	}
	switch {
	case err != nil:
		slog.Error("text signup", "err", err)
		answer(w, 500, "error", "That didn't save. Try once more.")
	case bad != "":
		answer(w, 422, "error", bad)
	default:
		answer(w, 200, "next", next)
	}
}
