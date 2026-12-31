package app

import (
	"net/http"
	"strconv"
	"time"

	"goodnight/internal/pilot"
	"goodnight/internal/store"
)

// The bell on the home page lists what this phone was sent, whether it said it
// showed each one, and what comes next.

// words are what each kind of notification says.
func words(kind string) (title, body string) {
	switch kind {
	case "evening":
		return "Ready to wind down?", "Your minute is here when you want it."
	case "gentle":
		return "Your evening minute is here if you'd like it", "If not, we'll stay quiet."
	case "morning":
		return "How did last night go?", "One quick question, only if you feel like it."
	case "night":
		return "Need help sleeping?", "Tap for something quiet. In the morning, tap to note how you slept."
	case "welcome":
		return "Reminders are on", ""
	case "test":
		return "This is a test", "Your reminders will look like this."
	}
	return "The Goodnight Minute", ""
}

type bellItem struct {
	ID, Title, Body, When, State string
	New, Open                    bool // Open: tapping it still leads somewhere
}

type bellData struct {
	Next  []bellItem
	Items []bellItem
}

func when(t, now time.Time) string {
	day := t.Format("Monday, January 2")
	switch pilot.DaysBetween(now.Format("2006-01-02"), t.Format("2006-01-02")) {
	case 0:
		day = "Today"
	case 1:
		day = "Tomorrow"
	case -1:
		day = "Yesterday"
	}
	return day + " at " + t.Format("3:04 PM")
}

// current reports whether a message's link would still open something.
func (a *App) current(m store.Message, now time.Time) (pilot.Night, bool) {
	if m.NightID == "" {
		return pilot.Night{}, false
	}
	n, err := a.St.Night(m.NightID)
	return n, err == nil && n.ParticipantID == m.ParticipantID && n.Date == pilot.NightOf(now)
}

func (a *App) coming(p pilot.Participant, now time.Time) (out []bellItem) {
	if p.Status != pilot.Active {
		s := "No reminders until you turn them back on."
		if p.PauseUntil != "" {
			if d, err := time.Parse("2006-01-02", p.PauseUntil); err == nil {
				s = "Nothing until " + d.Format("Monday, January 2") + "."
			}
		}
		return []bellItem{{Title: s}}
	}
	if ns, _ := a.St.Nights(p.ID); p.MorningOn && len(ns) > 0 {
		n := ns[len(ns)-1]
		at := pilot.At(n.Date, p.Morning, now.Location())
		if n.Reached() && n.MorningSentAt.IsZero() && n.AnsweredAt.IsZero() && at.After(now) {
			t, _ := words("morning")
			out = append(out, bellItem{Title: t, When: when(at, now)})
		}
	}
	if at, ok := pilot.NextEvening(a.Pilot, p, now); ok {
		t, _ := words("evening")
		out = append(out, bellItem{Title: t, When: when(at, now)})
	}
	return
}

func (a *App) bell(w http.ResponseWriter, r *http.Request) {
	p, ok := a.member(r)
	if !ok {
		http.Redirect(w, r, "/remind", 303)
		return
	}
	now := a.Now().In(pilot.Loc(p.TZ))
	ms, err := a.St.MessagesFor(p.ID, 20)
	if err != nil {
		a.fail(w, err)
		return
	}
	d, fresh := bellData{Next: a.coming(p, now)}, a.St.Unread(p.ID)
	for i, m := range ms {
		b := bellItem{ID: m.ID, When: when(m.At.In(now.Location()), now), New: i < fresh}
		b.Title, b.Body = words(m.Kind)
		_, b.Open = a.current(m, now)
		switch m.Status {
		case "delivered":
			b.State = "Shown on your phone"
		case "sent":
			b.State = "Sent, not confirmed by your phone"
		case "failed":
			b.State = "Didn't go through"
		default:
			b.State = "May not have gone through"
		}
		d.Items = append(d.Items, b)
	}
	a.St.SetSeen(p.ID, now)
	a.render(w, 200, "bell", view{Title: "Notifications", Light: "dim", NoIndex: true, P: p, Data: d})
}

// bellOpen follows an entry, with a fresh link because only hashes are kept.
func (a *App) bellOpen(w http.ResponseWriter, r *http.Request) {
	p, ok := a.member(r)
	if !ok {
		http.Redirect(w, r, "/remind", 303)
		return
	}
	now := a.Now().In(pilot.Loc(p.TZ))
	ms, _ := a.St.MessagesFor(p.ID, 20)
	for _, m := range ms {
		if m.ID != r.PathValue("id") {
			continue
		}
		n, live := a.current(m, now)
		if !live {
			break
		}
		if m.Kind == "night" {
			http.Redirect(w, r, "/night", 303)
			return
		}
		t, err := a.St.NewToken(store.Token{ParticipantID: p.ID, Kind: m.Kind, NightID: n.ID, ExpiresAt: pilot.At(n.Date, "11:59", now.Location())})
		if err != nil {
			a.fail(w, err)
			return
		}
		to := "/n/" + t
		if m.Kind != "morning" {
			to += tonightFirst(p)
		}
		http.Redirect(w, r, to, 303)
		return
	}
	http.Redirect(w, r, "/bell", 303)
}

func (a *App) bellCount(w http.ResponseWriter, r *http.Request) {
	n := 0
	if p, ok := a.member(r); ok {
		n = a.St.Unread(p.ID)
	}
	w.Header().Set("Cache-Control", "no-store")
	answer(w, 200, "unread", strconv.Itoa(n))
}

func (a *App) bellSeen(w http.ResponseWriter, r *http.Request) {
	if p, ok := a.member(r); ok {
		a.St.SetSeen(p.ID, a.Now())
	}
	w.WriteHeader(204)
}

func (a *App) bellClear(w http.ResponseWriter, r *http.Request) {
	if p, ok := a.member(r); ok {
		if err := a.St.Clear(p.ID, a.Now()); err != nil {
			a.fail(w, err)
			return
		}
	}
	http.Redirect(w, r, "/bell", 303)
}
