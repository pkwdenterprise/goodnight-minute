// Package app runs the pilot: it sends what the rules allow, handles replies,
// and serves the pages.
package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"goodnight/internal/pilot"
	"goodnight/internal/push"
	"goodnight/internal/sms"
	"goodnight/internal/store"
)

type Options struct {
	Pilot pilot.Config
	// Moved sends visitors from the old *.vercel.app address to PublicURL. It is
	// set only when PUBLIC_URL is, so a domain that isn't ready is never used.
	Moved     bool
	PublicURL string // https://goodnight.example, no trailing slash
	Operator  string
	Support   string // email
	Number    string // shown to people, e.g. (555) 010-0199
	Price     string
	AuthToken string // Twilio token, for checking webhooks
	AdminPass string
	PushKey   string // public half of the notification key, for browsers
	Hosts     string // named in the privacy notice, e.g. "Vercel and Neon"
	CronKey   string // lets a scheduler call /cron/tick
	Trial     bool   // a preview of unfinished work: visits to it don't count
	TrustProx bool
	OnVercel  bool // Vercel says who is asking in its own header
	Dev       bool
}

type App struct {
	Options
	St       *store.Store
	SMS      sms.Sender // nil until texting is set up
	Push     Pusher     // notifications
	Parallel int        // messages sent at once; one if zero
	// NightCard leaves a silent notification an hour after the evening one.
	NightCard bool
	// Verify confirms phone numbers at signup. Without it nobody is asked for one.
	Verify    sms.Verifier
	VerifyOff string // why it is off, for the results page
	Now       func() time.Time

	dev *Phone
}

// Pusher delivers one notification to one browser.
type Pusher interface {
	Send(ctx context.Context, sub push.Subscription, m push.Message) error
}

// note is one message in both of its forms.
type note struct {
	text string
	push push.Message
	only [][]byte // these devices instead of all of them
}

const consentVersion = "2026-12-29"

func New(o Options, st *store.Store, s sms.Sender) *App {
	return &App{Options: o, St: st, SMS: s, Now: time.Now}
}

// Run ticks until ctx ends.
func (a *App) Run(ctx context.Context) {
	t := time.NewTicker(20 * time.Second)
	defer t.Stop()
	for {
		a.Tick(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

type outgoing struct {
	p     pilot.Participant
	night pilot.Night
	kind  string
}

// Tick looks at everyone once. Decisions and claims happen under the lock;
// sending happens after, so a slow provider never blocks a page.
func (a *App) Tick(ctx context.Context) {
	now := a.Now()
	if now.UTC().Format("2006-01-02") >= a.Pilot.PurgeOn {
		if err := a.St.Purge(); err != nil {
			slog.Error("purge", "err", err)
		}
		return
	}
	var out []outgoing
	err := a.St.Locked(func() (err error) { out, err = a.plan(now); return })
	if err != nil {
		slog.Error("plan", "err", err)
	}
	// Most people pick the same few times, so send many at once. The host stops
	// a run that takes too long, and whoever was left would hear nothing.
	var wg sync.WaitGroup
	slots := make(chan struct{}, max(1, a.Parallel))
	for _, o := range out {
		slots <- struct{}{}
		wg.Add(1)
		go func() {
			defer func() { <-slots; wg.Done() }()
			a.deliver(ctx, o)
		}()
	}
	wg.Wait()
}

func (a *App) plan(now time.Time) ([]outgoing, error) {
	ps, err := a.St.Participants()
	if err != nil {
		return nil, err
	}
	a.St.DropExpiredTokens(now.Add(-24 * time.Hour))
	lasts, err := a.St.LastNights()
	if err != nil {
		return nil, err
	}
	var out []outgoing
	for _, p := range ps {
		if p.Status == pilot.Pending && now.Sub(p.CreatedAt) > 48*time.Hour {
			// Never confirmed, so nothing about them should be kept.
			if err := a.St.Delete(p.ID); err != nil {
				return out, err
			}
			continue
		}
		if p.Status == pilot.Pending || p.Status == pilot.Stopped || p.Status == pilot.Waiting {
			continue
		}
		var last *pilot.Night
		if n, ok := lasts[p.ID]; ok {
			last = &n
		}
		if a.NightCard && p.Status == pilot.Active && pilot.CardDue(last, now.In(pilot.Loc(p.TZ))) {
			if ok, err := a.St.ClaimOvernight(p.ID, last.Date); err != nil {
				return out, err
			} else if ok {
				out = append(out, outgoing{p, *last, "night"})
			}
		}
		act, date := pilot.Decide(a.Pilot, p, last, now)
		switch act {
		case pilot.StartRest:
			p.Status, p.Ignored, p.PauseUntil = pilot.Resting, 2, pilot.AddDays(date, pilot.RestNights)
			err = a.St.SaveParticipant(p)
		case pilot.StartWait:
			p.Status, p.PauseUntil = pilot.Waiting, ""
			err = a.St.SaveParticipant(p)
		case pilot.SendEvening, pilot.SendGentle:
			n := pilot.Night{ID: store.NewID(), ParticipantID: p.ID, Date: date, Gentle: act == pilot.SendGentle, SentAt: now}
			var ok bool
			if ok, err = a.St.ClaimNight(n); err != nil || !ok {
				break
			}
			if n.Gentle {
				p.Ignored = 1
			} else if p.Status == pilot.Paused {
				p.Ignored = 0
			} else {
				p.Ignored = pilot.IgnoredAfter(p, last)
			}
			p.Status, p.PauseUntil = pilot.Active, ""
			if err = a.St.SaveParticipant(p); err == nil {
				kind := "evening"
				if n.Gentle {
					kind = "gentle"
				}
				out = append(out, outgoing{p, n, kind})
			}
		case pilot.SendMorning:
			var ok bool
			if ok, err = a.St.ClaimMorning(last.ID, now); err == nil && ok {
				out = append(out, outgoing{p, *last, "morning"})
			}
		}
		if err != nil {
			return out, err
		}
	}
	return out, nil
}

func (a *App) deliver(ctx context.Context, o outgoing) {
	if o.kind == "night" {
		if a.St.CountDevices(o.p.ID) > 0 { // never by text
			n := push.Message{URL: a.PublicURL + "/night", Silent: true, TTL: 4 * time.Hour}
			n.Title, n.Body = words(o.kind)
			a.send(ctx, o.p.ID, o.night.ID, o.kind, note{push: n})
		}
		return
	}
	// Someone may have texted STOP since the plan was made.
	if p, err := a.St.Participant(o.p.ID); err != nil || p.Status != pilot.Active {
		a.St.SetNightSend(o.night.ID, "failed")
		return
	}
	exp := a.Now().Add(10 * time.Hour)
	if o.kind != "morning" {
		exp = pilot.At(o.night.Date, "11:59", pilot.Loc(o.p.TZ)) // the night ends at noon
	}
	tok, err := a.St.NewToken(store.Token{ParticipantID: o.p.ID, Kind: o.kind, NightID: o.night.ID, ExpiresAt: exp})
	if err != nil {
		slog.Error("token", "err", err)
		return
	}
	link := a.PublicURL + "/n/" + tok
	var body string
	n := push.Message{URL: link}
	n.Title, n.Body = words(o.kind)
	switch o.kind {
	case "evening":
		body = "The Goodnight Minute: Ready to wind down? Try a minute of audio or choose your own ritual. " + link + " Reply STOP to opt out."
		n.URL = link + tonightFirst(o.p)
	case "gentle":
		body = "The Goodnight Minute: Your evening minute is here if you'd like it. If not, we'll stay quiet. " + link + " Reply STOP to opt out."
		n.URL = link + tonightFirst(o.p)
	case "morning":
		body = "The Goodnight Minute: How did last night go? Did you put the phone down within five minutes of the check-in and stay off your feeds until morning? " +
			"Reply 1 Yes, 2 No, 3 Already off, 4 Skipped. Or tap: " + link
		n.TTL = 2 * time.Hour // still worth answering later in the morning
	}
	status := a.send(ctx, o.p.ID, o.night.ID, o.kind, note{text: body, push: n})
	if o.kind != "morning" {
		if err := a.St.SetNightSend(o.night.ID, status); err != nil {
			slog.Error("night status", "err", err)
		}
	}
}

// tonightFirst opens the ritual this person prefers, so one tap is enough.
func tonightFirst(p pilot.Participant) string {
	if p.Path == "mine" || p.Path == "surprise" {
		return "?go=" + p.Path
	}
	return "?go=guide"
}

// send records the message, then sends it once: as a notification to every
// device someone has set up, and as a text to people with none. It never retries.
func (a *App) send(ctx context.Context, pid, nightID, kind string, n note) string {
	subs := n.only
	if subs == nil {
		var err error
		if subs, err = a.St.Devices(pid); err != nil {
			slog.Error("devices", "err", err)
			return "failed"
		}
	}
	viaPush, phone := len(subs) > 0 && a.Push != nil, ""
	if !viaPush {
		if a.SMS == nil {
			return "failed"
		}
		var err error
		if phone, err = a.St.Phone(pid); err != nil {
			slog.Error("contact", "err", err)
			return "failed"
		}
	}
	m := store.Message{ID: store.NewID(), ParticipantID: pid, NightID: nightID, Kind: kind, Status: "sending", At: a.Now()}
	if err := a.St.AddMessage(m); err != nil {
		slog.Error("message", "err", err)
		return "failed"
	}
	if viaPush {
		n.push.ID = m.ID
		status, why := a.pushAll(ctx, pid, kind, subs, n.push)
		a.St.UpdateMessage(m.ID, status, why)
		return status
	}
	_, err := a.SMS.Send(ctx, phone, n.text, m.ID)
	var api *sms.APIError
	switch {
	case err == nil:
		a.St.UpdateMessage(m.ID, "sent", "")
		return "sent"
	case errors.As(err, &api):
		slog.Warn("text refused", "kind", kind, "code", api.Code)
		a.St.UpdateMessage(m.ID, "failed", fmt.Sprint(api.Code))
		if api.Code == sms.OptedOut {
			a.stop(pid)
		}
		return "failed"
	}
	slog.Warn("outcome unknown", "kind", kind)
	a.St.UpdateMessage(m.ID, "unknown", "timeout")
	return "unknown"
}

// pushAll sends to each device. One that took it is enough to call it sent.
func (a *App) pushAll(ctx context.Context, pid, kind string, subs [][]byte, m push.Message) (status, why string) {
	sent, unknown, gone := false, false, false
	for _, raw := range subs {
		var sub push.Subscription
		err := json.Unmarshal(raw, &sub)
		if err == nil {
			err = a.Push.Send(ctx, sub, m)
		}
		switch {
		case err == nil:
			sent = true
		case errors.Is(err, push.ErrGone):
			// They removed the app there, or turned its notifications off.
			gone = true
			if err := a.St.DropEndpoint(sub.Endpoint); err != nil {
				slog.Error("device", "err", err)
			}
		case errors.Is(err, push.ErrUnknown):
			unknown = true
			slog.Warn("outcome unknown", "kind", kind)
		default:
			why = err.Error()
			slog.Warn("notification refused", "kind", kind, "err", err)
		}
	}
	switch {
	case sent:
		return "sent", ""
	case unknown:
		return "unknown", "timeout"
	case gone && a.St.CountDevices(pid) == 0:
		a.stop(pid) // off everywhere is a clear no
		return "failed", "turned off"
	case gone && why == "":
		why = "turned off"
	}
	return "failed", why
}

// Delivery handles a status report from the provider.
func (a *App) Delivery(msgID, status, code string) {
	switch status {
	case "delivered":
	case "undelivered", "failed", "canceled":
		status = "failed"
	default:
		return
	}
	m, err := a.St.UpdateMessage(msgID, status, code)
	if err != nil {
		return
	}
	if m.Kind == "evening" || m.Kind == "gentle" {
		a.St.SetNightSend(m.NightID, m.Status)
	}
	if code == fmt.Sprint(sms.OptedOut) {
		a.stop(m.ParticipantID)
	}
}

func (a *App) update(id string, f func(*pilot.Participant)) error {
	return a.St.Locked(func() error {
		p, err := a.St.Participant(id)
		if err != nil {
			return err
		}
		f(&p)
		return a.St.SaveParticipant(p)
	})
}

func (a *App) stop(id string) {
	if err := a.update(id, func(p *pilot.Participant) { p.Status, p.PauseUntil = pilot.Stopped, "" }); err != nil {
		slog.Error("stop", "err", err)
	}
}

func (a *App) resume(id string) error {
	now := a.Now()
	return a.update(id, func(p *pilot.Participant) {
		p.Status, p.PauseUntil, p.Ignored, p.EligibleAt = pilot.Active, "", 0, now
	})
}

func (a *App) pause(id string, nights int) error {
	now := a.Now()
	return a.update(id, func(p *pilot.Participant) {
		if p.Status == pilot.Stopped || p.Status == pilot.Pending {
			return
		}
		p.Status, p.PauseUntil, p.Ignored = pilot.Paused, "", 0
		if nights > 0 {
			// Tonight counts if tonight's text hasn't gone out yet.
			from := pilot.NightOf(now.In(pilot.Loc(p.TZ)))
			if ns, _ := a.St.Nights(id); len(ns) > 0 && ns[len(ns)-1].Date == from {
				from = pilot.AddDays(from, 1)
			}
			p.PauseUntil = pilot.AddDays(from, nights)
		}
	})
}

// engage notes that someone responded to an invitation, which clears any
// count of ignored ones.
func (a *App) engage(pid, nightID string, f func(*pilot.Night, *pilot.Participant)) error {
	return a.St.Locked(func() error {
		p, err := a.St.Participant(pid)
		if err != nil {
			return err
		}
		n, err := a.St.Night(nightID)
		if err != nil {
			return err
		}
		if n.EngagedAt.IsZero() {
			n.EngagedAt = a.Now()
		}
		p.Ignored = 0
		if p.Status == pilot.Resting {
			p.Status, p.PauseUntil = pilot.Active, ""
		}
		if f != nil {
			f(&n, &p)
		}
		if err := a.St.SaveNightActivity(n); err != nil {
			return err
		}
		return a.St.SaveParticipant(p)
	})
}

func (a *App) settingsLink(pid string) (string, error) {
	t, err := a.St.NewToken(store.Token{ParticipantID: pid, Kind: "settings", ExpiresAt: a.Now().Add(time.Hour)})
	return a.PublicURL + "/n/" + t + "/settings", err
}

// Inbound handles one text from a phone and returns the reply, or "" for none.
// optOut is the provider's own reading of the message, when it gives one.
func (a *App) Inbound(phone, body, optOut string) string {
	word := strings.ToUpper(strings.Trim(strings.Join(strings.Fields(body), " "), " .!\"'"))
	help := "The Goodnight Minute: one evening text a night. Text SETTINGS, PAUSE, RESUME, DELETE or STOP. Help: " +
		a.Support + ". Msg & data rates may apply. This number isn't monitored. In a crisis, call or text 988."

	id, err := a.St.IDByPhone(phone)
	if err != nil {
		if word == "HELP" || word == "INFO" {
			return help
		}
		return ""
	}

	if optOut == "STOP" {
		word = "STOP"
	}
	switch word {
	case "STOP", "STOPALL", "UNSUBSCRIBE", "CANCEL", "END", "QUIT", "REVOKE", "OPTOUT", "OPT OUT", "STOP PLEASE", "PLEASE STOP":
		a.stop(id)
		return "" // Twilio sends the confirmation
	}

	p, err := a.St.Participant(id)
	if err != nil {
		return ""
	}
	switch word {
	case "HELP", "INFO":
		return help
	case "DELETE":
		return "This erases your number, settings and history. Reply DELETE ME to go ahead."
	case "DELETE ME":
		if err := a.St.Delete(id); err != nil {
			slog.Error("delete", "err", err)
			return "That didn't work. Email " + a.Support + " and we'll delete it by hand."
		}
		return "Done. Your number and history are deleted. Goodnight."
	}

	if p.Status == pilot.Pending {
		if word != "YES" && word != "Y" && word != "START" {
			return "Reply YES to start your evening texts, or STOP to cancel."
		}
		now := a.Now()
		if err := a.update(id, func(p *pilot.Participant) {
			p.Status, p.ConfirmedAt, p.EligibleAt = pilot.Active, now, now
			p.PauseUntil = ""
		}); err != nil {
			return ""
		}
		p, _ = a.St.Participant(id)
		return "You're in. " + a.firstText(p) + " Text SETTINGS to change anything, PAUSE for a break, or STOP to end."
	}

	switch word {
	case "START", "UNSTOP", "RESUME":
		if a.resume(id) != nil {
			return ""
		}
		p, _ = a.St.Participant(id)
		return "Welcome back. " + a.firstText(p)
	}
	if p.Status == pilot.Stopped {
		return "" // nothing goes to someone who opted out
	}
	switch word {
	case "PAUSE":
		if a.pause(id, 0) != nil {
			return ""
		}
		return "Paused. No more texts until you reply RESUME."
	case "SETTINGS":
		l, err := a.settingsLink(id)
		if err != nil {
			return ""
		}
		return "Your settings, open for one hour: " + l
	}

	if ans, ok := map[string]string{"1": "yes", "YES": "yes", "Y": "yes", "2": "no", "NO": "no", "N": "no",
		"3": "already", "ALREADY OFF": "already", "4": "skipped", "SKIPPED": "skipped"}[word]; ok {
		ns, _ := a.St.Nights(id)
		if len(ns) > 0 {
			n := ns[len(ns)-1]
			if !n.MorningSentAt.IsZero() && a.Now().Sub(n.MorningSentAt) < 12*time.Hour {
				if a.engage(id, n.ID, func(n *pilot.Night, _ *pilot.Participant) {
					n.PhoneDown, n.AnsweredAt = ans, a.Now()
				}) != nil {
					return ""
				}
				if ans == "skipped" {
					return "Thanks. If the timing is off, text SETTINGS to change it or PAUSE for a break."
				}
				return "Thanks, saved."
			}
		}
	}
	// Two at most per day, so two auto-responders can't talk all night.
	if !a.St.Allow("auto:"+id, 2, 24*time.Hour, a.Now()) {
		return ""
	}
	return "This number isn't monitored. Text SETTINGS, PAUSE, HELP or STOP, or email " + a.Support + ". In a crisis, call or text 988."
}

func (a *App) firstText(p pilot.Participant) string {
	at, ok := pilot.NextEvening(a.Pilot, p, a.Now())
	if !ok {
		return "The pilot has ended, so there are no more reminders."
	}
	local := a.Now().In(at.Location())
	when := at.Format("Monday, January 2")
	if at.YearDay() == local.YearDay() && at.Year() == local.Year() {
		when = "today"
		if at.Hour() >= 17 {
			when = "tonight"
		}
	}
	return fmt.Sprintf("Your next reminder comes %s at %s.", when, at.Format("3:04 PM"))
}
