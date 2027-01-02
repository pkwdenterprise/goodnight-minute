package app

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"goodnight/internal/pilot"
	"goodnight/internal/sms"
	"goodnight/internal/store"
)

//go:embed static templates audio
var files embed.FS

var pages = func() map[string]*template.Template {
	fm := template.FuncMap{
		"pretty": pilot.Pretty, "theme": pilot.ThemeName, "has": func(l []string, s string) bool { return slices.Contains(l, s) },
		"day":   func(d string) string { t, _ := time.Parse("2006-01-02", d); return t.Format("January 2") },
		"times": times,
		// Recordings a suggestion can start. The rules are in static/suggest.js.
		"picks":    func() []pilot.Clip { return append([]pilot.Clip{pilot.LongScan}, pilot.Clips...) },
		"longscan": func() string { return pilot.LongScan.ID },
		"upto": func(n int) []int {
			o := make([]int, n+1)
			for i := range o {
				o[i] = i
			}
			return o
		},
		"capital": func(s string) string { return strings.ToUpper(s[:1]) + s[1:] },
		"idea": func(s string) bool {
			return slices.ContainsFunc(pilot.RitualIdeas, func(i pilot.RitualIdea) bool { return i.Text == s })
		},
		"json": func(v any) (string, error) { b, err := json.Marshal(v); return string(b), err },
	}
	m := map[string]*template.Template{}
	names, _ := fs.Glob(files, "templates/*.html")
	for _, n := range names {
		b := strings.TrimSuffix(filepath.Base(n), ".html")
		if b != "base" && b != "parts" {
			m[b] = template.Must(template.New("base.html").Funcs(fm).ParseFS(files, "templates/base.html", "templates/parts.html", n))
		}
	}
	return m
}()

// version changes whenever a static file, page or recording does, so phones
// never mix old styling with a new page.
var version = func() string {
	h := sha256.New()
	fs.WalkDir(files, ".", func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			b, _ := files.ReadFile(p)
			h.Write([]byte(p))
			h.Write(b)
		}
		return err
	})
	return hex.EncodeToString(h.Sum(nil))[:10]
}()

func (a *App) Version() string { return version }

// view is what every page template receives.
type view struct {
	A          *App
	Title      string
	Light      string // lamp, dim, dark, day, plain
	Tok        string
	P          pilot.Participant
	N          pilot.Night
	Clip       pilot.Clip
	Long       pilot.Clip // home page only
	Overnight  bool       // the overnight card is on
	Here       bool       // adding this device to an existing profile
	Offer      bool       // time to mention adding a number
	Ask        bool       // a question is waiting for this member
	Member     bool       // this browser has reminders set up
	Unread     int        // for the bell
	Push       bool       // reached by notification, not text
	Err        string
	Note       string
	Data       any
	NoIndex    bool
	Themes     []pilot.Theme
	Ideas      []pilot.RitualIdea
	Zones      [][2]string
	NightsLeft int
	EndDate    string
}

var zones = [][2]string{
	{"America/New_York", "Eastern"}, {"America/Chicago", "Central"}, {"America/Denver", "Mountain"},
	{"America/Phoenix", "Arizona"}, {"America/Los_Angeles", "Pacific"}, {"America/Anchorage", "Alaska"}, {"Pacific/Honolulu", "Hawaii"},
}

func validZone(z string) bool {
	if !strings.Contains(z, "/") {
		return false
	}
	_, err := time.LoadLocation(z)
	return err == nil
}

func (a *App) render(w http.ResponseWriter, code int, page string, v view) {
	v.A, v.Themes, v.Ideas, v.Zones, v.EndDate = a, pilot.Themes, pilot.RitualIdeas, zones, a.Pilot.End
	today := max(a.Now().In(pilot.Loc("America/New_York")).Format("2006-01-02"), a.Pilot.Start)
	v.NightsLeft = max(0, pilot.DaysBetween(today, a.Pilot.End)+1)
	var b bytes.Buffer
	if err := pages[page].Execute(&b, v); err != nil {
		slog.Error("render", "page", page, "err", err)
		http.Error(w, "Something went wrong on our side. Try again in a minute.", 500)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(code)
	b.WriteTo(w)
}

func (a *App) fail(w http.ResponseWriter, err error) {
	slog.Error("request", "err", err)
	a.render(w, 500, "message", view{Title: "That didn't save", Light: "dim", NoIndex: true,
		Note: "Something went wrong on our side. Go back and try once more. Your texts are not affected."})
}

func (a *App) Handler() http.Handler {
	m := http.NewServeMux()
	m.HandleFunc("GET /{$}", a.landing)
	m.HandleFunc("GET /join", a.joinForm)
	m.HandleFunc("POST /join", a.join)
	m.HandleFunc("GET /awake", a.awake)
	m.HandleFunc("GET /night", a.night)
	m.HandleFunc("POST /awake", func(w http.ResponseWriter, r *http.Request) {
		a.St.Count("app", "awake")
		if p, ok := a.member(r); ok {
			// Someone who listens in the night isn't ignoring us.
			ns, _ := a.St.Nights(p.ID)
			if len(ns) > 0 && ns[len(ns)-1].Date == pilot.NightOf(a.Now().In(pilot.Loc(p.TZ))) {
				a.St.SetSeen(p.ID, a.Now())
				if err := a.engage(p.ID, ns[len(ns)-1].ID, func(*pilot.Night, *pilot.Participant) {}); err != nil {
					slog.Error("awake", "err", err)
				}
			}
		}
		w.WriteHeader(204)
	})
	m.HandleFunc("POST /overnight", a.overnight)
	m.HandleFunc("GET /notes", func(w http.ResponseWriter, r *http.Request) {
		a.render(w, 200, "notes", view{Title: "Your notes", Light: "day", NoIndex: true})
	})
	m.HandleFunc("GET /install", func(w http.ResponseWriter, r *http.Request) {
		a.render(w, 200, "install", view{Title: "Add to your home screen", Light: "lamp", NoIndex: true})
	})
	// A short address to say out loud or print.
	m.HandleFunc("GET /app", func(w http.ResponseWriter, r *http.Request) {
		to := "/install"
		if s := r.URL.Query().Get("src"); s != "" {
			to += "?src=" + source(s)
		}
		http.Redirect(w, r, to, http.StatusFound)
	})
	m.HandleFunc("GET /tomorrow", a.tomorrow)
	m.HandleFunc("GET /minute.ics", a.calendar)
	m.HandleFunc("GET /text", a.textPage)
	m.HandleFunc("POST /text", a.textSave)
	m.HandleFunc("POST /earlier", a.earlier)
	m.HandleFunc("GET /question", a.question)
	m.HandleFunc("POST /on", a.morningOn)
	m.HandleFunc("GET /remind", a.remindPage)
	m.HandleFunc("POST /remind", a.remind)
	m.HandleFunc("POST /code", a.codeSend)
	m.HandleFunc("POST /code/check", a.codeCheck)
	m.HandleFunc("GET /on", a.remindOn)
	m.HandleFunc("GET /me", a.me)
	m.HandleFunc("GET /profile", a.profile)
	m.HandleFunc("POST /profile", a.profileSave)
	m.HandleFunc("POST /did", a.did)
	m.HandleFunc("GET /bell", a.bell)
	m.HandleFunc("GET /bell/count", a.bellCount)
	m.HandleFunc("GET /bell/{id}", a.bellOpen)
	m.HandleFunc("POST /bell/seen", a.bellSeen)
	m.HandleFunc("POST /bell/clear", a.bellClear)
	m.HandleFunc("POST /test", a.test)
	m.HandleFunc("POST /shown", a.shown)
	m.HandleFunc("POST /device", a.device)
	m.HandleFunc("GET /joined", func(w http.ResponseWriter, r *http.Request) {
		a.render(w, 200, "joined", view{Title: "Check your texts", Light: "dim", NoIndex: true})
	})
	m.HandleFunc("GET /privacy", func(w http.ResponseWriter, r *http.Request) {
		a.render(w, 200, "privacy", view{Title: "Privacy policy", Light: "lamp"})
	})
	m.HandleFunc("GET /terms", func(w http.ResponseWriter, r *http.Request) {
		a.render(w, 200, "terms", view{Title: "Terms", Light: "lamp"})
	})
	m.HandleFunc("GET /n/{tok}", a.link(a.nightPage))
	m.HandleFunc("POST /n/{tok}", a.link(a.nightAct))
	m.HandleFunc("POST /n/{tok}/morning", a.link(a.morningSave))
	m.HandleFunc("GET /n/{tok}/week", a.link(a.weekPage))
	m.HandleFunc("POST /n/{tok}/week", a.link(a.weekSave))
	m.HandleFunc("GET /n/{tok}/settings", a.link(a.settingsPage))
	m.HandleFunc("POST /n/{tok}/settings", a.link(a.settingsSave))
	m.HandleFunc("GET /audio/{id}", a.audio)
	m.HandleFunc("POST /sms/in", a.smsIn)
	m.HandleFunc("POST /sms/status", a.smsStatus)
	m.HandleFunc("GET /admin", a.admin)
	m.HandleFunc("GET /cron/tick", a.cron)
	m.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		if err := a.St.Ping(); err != nil {
			http.Error(w, "database", 503)
			return
		}
		w.Write([]byte("ok\n"))
	})
	m.HandleFunc("GET /robots.txt", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("User-agent: *\nDisallow: /n/\nDisallow: /admin\n"))
	})
	st, _ := fs.Sub(files, "static")
	fsrv := http.StripPrefix("/static/", http.FileServerFS(st))
	m.HandleFunc("GET /static/", func(w http.ResponseWriter, r *http.Request) {
		// A versioned address never changes its content; anything else might.
		if r.URL.Query().Get("v") == version {
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		} else {
			w.Header().Set("Cache-Control", "public, max-age=300")
		}
		if strings.HasSuffix(r.URL.Path, ".webmanifest") {
			w.Header().Set("Content-Type", "application/manifest+json")
		}
		fsrv.ServeHTTP(w, r)
	})
	// A service worker only controls pages at or below its own address.
	m.HandleFunc("GET /sw.js", func(w http.ResponseWriter, r *http.Request) {
		b, _ := files.ReadFile("static/sw.js")
		w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		w.Write([]byte(strings.NewReplacer("__V__", version, "__CLIP__", homeClip, "__LONG__", pilot.LongScan.ID).Replace(string(b))))
	})
	// Browsers and phones look for these at the top level.
	for _, f := range []string{"favicon.ico", "apple-touch-icon.png"} {
		m.HandleFunc("GET /"+f, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "public, max-age=86400")
			http.ServeFileFS(w, r, st, f)
		})
	}
	if a.Dev {
		a.devRoutes(m)
	}
	return a.wrap(http.NewCrossOriginProtection().Handler(m))
}

// Host is the site's address without https://, for people to read.
func (a *App) Host() string {
	_, h, _ := strings.Cut(a.PublicURL, "://")
	return h
}

// elsewhere returns where a page now lives, for someone at the old address. Only
// pages move: the scheduler doesn't follow redirects, and phones that signed up
// there must still be able to report back.
func (a *App) elsewhere(r *http.Request) string {
	if !a.Moved || r.Method != "GET" || !strings.HasSuffix(r.Host, ".vercel.app") {
		return ""
	}
	p := r.URL.Path
	for _, stay := range []string{"/cron/", "/static/", "/audio/", "/sw.js", "/healthz", "/bell/count"} {
		if strings.HasPrefix(p, stay) {
			return ""
		}
	}
	return a.PublicURL + r.URL.RequestURI()
}

func (a *App) wrap(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if to := a.elsewhere(r); to != "" {
			w.Header().Set("Cache-Control", "no-store")
			http.Redirect(w, r, to, http.StatusTemporaryRedirect)
			return
		}
		hd := w.Header()
		hd.Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self'; font-src 'self'; img-src 'self' data:; media-src 'self'; connect-src 'self'; manifest-src 'self'; form-action 'self'; base-uri 'none'; frame-ancestors 'none'")
		hd.Set("X-Content-Type-Options", "nosniff")
		hd.Set("Referrer-Policy", "no-referrer") // links carry a token
		if !a.Dev {
			hd.Set("Strict-Transport-Security", "max-age=31536000")
		}
		if strings.HasPrefix(r.URL.Path, "/n/") || slices.Contains([]string{"/admin", "/me", "/bell", "/profile", "/on", "/remind"}, r.URL.Path) {
			hd.Set("Cache-Control", "no-store")
			hd.Set("X-Robots-Tag", "noindex")
		}
		r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
		h.ServeHTTP(w, r)
	})
}

// cron runs one tick for hosts that have no always-on process.
func (a *App) cron(w http.ResponseWriter, r *http.Request) {
	got, want := sha256.Sum256([]byte(r.Header.Get("Authorization"))), sha256.Sum256([]byte("Bearer "+a.CronKey))
	if a.CronKey == "" || subtle.ConstantTimeCompare(got[:], want[:]) != 1 {
		http.Error(w, "not allowed", 401)
		return
	}
	a.Tick(context.WithoutCancel(r.Context()))
	w.Header().Set("Cache-Control", "no-store")
	w.Write([]byte("ok\n"))
}

// ---- landing and signup ----

var badSource = regexp.MustCompile(`[^a-z0-9_-]+`)

func source(s string) string {
	s = badSource.ReplaceAllString(strings.ToLower(s), "")
	if len(s) > 24 {
		s = s[:24]
	}
	if s == "" {
		return "direct"
	}
	return s
}

// homeClip is the minute on the home page. The service worker stores it too.
const homeClip = "body-breath"

func (a *App) landing(w http.ResponseWriter, r *http.Request) {
	src := source(r.URL.Query().Get("src"))
	a.countSource(src, "visit")
	p, member := a.member(r)
	ask, unread := member && a.asking(p) != "", 0
	if member {
		unread = a.St.Unread(p.ID)
	}
	w.Header().Set("Cache-Control", "private, no-cache")
	c, _ := pilot.ClipByID(homeClip)
	a.render(w, 200, "landing", view{Title: "A small, gentle ritual to end your day", Light: "lamp", Data: src, Clip: c, Long: pilot.LongScan, Member: member, Unread: unread, Ask: ask, Offer: member && !ask && a.offerProfile(p), Note: a.closed()})
}

// countSource keeps made-up ?src= values from filling the table.
func (a *App) countSource(src, event string) {
	if a.Trial {
		return
	}
	cs, _ := a.St.Counts()
	seen := map[string]bool{}
	for _, c := range cs {
		seen[c.A] = true
	}
	if !seen[src] && len(seen) >= 50 {
		src = "other"
	}
	a.St.Count(src, event)
}

// Preview is true until texting is set up. The signup form is then readable but
// not usable, because number reviewers need to see where people agree.
func (a *App) Preview() bool { return a.SMS == nil }

// Waitlist reports whether signup could still open later.
func (a *App) Waitlist() bool {
	return a.Now().In(pilot.Loc("America/New_York")).Format("2006-01-02") <= a.Pilot.EnrollClose
}

// textClosed is closed for signup by text message.
func (a *App) textClosed() string {
	if a.SMS == nil {
		return "Signup by text isn't open yet. Check back soon."
	}
	return a.closed()
}

// closed returns why signup is closed, or "".
func (a *App) closed() string {
	if a.Now().In(pilot.Loc("America/New_York")).Format("2006-01-02") > a.Pilot.EnrollClose {
		return "Signup for the January pilot has closed. Thank you for your interest."
	}
	ps, err := a.St.Participants()
	if err == nil && len(ps) >= a.Pilot.Cap {
		return "Every place in this round is taken. We open more after the first week of feedback, so check back soon."
	}
	return ""
}

type joinData struct {
	Src, Phone     string
	Overrun, Base  int
	Adult, Consent bool
}

func (a *App) joinView(p pilot.Participant, d joinData, msg string) view {
	return view{Title: "Start your evening ritual", Light: "lamp", P: p, Data: d, Err: msg, Note: a.textClosed()}
}

func (a *App) joinForm(w http.ResponseWriter, r *http.Request) {
	p := pilot.Participant{Evening: "22:00", PhoneDown: "22:00", QuietStart: "23:00", QuietEnd: "07:00", Morning: "08:00",
		Ritual: pilot.RitualIdeas[0].Text}
	for _, t := range pilot.Themes {
		p.Themes = append(p.Themes, t.ID)
	}
	a.render(w, 200, "join", a.joinView(p, joinData{Src: source(r.URL.Query().Get("src")), Overrun: -1, Base: -1}, ""))
}

func nightsField(r *http.Request, name string) int {
	n, err := strconv.Atoi(r.PostFormValue(name))
	if err != nil || n < 0 || n > 7 {
		return -1
	}
	return n
}

// readPrefs copies the fields shared by signup and settings.
func readPrefs(r *http.Request, p *pilot.Participant) error {
	if tz := r.PostFormValue("tz"); tz != "" {
		p.TZ = tz
	}
	p.Evening, p.QuietStart, p.QuietEnd = r.PostFormValue("evening"), r.PostFormValue("quiet_start"), r.PostFormValue("quiet_end")
	p.MorningOn = r.PostFormValue("morning_on") == "1"
	p.Morning = r.PostFormValue("morning")
	p.Path = r.PostFormValue("path")
	if !slices.Contains([]string{"mine", "guide", "surprise", ""}, p.Path) {
		p.Path = ""
	}
	p.Ritual = ritual(r)
	p.Themes = nil
	for _, t := range pilot.Themes {
		if slices.Contains(r.PostForm["themes"], t.ID) {
			p.Themes = append(p.Themes, t.ID)
		}
	}
	if !validZone(p.TZ) {
		return errors.New("Choose your time zone.")
	}
	return pilot.CheckTimes(*p)
}

// ritual reads the chosen idea or the person's own words.
func ritual(r *http.Request) string {
	s := r.PostFormValue("ritual")
	if s == "own" || s == "" {
		s = r.PostFormValue("ritual_own")
	}
	s = strings.TrimSpace(strings.TrimSuffix(strings.Join(strings.Fields(s), " "), "."))
	if u := []rune(s); len(u) > 60 {
		s = string(u[:60])
	}
	return s
}

func (a *App) clientIP(r *http.Request) string {
	if a.OnVercel {
		// Vercel sets this itself and drops what a visitor sends. A hop inside
		// Vercel is added to X-Forwarded-For, so its last entry is the same for all.
		first, _, _ := strings.Cut(r.Header.Get("X-Vercel-Forwarded-For"), ",")
		if h := network(first); h != "" {
			return h
		}
	}
	if a.TrustProx {
		// The last entry is the one our own proxy added.
		x := strings.Split(r.Header.Get("X-Forwarded-For"), ",")
		if h := network(x[len(x)-1]); h != "" {
			return h
		}
	}
	h, _, _ := net.SplitHostPort(r.RemoteAddr)
	return h
}

// network is the address limits are kept for. One home or phone has a whole /64
// of IPv6 addresses to pick from, so those count as one.
func network(s string) string {
	ip, err := netip.ParseAddr(strings.TrimSpace(s))
	if err != nil {
		return ""
	}
	if ip = ip.Unmap(); ip.Is6() {
		p, _ := ip.WithZone("").Prefix(64)
		return p.String()
	}
	return ip.String()
}

func (a *App) join(w http.ResponseWriter, r *http.Request) {
	now := a.Now()
	if r.PostFormValue("website") != "" { // a field only bots fill in
		http.Redirect(w, r, "/joined", 303)
		return
	}
	p := pilot.Participant{ID: store.NewID(), CreatedAt: now, Source: source(r.PostFormValue("src")), Week1: -1, Status: pilot.Pending}
	d := joinData{Src: p.Source, Phone: r.PostFormValue("phone"), Overrun: nightsField(r, "overrun"), Base: nightsField(r, "baseline"),
		Adult: r.PostFormValue("adult") == "1", Consent: r.PostFormValue("consent") == "1"}
	p.Baseline, p.PhoneDown = d.Base, r.PostFormValue("phone_down")
	err := readPrefs(r, &p)
	phone := sms.Normalize(d.Phone)
	_, pdErr := pilot.Clock(p.PhoneDown)
	msg := ""
	switch {
	case a.textClosed() != "":
		msg = a.textClosed()
	case !d.Adult:
		msg = "The pilot is for US adults. Check the box to confirm you're 18 or older and in the US."
	case pdErr != nil:
		msg = "Enter the time you'd like to put your phone down."
	case d.Overrun < 0 || d.Base < 0:
		msg = "Answer both questions about the last seven nights."
	case err != nil:
		msg = err.Error()
	case phone == "":
		msg = "Enter a 10-digit US mobile number."
	case !d.Consent:
		msg = "Check the text message box so we can send your evening text."
	}
	if msg != "" {
		a.render(w, 422, "join", a.joinView(p, d, msg))
		return
	}
	if d.Overrun < 3 {
		a.countSource(p.Source, "ineligible")
		a.render(w, 200, "message", view{Title: "You may not need this", Light: "lamp", NoIndex: true,
			Note: "This pilot is for people who stay on their phones past their stopping time on three or more nights a week. Sounds like you already manage most nights. We haven't kept your number or your answers."})
		return
	}
	// A confirmation text costs money and lands on someone's phone, so signups
	// are limited by address, by number and overall.
	if !a.St.Allow("ip:"+a.clientIP(r), 6, time.Hour, now) || !a.St.Allow("all", 60, 24*time.Hour, now) {
		a.render(w, 429, "join", a.joinView(p, d, "Too many signups from here right now. Try again in an hour."))
		return
	}
	if err := a.enroll(r.Context(), p, phone, now); err != nil {
		a.fail(w, err)
		return
	}
	// The same page whether or not the number was known, so the form can't be
	// used to find out who takes part.
	http.Redirect(w, r, "/joined", 303)
}

func (a *App) enroll(ctx context.Context, p pilot.Participant, phone string, now time.Time) error {
	known := false
	err := a.St.Locked(func() error {
		id, err := a.St.IDByPhone(phone)
		if err == nil {
			old, err := a.St.Participant(id)
			if err == nil && old.Status != pilot.Pending {
				known = true
				return nil // already taking part, or opted out: change nothing, send nothing
			}
			if err := a.St.Delete(id); err != nil {
				return err
			}
		} else if !errors.Is(err, store.ErrNotFound) {
			return err
		}
		if err := a.St.SaveParticipant(p); err != nil {
			return err
		}
		var morning time.Time
		if p.MorningOn {
			morning = now
		}
		return a.St.AddContact(p.ID, phone, consentVersion, now, morning)
	})
	if err != nil || known {
		return err
	}
	if !a.St.Allow("phone:"+phone, 2, 24*time.Hour, now) {
		return nil
	}
	// Detached from the request, so closing the tab doesn't cancel the text.
	ctx = context.WithoutCancel(ctx)
	a.send(ctx, p.ID, "", "confirm", note{text: "The Goodnight Minute: Reply YES to get one text each evening at the time you chose, through " +
		prettyDate(a.Pilot.End) + ". Msg & data rates may apply. Reply HELP for help, STOP to opt out."})
	return nil
}

func prettyDate(d string) string { t, _ := time.Parse("2006-01-02", d); return t.Format("Jan 2") }

// ---- pages opened from a text ----

type linkCtx struct {
	tok  string
	t    store.Token
	p    pilot.Participant
	n    pilot.Night // empty for settings links
	push bool
}

func (a *App) link(h func(http.ResponseWriter, *http.Request, linkCtx)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		c := linkCtx{tok: r.PathValue("tok")}
		var err error
		if c.t, err = a.St.Token(c.tok, a.Now()); err == nil && c.t.Kind == "device" {
			err = store.ErrNotFound // belongs in a cookie, never in an address
		}
		if err == nil {
			if c.p, err = a.St.Participant(c.t.ParticipantID); err == nil && c.t.NightID != "" {
				c.n, err = a.St.Night(c.t.NightID)
			}
		}
		if errors.Is(err, store.ErrNotFound) {
			a.render(w, 404, "message", view{Title: "This link has expired", Light: "dim", NoIndex: true,
				Note: "Links work for one night only. Open the app to change your reminders, or wait for the next one."})
			return
		}
		if err != nil {
			a.fail(w, err)
			return
		}
		has := a.St.CountDevices(c.p.ID) > 0
		c.push = has
		h(w, r, c)
	}
}

func (c linkCtx) view(title, light string) view {
	return view{Title: title, Light: light, Tok: c.tok, P: c.p, N: c.n, Push: c.push, NoIndex: true}
}

type choice struct{ Key, Label, Detail string }

func (a *App) nightPage(w http.ResponseWriter, r *http.Request, c linkCtx) {
	if c.t.Kind == "settings" {
		http.Redirect(w, r, "/n/"+c.tok+"/settings", 303)
		return
	}
	if c.t.Kind == "morning" {
		a.morningPage(w, r, c)
		return
	}
	hist, err := a.St.Nights(c.p.ID)
	if err != nil {
		a.fail(w, err)
		return
	}
	before := slices.DeleteFunc(slices.Clone(hist), func(n pilot.Night) bool { return n.ID == c.n.ID })
	switch q := r.URL.Query(); q.Get("go") {
	case "mine":
		v := c.view("My ritual", "dim")
		v.Data = pilot.JournalPrompt(c.n.Date)
		a.render(w, 200, "mine", v)
	case "guide", "surprise":
		v := c.view("Guide me", "dim")
		v.Clip = pilot.GuideClip(c.n.Date, before)
		if q.Get("go") == "surprise" {
			v.Title, v.Clip = "Surprise me", pilot.SurpriseClip(c.p, c.n.Date, before)
		}
		var heard []pilot.Clip
		for _, cl := range pilot.Clips {
			if cl.ID != v.Clip.ID && slices.ContainsFunc(before, func(n pilot.Night) bool { return n.Clip == cl.ID }) {
				heard = append(heard, cl)
			}
		}
		if pick, ok := pilot.ClipByID(q.Get("clip")); ok {
			v.Clip, heard = pick, nil
		}
		v.Data = map[string]any{"Heard": heard, "Path": q.Get("go")}
		a.render(w, 200, "guide", v)
	case "goodnight":
		a.render(w, 200, "goodnight", c.view("Goodnight", "dark"))
	default:
		if q.Get("go") == "" && (!c.n.StartedAt.IsZero() || !c.n.SkippedAt.IsZero()) {
			a.render(w, 200, "goodnight", c.view("Goodnight", "dark"))
			return
		}
		all := map[string]choice{
			"mine":     {"mine", "My ritual", "Name one thing to do once the phone is down"},
			"guide":    {"guide", "Guide me", "One minute of audio: " + strings.ToLower(pilot.ThemeName(pilot.WeekTheme(c.n.Date)))},
			"surprise": {"surprise", "Surprise me", "One minute, picked for you"},
		}
		if c.p.Ritual != "" {
			all["mine"] = choice{"mine", "My ritual", strings.ToUpper(c.p.Ritual[:1]) + c.p.Ritual[1:]}
		}
		var cs []choice
		for _, k := range pilot.Order(c.p, before) {
			cs = append(cs, all[k])
		}
		first := ""
		if len(hist) > 0 {
			first = hist[0].Date
		}
		v := c.view("Tonight", "dim")
		v.Data = map[string]any{"Choices": cs, "Saved": c.p.Path != "",
			// People without morning texts would otherwise never see the weekly question.
			"Week":   !c.p.MorningOn && pilot.WeekDue(c.p, first, c.n.Date),
			"Ending": pilot.DaysBetween(c.n.Date, a.Pilot.End) <= 6}
		a.render(w, 200, "tonight", v)
	}
}

func (a *App) nightAct(w http.ResponseWriter, r *http.Request, c linkCtx) {
	if c.t.NightID == "" {
		http.Error(w, "not a nightly link", 400)
		return
	}
	now, act := a.Now(), r.PostFormValue("action")
	path, clip := r.PostFormValue("path"), r.PostFormValue("clip")
	if _, ok := pilot.ClipByID(clip); !ok {
		clip = ""
	}
	if act == "start" {
		if path == "mine" && ritual(r) == "" {
			v := c.view("My ritual", "dim")
			v.Data, v.Err = pilot.JournalPrompt(c.n.Date), "Write a few words for your ritual, or pick one from the list."
			a.render(w, 422, "mine", v)
			return
		}
		if path != "mine" && (clip == "" || (path != "guide" && path != "surprise")) {
			http.Error(w, "unknown ritual", 400)
			return
		}
	}
	a.St.SetSeen(c.p.ID, now)
	err := a.engage(c.p.ID, c.n.ID, func(n *pilot.Night, p *pilot.Participant) {
		if tz := r.PostFormValue("tz"); validZone(tz) {
			p.TZ = tz // the phone may have travelled
		}
		switch act {
		case "start":
			if n.StartedAt.IsZero() {
				n.StartedAt = now
			}
			n.Path, n.Clip, n.SkippedAt = path, clip, time.Time{}
			if p.Path == "" {
				p.Path = path // the first choice becomes the saved preference
			}
			if path == "mine" {
				n.Clip = ""
				p.Ritual = ritual(r)
			}
		case "done":
			n.DoneAt = now
		case "skip":
			if n.StartedAt.IsZero() {
				n.SkippedAt = now
			}
		}
	})
	if err != nil {
		a.fail(w, err)
		return
	}
	if act == "pause" {
		if err := a.pause(c.p.ID, 3); err != nil {
			a.fail(w, err)
			return
		}
	}
	if r.Header.Get("X-Quiet") != "" { // sent by the page's script
		w.WriteHeader(204)
		return
	}
	http.Redirect(w, r, "/n/"+c.tok+"?go=goodnight", 303)
}

func (a *App) audio(w http.ResponseWriter, r *http.Request) {
	c, ok := pilot.ClipByID(strings.TrimSuffix(r.PathValue("id"), ".mp3"))
	if !ok {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "audio/mpeg")
	w.Header().Set("Cache-Control", "public, max-age=300")
	b, err := files.ReadFile("audio/" + c.ID + ".mp3")
	if err != nil { // no recording yet: a draft of this clip, or the general tone
		if b, err = files.ReadFile("audio/" + c.ID + ".draft.mp3"); err != nil {
			b, _ = files.ReadFile("audio/placeholder.mp3")
		}
	}
	// Vercel refuses replies over 4.5 MB, and the long session is bigger than
	// that. Players ask for "everything from here"; give them the next piece
	// and they ask again.
	const piece = 2 << 20
	if from, ok := strings.CutPrefix(r.Header.Get("Range"), "bytes="); ok && strings.HasSuffix(from, "-") {
		if n, err := strconv.Atoi(strings.TrimSuffix(from, "-")); err == nil && n >= 0 && n+piece < len(b) {
			r.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", n, n+piece-1))
		}
	}
	http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(b))
}

// MissingAudio lists recordings that still play the placeholder sound.
func (a *App) MissingAudio() (out []string) {
	for _, c := range append([]pilot.Clip{pilot.LongScan, pilot.Awake}, pilot.Clips...) {
		if _, err := fs.Stat(files, "audio/"+c.ID+".mp3"); err != nil {
			out = append(out, c.ID+".mp3")
		}
	}
	return
}

// ---- morning ----

func (a *App) morningPage(w http.ResponseWriter, r *http.Request, c linkCtx) {
	if r.URL.Query().Get("go") == "thanks" {
		a.render(w, 200, "thanks", c.view("Thanks", "day"))
		return
	}
	a.render(w, 200, "morning", c.view("Last night", "day"))
}

func oneOf(r *http.Request, name string, vals ...string) string {
	if v := r.PostFormValue(name); slices.Contains(vals, v) {
		return v
	}
	return ""
}

func (a *App) morningSave(w http.ResponseWriter, r *http.Request, c linkCtx) {
	down := oneOf(r, "phone_down", "yes", "no", "already", "skipped")
	if down == "" || c.t.Kind != "morning" {
		v := c.view("Last night", "day")
		v.Err = "Pick one answer to the first question."
		a.render(w, 422, "morning", v)
		return
	}
	err := a.engage(c.p.ID, c.n.ID, func(n *pilot.Night, _ *pilot.Participant) {
		n.PhoneDown, n.AnsweredAt = down, a.Now()
		n.Tried = oneOf(r, "tried", "yes", "no")
		n.Felt = oneOf(r, "felt", "better", "same", "worse")
		n.Concern = oneOf(r, "concern", "pressure", "unwanted", "scrolling")
	})
	if err != nil {
		a.fail(w, err)
		return
	}
	to := "?go=thanks"
	if a.dueQuestion(c.p) != "" {
		to = "/week"
	}
	http.Redirect(w, r, "/n/"+c.tok+to, 303)
}

func (a *App) weekPage(w http.ResponseWriter, r *http.Request, c linkCtx) {
	v := c.view("One question", c.light())
	v.Data = a.dueQuestion(c.p)
	a.render(w, 200, "week", v)
}

func (c linkCtx) light() string {
	if c.t.Kind == "morning" {
		return "day"
	}
	return "dim"
}

func (a *App) weekSave(w http.ResponseWriter, r *http.Request, c linkCtx) {
	n := nightsField(r, "nights")
	if n < 0 {
		v := c.view("One question", c.light())
		v.Data = a.dueQuestion(c.p)
		v.Err = "Slide to a number from 0 to 7."
		a.render(w, 422, "week", v)
		return
	}
	if err := a.update(c.p.ID, func(p *pilot.Participant) {
		switch a.dueQuestion(*p) {
		case "start":
			p.Baseline = n
		case "week":
			p.Week1 = n
		}
	}); err != nil {
		a.fail(w, err)
		return
	}
	to := "?go=thanks"
	if c.t.Kind == "settings" {
		http.Redirect(w, r, "/", 303)
		return
	}
	if c.t.Kind != "morning" {
		to = "?go=menu"
	}
	http.Redirect(w, r, "/n/"+c.tok+to, 303)
}

// ---- settings ----

func (a *App) settingsPage(w http.ResponseWriter, r *http.Request, c linkCtx) {
	v := c.view("Settings", "dim")
	v.Note = map[string]string{"saved": "Saved.", "paused": "Paused.", "resumed": "Resumed.",
		"stopped": "Stopped."}[r.URL.Query().Get("ok")]
	if v.Note == "Saved." || v.Note == "Resumed." {
		v.Note += " " + a.firstText(c.p)
	}
	v.Overnight = a.St.Overnight(c.p.ID)
	a.render(w, 200, "settings", v)
}

func (a *App) settingsSave(w http.ResponseWriter, r *http.Request, c linkCtx) {
	back := func(q string) { http.Redirect(w, r, "/n/"+c.tok+"/settings?ok="+q, 303) }
	var err error
	switch r.PostFormValue("action") {
	case "pause":
		n, _ := strconv.Atoi(r.PostFormValue("nights"))
		if n < 0 || n > 31 {
			n = 0
		}
		if err = a.pause(c.p.ID, n); err == nil {
			back("paused")
		}
	case "resume":
		// After a texted STOP the carrier blocks us until the person texts START.
		if c.p.Status != pilot.Stopped || c.push {
			err = a.resume(c.p.ID)
		}
		if err == nil {
			back("resumed")
		}
	case "stop":
		a.stop(c.p.ID)
		back("stopped")
	case "delete":
		if r.PostFormValue("sure") != "1" {
			v := c.view("Settings", "dim")
			v.Err = "Check the box to confirm you want everything deleted."
			v.Overnight = a.St.Overnight(c.p.ID)
			a.render(w, 422, "settings", v)
			return
		}
		err = a.St.Locked(func() error { return a.St.Delete(c.p.ID) })
		if err == nil {
			http.SetCookie(w, a.cookie("", -1))
			a.render(w, 200, "message", view{Title: "Everything is deleted", Light: "dim", NoIndex: true,
				Note: "Your settings and history are gone from our records, and so is the way to reach you. Goodnight."})
		}
	default:
		next := c.p
		if perr := readPrefs(r, &next); perr != nil {
			v := c.view("Settings", "dim")
			v.P, v.Err = next, perr.Error()
			v.Overnight = a.St.Overnight(c.p.ID)
			a.render(w, 422, "settings", v)
			return
		}
		now := a.Now()
		err = a.update(c.p.ID, func(p *pilot.Participant) {
			p.TZ, p.Evening, p.QuietStart, p.QuietEnd = next.TZ, next.Evening, next.QuietStart, next.QuietEnd
			p.MorningOn, p.Morning, p.Path, p.Ritual, p.Themes = next.MorningOn, next.Morning, next.Path, next.Ritual, next.Themes
			p.EligibleAt = now
		})
		if err == nil && next.MorningOn != c.p.MorningOn {
			t := now
			if !next.MorningOn {
				t = time.Time{}
			}
			err = a.St.SetMorningConsent(c.p.ID, t)
		}
		if err == nil {
			back("saved")
		}
	}
	if err != nil {
		a.fail(w, err)
	}
}

// ---- Twilio webhooks ----

func (a *App) fromTwilio(w http.ResponseWriter, r *http.Request) bool {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", 400)
		return false
	}
	if !sms.Valid(a.AuthToken, a.PublicURL+r.URL.RequestURI(), r.PostForm, r.Header.Get("X-Twilio-Signature")) || a.AuthToken == "" {
		http.Error(w, "bad signature", 403)
		return false
	}
	return true
}

func (a *App) smsIn(w http.ResponseWriter, r *http.Request) {
	if !a.fromTwilio(w, r) {
		return
	}
	reply := a.Inbound(r.PostForm.Get("From"), r.PostForm.Get("Body"), r.PostForm.Get("OptOutType"))
	w.Header().Set("Content-Type", "text/xml")
	var b bytes.Buffer
	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?><Response>`)
	if reply != "" {
		b.WriteString("<Message>")
		template.HTMLEscape(&b, []byte(reply))
		b.WriteString("</Message>")
	}
	b.WriteString("</Response>")
	b.WriteTo(w)
}

func (a *App) smsStatus(w http.ResponseWriter, r *http.Request) {
	if !a.fromTwilio(w, r) {
		return
	}
	a.Delivery(r.URL.Query().Get("m"), r.PostForm.Get("MessageStatus"), r.PostForm.Get("ErrorCode"))
	w.WriteHeader(204)
}
