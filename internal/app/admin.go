package app

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"sort"
	"strings"

	"goodnight/internal/pilot"
)

type sourceRow struct {
	Name                                       string
	Visits, Ineligible, Signups, First, Repeat int
}
type feltRow struct {
	Name                        string
	Starts, Better, Same, Worse int
}

// Report is the validation page's numbers, one block per decision rule.
type Report struct {
	Statuses                           map[string]int
	Confirmed                          int
	FirstUse, FirstUseOf, FirstUseWait int
	Repeat, RepeatOf, RepeatWait       int
	Paired, WeekDone, Missing          int
	MedianBase, MedianWeek, MedianGain float64
	Sources                            []sourceRow
	Felt                               []feltRow
	Down                               map[string]int
	MorningsSent, MorningsUnanswered   int
	Concerns                           map[string]int
	Messages                           []msgRow
	Awake                              int
	Testers                            []testerRow
	Codes                              []string
	Days, From                         []trafficRow
	Everyone                           trafficRow
	Twilio                             []string // what a test of the settings found
	MissingAudio                       []string
}
type msgRow struct {
	Kind, Status, Error string
	N                   int
}

func median(v []int) float64 {
	if len(v) == 0 {
		return 0
	}
	v = slices.Clone(v)
	sort.Ints(v)
	m := len(v) / 2
	if len(v)%2 == 1 {
		return float64(v[m])
	}
	return float64(v[m-1]+v[m]) / 2
}

func (a *App) Report() (r Report, err error) {
	ps, err := a.St.Participants() // in order of confirmation
	if err != nil {
		return
	}
	all, err := a.St.Nights("")
	if err != nil {
		return
	}
	r.Statuses, r.Down, r.Concerns = map[string]int{}, map[string]int{}, map[string]int{}
	by := map[string][]pilot.Night{}
	for _, n := range all {
		by[n.ParticipantID] = append(by[n.ParticipantID], n)
	}
	src := map[string]*sourceRow{}
	row := func(s string) *sourceRow {
		if src[s] == nil {
			src[s] = &sourceRow{Name: s}
		}
		return src[s]
	}
	var base, week, gain []int
	for _, p := range ps {
		r.Statuses[string(p.Status)]++
		if p.ConfirmedAt.IsZero() {
			continue
		}
		r.Confirmed++
		sr := row(p.Source)
		sr.Signups++
		ns := by[p.ID]
		if len(ns) == 0 {
			if r.Confirmed <= 10 {
				r.FirstUseWait++
				r.RepeatWait++
			}
			continue
		}
		first := ns[0].Date
		age := 99 // after the purge there is no time zone, and every window is over
		if p.TZ != "" {
			age = pilot.DaysBetween(first, pilot.NightOf(a.Now().In(pilot.Loc(p.TZ))))
		}
		used, early := 0, false
		for _, n := range ns {
			d := pilot.DaysBetween(first, n.Date)
			if !n.StartedAt.IsZero() && d < 7 {
				used++
				early = early || d < 2
			}
		}
		if early {
			sr.First++
		}
		if used >= 3 {
			sr.Repeat++
		}
		// The thresholds are about the first 10 people. A window still open
		// counts only once it is decided.
		if r.Confirmed <= 10 {
			if early || age >= 2 {
				r.FirstUseOf++
			} else {
				r.FirstUseWait++
			}
			if early {
				r.FirstUse++
			}
			if used >= 3 || age >= 7 {
				r.RepeatOf++
			} else {
				r.RepeatWait++
			}
			if used >= 3 {
				r.Repeat++
			}
		}
		if p.Week1 >= 0 && p.Baseline >= 0 {
			r.Paired++
			base, week, gain = append(base, p.Baseline), append(week, p.Week1), append(gain, p.Week1-p.Baseline)
		}
		if (p.Week1 >= 0 && p.Baseline >= 0) || age >= 7 {
			r.WeekDone++
		}
	}
	r.Missing = r.WeekDone - r.Paired
	r.MedianBase, r.MedianWeek, r.MedianGain = median(base), median(week), median(gain)

	felt := map[string]*feltRow{}
	var order []string
	add := func(k, name string) { felt[k] = &feltRow{Name: name}; order = append(order, k) }
	add("mine", "My ritual")
	for _, c := range pilot.Clips {
		add(c.ID, pilot.ThemeName(c.Theme)+": "+c.Title)
	}
	for _, n := range all {
		if !n.MorningSentAt.IsZero() {
			r.MorningsSent++
			if n.AnsweredAt.IsZero() {
				r.MorningsUnanswered++
			}
		}
		if n.PhoneDown != "" {
			r.Down[n.PhoneDown]++
		}
		if n.Concern != "" {
			r.Concerns[n.Concern]++
		}
		k := n.Clip
		if n.Path == "mine" {
			k = "mine"
		}
		if f := felt[k]; f != nil {
			if !n.StartedAt.IsZero() {
				f.Starts++
			}
			switch n.Felt {
			case "better":
				f.Better++
			case "same":
				f.Same++
			case "worse":
				f.Worse++
			}
		}
	}
	for _, k := range order {
		if f := felt[k]; f.Starts > 0 {
			r.Felt = append(r.Felt, *f)
		}
	}
	if r.Testers, err = a.testers(ps, by); err != nil {
		return
	}
	if r.Days, r.From, r.Everyone, err = a.traffic(); err != nil {
		return
	}
	cs, err := a.St.Counts()
	if err != nil {
		return
	}
	for _, c := range cs {
		if s, ok := strings.CutPrefix(c.B, "code "); ok && c.A == "twilio" {
			r.Codes = append(r.Codes, fmt.Sprintf("%s: %d", s, c.N))
		}
		switch c.B {
		case "visit":
			row(c.A).Visits = c.N
		case "awake":
			r.Awake = c.N
		case "ineligible":
			row(c.A).Ineligible = c.N
		}
	}
	for _, s := range src {
		r.Sources = append(r.Sources, *s)
	}
	sort.Slice(r.Sources, func(i, j int) bool {
		if r.Sources[i].Signups != r.Sources[j].Signups {
			return r.Sources[i].Signups > r.Sources[j].Signups
		}
		return r.Sources[i].Name < r.Sources[j].Name
	})
	ms, err := a.St.MessageTally()
	for _, m := range ms {
		r.Messages = append(r.Messages, msgRow{m.A, m.B, m.C, m.N})
	}
	r.MissingAudio = a.MissingAudio()
	return
}

func (a *App) admin(w http.ResponseWriter, r *http.Request) {
	_, pass, _ := r.BasicAuth()
	got, want := sha256.Sum256([]byte(pass)), sha256.Sum256([]byte(a.AdminPass))
	if a.AdminPass == "" || subtle.ConstantTimeCompare(got[:], want[:]) != 1 {
		if pass != "" && !a.St.Allow("admin", 20, 60e9, a.Now()) {
			http.Error(w, "Too many attempts. Wait a minute.", 429)
			return
		}
		w.Header().Set("WWW-Authenticate", `Basic realm="Goodnight Minute"`)
		http.Error(w, "Sign in to see pilot results.", 401)
		return
	}
	rep, err := a.Report()
	if err != nil {
		a.fail(w, err)
		return
	}
	if d, ok := a.Verify.(interface {
		Diagnose(context.Context) []string
	}); ok {
		rep.Twilio = d.Diagnose(r.Context())
		slog.Info("twilio check", "found", strings.Join(rep.Twilio, " "))
	}
	a.render(w, 200, "admin", view{Title: "Pilot results", Light: "plain", NoIndex: true, Data: rep})
}
