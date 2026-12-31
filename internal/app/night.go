package app

import (
	"net/http"
	"time"

	"goodnight/internal/pilot"
	"goodnight/internal/store"
)

// The overnight card does two jobs. In the night it opens something quiet to
// listen to; once the night is over it opens the morning page and its notes.

type quiet struct {
	Label, Length string
	Clip          pilot.Clip
}

func quiets() []quiet {
	// Borrowed for the pilot: UC San Diego's recording, credited on the page,
	// non-commercial use only. Our lines don't match it, so none are shown.
	// Before charging anyone, replace audio/awake.mp3, pass pilot.Awake
	// unchanged and drop the credit from awake.html.
	long := pilot.Awake
	long.Cues = []pilot.Cue{}
	breath, _ := pilot.ClipByID("breathing-b")
	mind, _ := pilot.ClipByID("tomorrow-a")
	return []quiet{{"Slow body scan", "23 minutes", long}, {"Shorter body scan", "3 minutes", pilot.LongScan},
		{"Easy breathing", "1 minute", breath}, {"Quiet a busy mind", "1 minute", mind}}
}

func (a *App) awake(w http.ResponseWriter, r *http.Request) {
	p, ok := a.member(r)
	_, up := a.lastNight(p, ok, 5)
	a.render(w, 200, "awake", view{Title: "Need help sleeping?", Light: "dark", Data: quiets(), Here: up,
		Ask: ok && p.Status == pilot.Active && !a.St.Overnight(p.ID)})
}

// lastNight returns the night that is ending, if it is this person's morning:
// past the given hour, before noon, and that long after their reminder.
func (a *App) lastNight(p pilot.Participant, member bool, hour int) (n pilot.Night, ok bool) {
	if !member {
		return
	}
	now := a.Now().In(pilot.Loc(p.TZ))
	ns, _ := a.St.Nights(p.ID)
	if len(ns) == 0 || now.Hour() < hour || now.Hour() >= 12 {
		return
	}
	n = ns[len(ns)-1]
	return n, n.Date == pilot.NightOf(now)
}

// night is where the card leads.
func (a *App) night(w http.ResponseWriter, r *http.Request) {
	p, member := a.member(r)
	n, ok := a.lastNight(p, member, 5)
	up := r.URL.Query().Get("up") != "" // they said so themselves
	if !ok || (!up && a.Now().Sub(n.SentAt) < 8*time.Hour) {
		if member && a.Now().In(pilot.Loc(p.TZ)).Hour() == 12 {
			http.Redirect(w, r, "/", 303)
			return
		}
		http.Redirect(w, r, "/awake", 303)
		return
	}
	t, err := a.St.NewToken(store.Token{ParticipantID: p.ID, Kind: "morning", NightID: n.ID, ExpiresAt: a.Now().Add(10 * time.Hour)})
	if err != nil {
		a.fail(w, err)
		return
	}
	http.Redirect(w, r, "/n/"+t, 303)
}
