// Package pilot holds the rules of the pilot: when a text may go out, what
// happens after ignored invitations, and which ritual to suggest. Everything
// here is a pure function of its inputs, so the rules can be tested without a
// database, a phone number or a clock.
package pilot

import (
	"fmt"
	"hash/fnv"
	"sort"
	"time"
)

// Config is the pilot calendar. Dates are "2006-01-02" and are read in each
// participant's own time zone.
type Config struct {
	Start       string // first date a text may go out
	End         string // last date a text may go out
	EnrollClose string // last date someone can join
	PurgeOn     string // identifiable data is removed on this date
	Cap         int    // most participants allowed right now
}

type Status string

const (
	Pending Status = "pending" // signed up on the web, has not replied YES
	Active  Status = "active"
	Paused  Status = "paused"  // the person asked for a break
	Resting Status = "resting" // two ignored invitations, three quiet days
	Waiting Status = "waiting" // gentle invitation ignored; silent until they return
	Stopped Status = "stopped" // STOP. Overrides everything.
)

type Participant struct {
	ID          string
	CreatedAt   time.Time
	ConfirmedAt time.Time
	Source      string
	TZ          string
	Evening     string // "22:30"
	QuietStart  string
	QuietEnd    string
	Path        string // mine, guide, surprise or ""
	Ritual      string
	Themes      []string
	MorningOn   bool
	Morning     string
	PhoneDown   string // intended phone-down time
	Baseline    int    // nights out of seven before joining; -1 when unanswered
	Week1       int    // same question after seven nights; -1 when unanswered
	Status      Status
	PauseUntil  string // night the pause ends; "" means until they say so
	Ignored     int
	EligibleAt  time.Time // nothing scheduled before this moment is sent
}

// Night is one invitation and everything that followed it.
type Night struct {
	ID            string
	ParticipantID string
	Date          string
	Gentle        bool
	SentAt        time.Time
	SendStatus    string // sending, sent, delivered, failed, unknown
	EngagedAt     time.Time
	Path          string
	Clip          string
	StartedAt     time.Time
	DoneAt        time.Time
	SkippedAt     time.Time
	MorningSentAt time.Time
	PhoneDown     string // yes, no, already, skipped
	Tried         string // yes, no
	Felt          string // better, same, worse
	Concern       string // pressure, unwanted, scrolling
	AnsweredAt    time.Time
}

// Reached reports whether the invitation plausibly got to the phone. Only
// those can count as ignored.
func (n Night) Reached() bool { return n.SendStatus == "sent" || n.SendStatus == "delivered" }

type Action int

const (
	None Action = iota
	SendEvening
	SendGentle
	SendMorning
	StartRest // second ignored invitation: go quiet for three days
	StartWait // gentle invitation ignored: go quiet until they return
)

const (
	eveningGrace = 30 * time.Minute // a late server skips the night rather than texting late
	morningGrace = 60 * time.Minute
	RestNights   = 3
	dateFmt      = "2006-01-02"
)

func Loc(tz string) *time.Location {
	l, err := time.LoadLocation(tz)
	if err != nil {
		l, _ = time.LoadLocation("America/New_York")
	}
	return l
}

// Clock turns "22:30" into minutes after midnight.
func Clock(s string) (int, error) {
	t, err := time.Parse("15:04", s)
	if err != nil {
		return 0, err
	}
	return t.Hour()*60 + t.Minute(), nil
}

// Pretty turns "22:30" into "10:30 PM".
func Pretty(s string) string {
	t, err := time.Parse("15:04", s)
	if err != nil {
		return s
	}
	return t.Format("3:04 PM")
}

// NightOf names the night a local moment belongs to. Nights run noon to noon,
// so 12:30 AM on the 6th is still the night of the 5th.
func NightOf(local time.Time) string {
	if local.Hour() < 12 {
		local = local.AddDate(0, 0, -1)
	}
	return local.Format(dateFmt)
}

func AddDays(date string, n int) string {
	t, _ := time.Parse(dateFmt, date)
	return t.AddDate(0, 0, n).Format(dateFmt)
}

func DaysBetween(a, b string) int {
	x, _ := time.Parse(dateFmt, a)
	y, _ := time.Parse(dateFmt, b)
	return int(y.Sub(x).Hours() / 24)
}

// At is the moment a local clock time falls during a given night. Times
// before noon belong to the following calendar day.
func At(night, clock string, loc *time.Location) time.Time {
	m, _ := Clock(clock)
	d, _ := time.Parse(dateFmt, night)
	if m < 12*60 {
		d = d.AddDate(0, 0, 1)
	}
	return time.Date(d.Year(), d.Month(), d.Day(), m/60, m%60, 0, 0, loc)
}

// InQuiet reports whether a clock time falls in [start, end), wrapping past
// midnight when needed. Equal start and end means no quiet hours.
func InQuiet(minute int, start, end string) bool {
	s, e1 := Clock(start)
	e, e2 := Clock(end)
	if e1 != nil || e2 != nil {
		return true // unreadable quiet hours fail safe: send nothing
	}
	if s <= e {
		return minute >= s && minute < e
	}
	return minute >= s || minute < e
}

func quietNow(p Participant, local time.Time) bool {
	return InQuiet(local.Hour()*60+local.Minute(), p.QuietStart, p.QuietEnd)
}

func (c Config) open(local time.Time) bool {
	d := local.Format(dateFmt)
	return d >= c.Start && d <= c.End
}

// Decide says what, if anything, to do for one participant right now. last is
// their most recent night, or nil.
func Decide(c Config, p Participant, last *Night, now time.Time) (Action, string) {
	loc := Loc(p.TZ)
	local := now.In(loc)
	night := NightOf(local)

	switch p.Status {
	case Active:
	case Paused, Resting:
		if p.PauseUntil == "" || night < p.PauseUntil {
			return None, night
		}
	default: // pending, waiting, stopped
		return None, night
	}
	if !c.open(local) || quietNow(p, local) {
		return None, night
	}

	// Morning follow-up on last night. Once, and never after an unopened
	// gentle invitation.
	if p.Status == Active && p.MorningOn && last != nil && last.Date == night && local.Hour() < 12 {
		at := At(night, p.Morning, loc)
		m, _ := Clock(p.Morning)
		if m < 12*60 && due(now, at, morningGrace, p.EligibleAt) && last.Reached() &&
			last.MorningSentAt.IsZero() && last.AnsweredAt.IsZero() &&
			!(last.Gentle && last.EngagedAt.IsZero()) {
			return SendMorning, night
		}
	}

	at := At(night, p.Evening, loc)
	if !due(now, at, eveningGrace, p.EligibleAt) || (last != nil && last.Date >= night) {
		return None, night
	}
	if p.Status == Resting {
		return SendGentle, night
	}
	if p.Status == Active && ignored(p, last) {
		if last.Gentle {
			return StartWait, night
		}
		if p.Ignored+1 >= 2 {
			return StartRest, night
		}
	}
	return SendEvening, night
}

// ignored reports whether the last invitation arrived and got no response.
// Resuming or saving settings since then counts as a response.
func ignored(p Participant, n *Night) bool {
	return n != nil && n.Reached() && n.EngagedAt.IsZero() && !n.SentAt.Before(p.EligibleAt)
}

// IgnoredAfter is the running count of ignored invitations once last night is
// taken into account. An invitation that never arrived leaves it unchanged.
func IgnoredAfter(p Participant, last *Night) int {
	switch {
	case last == nil:
		return p.Ignored
	case ignored(p, last):
		return p.Ignored + 1
	case last.Reached():
		return 0
	}
	return p.Ignored
}

func due(now, at time.Time, grace time.Duration, eligible time.Time) bool {
	return !now.Before(at) && now.Before(at.Add(grace)) && !at.Before(eligible)
}

// NextEvening is the next night an invitation could go out, for telling people
// what to expect.
func NextEvening(c Config, p Participant, now time.Time) (time.Time, bool) {
	loc := Loc(p.TZ)
	n := NightOf(now.In(loc))
	if n < AddDays(c.Start, -1) {
		n = AddDays(c.Start, -1)
	}
	for i := 0; i < 60; i, n = i+1, AddDays(n, 1) {
		at := At(n, p.Evening, loc)
		if at.Before(now) || !c.open(at) {
			continue
		}
		return at, true
	}
	return time.Time{}, false
}

// CheckTimes validates a schedule and returns a message a person can act on.
func CheckTimes(p Participant) error {
	ev, err := Clock(p.Evening)
	if err != nil || (ev > 3*60 && ev < 17*60) {
		return fmt.Errorf("Choose an evening time between 5:00 PM and 3:00 AM.")
	}
	if _, err := Clock(p.QuietStart); err != nil {
		return fmt.Errorf("Choose when your quiet hours start.")
	}
	if _, err := Clock(p.QuietEnd); err != nil {
		return fmt.Errorf("Choose when your quiet hours end.")
	}
	if InQuiet(ev, p.QuietStart, p.QuietEnd) {
		return fmt.Errorf("Your evening reminder at %s falls inside your quiet hours. Move one of them.", Pretty(p.Evening))
	}
	if p.MorningOn {
		m, err := Clock(p.Morning)
		if err != nil || m < 5*60 || m >= 12*60 {
			return fmt.Errorf("Choose a morning time between 5:00 AM and 11:59 AM.")
		}
		if InQuiet(m, p.QuietStart, p.QuietEnd) {
			return fmt.Errorf("Your morning check-in at %s falls inside your quiet hours. Move one of them.", Pretty(p.Morning))
		}
	}
	return nil
}

// ---- suggestions ----

// Order puts the paths in the order tonight's page shows them. The saved
// preference leads. A path that made the last two nights feel worse drops to
// the end; one that recently helped moves up.
func Order(p Participant, history []Night) []string {
	paths := []string{"mine", "guide", "surprise"}
	score := map[string]int{}
	if p.Path != "" {
		score[p.Path] += 5
	}
	worse := map[string]int{}
	seen := map[string]int{}
	for i := len(history) - 1; i >= 0; i-- {
		n := history[i]
		if n.Path == "" || n.Felt == "" || seen[n.Path] == 2 {
			continue
		}
		seen[n.Path]++
		switch n.Felt {
		case "better":
			score[n.Path] += 2
		case "worse":
			worse[n.Path]++
		}
	}
	for k, w := range worse {
		if w == 2 {
			score[k] -= 20
		}
	}
	sort.SliceStable(paths, func(i, j int) bool { return score[paths[i]] > score[paths[j]] })
	return paths
}

// WeekTheme is the theme recorded for a date. Outside January it falls back to
// the nearest week, so the pages work during testing.
func WeekTheme(night string) string {
	switch {
	case night < "2027-01-08":
		return "breathing"
	case night < "2027-01-15":
		return "tension"
	case night < "2027-01-22":
		return "good-moment"
	}
	return "tomorrow"
}

func lastClip(history []Night, theme string) string {
	for i := len(history) - 1; i >= 0; i-- {
		if c, ok := ClipByID(history[i].Clip); ok && (theme == "" || c.Theme == theme) {
			return c.ID
		}
	}
	return ""
}

// GuideClip takes turns through the versions of this week's theme.
func GuideClip(night string, history []Night) Clip {
	theme := WeekTheme(night)
	prev := lastClip(history, theme)
	var versions []Clip
	next := 0
	for _, c := range Clips {
		if c.Theme == theme {
			versions = append(versions, c)
			if c.ID == prev {
				next = len(versions)
			}
		}
	}
	return versions[next%len(versions)]
}

// SurpriseClip picks from the allowed themes. It avoids the last one played
// and anything that left the person feeling worse. The choice is fixed for the
// night, so reloading the page is not a slot machine.
func SurpriseClip(p Participant, night string, history []Night) Clip {
	allowed := map[string]bool{}
	for _, t := range p.Themes {
		allowed[t] = true
	}
	bad := map[string]bool{lastClip(history, ""): true}
	for _, n := range history {
		if n.Felt == "worse" {
			bad[n.Clip] = true
		}
	}
	var pool, fallback []Clip
	for _, c := range Clips {
		if len(allowed) > 0 && !allowed[c.Theme] {
			continue
		}
		fallback = append(fallback, c)
		if !bad[c.ID] {
			pool = append(pool, c)
		}
	}
	if len(pool) == 0 {
		pool = fallback
	}
	if len(pool) == 0 {
		pool = Clips
	}
	h := fnv.New32a()
	h.Write([]byte(p.ID + night))
	return pool[int(h.Sum32()%uint32(len(pool)))]
}

// CardDue reports whether to leave the overnight card: an hour after the
// evening reminder, when most people are done with their phone, and not so late
// that it could be what wakes them.
func CardDue(last *Night, now time.Time) bool {
	if last == nil || last.SentAt.IsZero() || !last.Reached() || last.Date != NightOf(now) {
		return false
	}
	d := now.Sub(last.SentAt)
	return d >= time.Hour && d < 2*time.Hour
}

// StartDue reports whether to ask what a week was like before joining. Nobody
// is asked at signup or at bedtime; after the first week it is too late to
// remember fairly.
func StartDue(p Participant, now time.Time) bool {
	loc := Loc(p.TZ)
	d := DaysBetween(p.ConfirmedAt.In(loc).Format(dateFmt), now.In(loc).Format(dateFmt))
	return p.Baseline < 0 && !p.ConfirmedAt.IsZero() && d >= 1 && d < 7
}

// WeekDue reports whether to ask the seven-night question on the night of
// date, given the person's first night. It stays open for one week.
func WeekDue(p Participant, first, date string) bool {
	if first == "" || p.Week1 >= 0 || p.Baseline < 0 {
		return false
	}
	d := DaysBetween(first, date)
	return d >= 6 && d < 14
}
