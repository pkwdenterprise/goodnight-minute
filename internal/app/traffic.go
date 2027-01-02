package app

import (
	"net/http"
	"regexp"
	"sort"
	"time"

	"goodnight/internal/pilot"
)

// Traffic is counted without knowing who anyone is. Each browser remembers what
// it has already reported, and reports each step once a day with no ID. So the
// numbers are devices, not page views, and nothing here can follow a person.

// steps are what a visitor can do, in the order they usually do it.
// Look is getting past the introduction. Try is the first of playing a minute,
// playing something at night, or turning on reminders. Asked is the question
// after the minute; yes and calendar are what came of it.
var steps = []string{"visit", "look", "try", "start", "finish", "night", "asked", "yes", "calendar", "remind", "join", "app"}

// automatic is the source for visits by programs: Vercel photographs the site
// after each update, and search engines and scanners look in.
const automatic = "automatic"

// A Cubot is a phone, so "ubot" isn't a robot.
var robot = regexp.MustCompile(`(?i)[^u]bot\b|crawl|spider|headless|screenshot|vercel|lighthouse|preview|curl|python|monitor`)

type trafficRow struct {
	Name string
	New  int
	N    map[string]int
}

func trafficDay(t time.Time) string {
	return t.In(pilot.Loc("America/Los_Angeles")).Format("2006-01-02")
}

func (a *App) did(w http.ResponseWriter, r *http.Request) {
	defer w.WriteHeader(204)
	event := r.PostFormValue("step")
	known := false
	for _, s := range steps {
		known = known || s == event
	}
	if !known || a.Trial || !a.St.Allow("did:"+a.clientIP(r), 120, time.Hour, a.Now()) {
		return
	}
	src := source(r.PostFormValue("src"))
	if r.PostFormValue("auto") != "" || r.UserAgent() == "" || robot.MatchString(r.UserAgent()) {
		a.St.CountStep(trafficDay(a.Now()), automatic, event, false)
		return
	}
	seen := map[string]bool{}
	all, _ := a.St.Steps()
	for _, x := range all {
		seen[x.Source] = true
	}
	if !seen[src] && len(seen) >= 50 {
		src = "other" // made-up sources can't fill the table
	}
	a.St.CountStep(trafficDay(a.Now()), src, event, r.PostFormValue("first") == "1")
}

// Left is how many devices came and never tried anything.
func (t trafficRow) Left() int { return max(0, t.N["visit"]-t.N["try"]) }

// traffic sums the counts by day, and by where people first came from.
func (a *App) traffic() (days, sources []trafficRow, total trafficRow, err error) {
	all, err := a.St.Steps()
	if err != nil {
		return
	}
	total = trafficRow{Name: "Everyone", N: map[string]int{}}
	byDay, bySrc := map[string]*trafficRow{}, map[string]*trafficRow{}
	get := func(m map[string]*trafficRow, k string) *trafficRow {
		if m[k] == nil {
			m[k] = &trafficRow{Name: k, N: map[string]int{}}
		}
		return m[k]
	}
	for _, x := range all {
		if x.Source == automatic {
			if x.Event == "visit" {
				total.New += x.N // not people, so shown apart
			}
			continue
		}
		d := get(byDay, x.Day)
		d.N[x.Event] += x.N
		if x.Event == "visit" {
			d.New += x.Firsts
		}
		get(bySrc, x.Source).N[x.Event] += x.Firsts
		total.N[x.Event] += x.Firsts
	}
	for _, d := range byDay {
		days = append(days, *d)
	}
	sort.Slice(days, func(i, j int) bool { return days[i].Name > days[j].Name })
	days = days[:min(len(days), 14)]
	for i := range days {
		if t, e := time.Parse("2006-01-02", days[i].Name); e == nil {
			days[i].Name = t.Format("Mon Jan 2")
		}
	}
	for _, s := range bySrc {
		sources = append(sources, *s)
	}
	sort.Slice(sources, func(i, j int) bool {
		if sources[i].N["visit"] != sources[j].N["visit"] {
			return sources[i].N["visit"] > sources[j].N["visit"]
		}
		return sources[i].Name < sources[j].Name
	})
	return
}
