// The Goodnight Minute: one evening text, one minute, then a phone-free night.
package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"net/mail"
	"net/url"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"
	_ "time/tzdata" // so time zones work in a bare container

	"goodnight/internal/app"
	"goodnight/internal/pilot"
	"goodnight/internal/push"
	"goodnight/internal/sms"
	"goodnight/internal/store"
)

func env(k, def string) string {
	// Values pasted into a dashboard often bring their quotes along.
	if v := strings.TrimSpace(strings.Trim(strings.TrimSpace(os.Getenv(k)), `"'`)); v != "" {
		return v
	}
	return def
}

func unset(keys []string) (out []string) {
	for _, k := range keys {
		if env(k, "") == "" {
			out = append(out, k)
		}
	}
	return
}

// explain answers every request with what is still missing, so a first deploy
// shows a to-do list instead of a crash page. Errors that reach here must name
// settings, never values, because anyone can open the page.
func explain(addr string, err error) error {
	slog.Error("not set up yet", "err", err)
	return http.ListenAndServe(addr, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "The Goodnight Minute isn't set up yet.\n\n"+err.Error(), http.StatusServiceUnavailable)
	}))
}

func main() {
	if err := run(); err != nil {
		if env("VERCEL", "") != "" {
			err = explain(":"+env("PORT", "8080"), err)
		}
		fmt.Fprintln(os.Stderr, "goodnight:", err)
		os.Exit(1)
	}
}

func run() error {
	dev := flag.Bool("dev", false, "run with a pretend phone and a clock you can move; sends no real texts")
	newKey := flag.Bool("new-key", false, "print a fresh DATA_KEY and exit")
	flag.Parse()
	if *newKey {
		b := make([]byte, 32)
		rand.Read(b)
		fmt.Println(hex.EncodeToString(b))
		return nil
	}

	port := env("PORT", "8080")
	o := app.Options{
		Pilot: pilot.Config{
			Start: env("PILOT_START", "2026-12-29"), End: env("PILOT_END", "2027-01-31"),
			EnrollClose: env("ENROLL_CLOSE", "2027-01-24"), PurgeOn: env("PURGE_ON", "2027-03-01"),
		},
		PublicURL: strings.TrimRight(env("PUBLIC_URL", ""), "/"),
		Operator:  env("OPERATOR_NAME", ""), Support: env("SUPPORT_EMAIL", ""), Number: env("DISPLAY_NUMBER", ""),
		Price: env("PRICE", "$1.99"), AuthToken: env("TWILIO_AUTH_TOKEN", ""), AdminPass: env("ADMIN_PASSWORD", ""),
		TrustProx: env("TRUST_PROXY", "") == "1", CronKey: env("CRON_SECRET", ""), Dev: *dev,
	}
	// Vercel runs the program only while it answers requests and keeps no files,
	// so there the schedule in vercel.json does the ticking and Postgres the storing.
	vercel := env("VERCEL", "") != ""
	if vercel {
		o.TrustProx, o.OnVercel, o.Hosts = true, true, "Vercel and Neon"
		if h := env("VERCEL_PROJECT_PRODUCTION_URL", ""); h != "" && o.PublicURL == "" {
			o.PublicURL = "https://" + h
		}
	}
	for _, d := range []string{o.Pilot.Start, o.Pilot.End, o.Pilot.EnrollClose, o.Pilot.PurgeOn} {
		if _, err := time.Parse("2006-01-02", d); err != nil {
			return fmt.Errorf("dates must look like 2027-01-31, got %q", d)
		}
	}
	if o.Pilot.PurgeOn <= o.Pilot.End {
		return errors.New("PURGE_ON must be after PILOT_END")
	}
	var err error
	if o.Pilot.Cap, err = strconv.Atoi(env("MAX_PARTICIPANTS", "10")); err != nil {
		return errors.New("MAX_PARTICIPANTS must be a number")
	}

	dir := env("DATA_DIR", "data")
	addr := ":" + port
	var key []byte
	var sender sms.Sender
	textOff := ""
	if *dev {
		addr = "127.0.0.1:" + port
		o.PublicURL = "http://localhost:" + port
		o.Operator, o.Support = env("OPERATOR_NAME", "Your Name"), env("SUPPORT_EMAIL", "help@example.com")
		o.Number, o.AdminPass, o.Price = env("DISPLAY_NUMBER", "(555) 010-0199"), env("ADMIN_PASSWORD", "dev"), env("PRICE", "$1.99")
		key = make([]byte, 32)
		if dir, err = os.MkdirTemp("", "goodnight-dev-"); err != nil {
			return err
		}
		defer os.RemoveAll(dir)
	} else {
		need := []string{"OPERATOR_NAME", "SUPPORT_EMAIL", "ADMIN_PASSWORD", "DATA_KEY"}
		if o.PublicURL == "" {
			need = append(need, "PUBLIC_URL")
		}
		if vercel {
			need = append(need, "DATABASE_URL", "CRON_SECRET")
		}
		// Texting is optional. Without all four, or with a half-finished setup, it
		// stays off and the results page says why.
		texting := []string{"TWILIO_ACCOUNT_SID", "TWILIO_AUTH_TOKEN", "TWILIO_FROM", "DISPLAY_NUMBER"}
		if missing := unset(need); len(missing) > 0 {
			return fmt.Errorf("set these first: %s\n(to try it without any of them, run with -dev)", strings.Join(missing, ", "))
		}
		if u, err := url.Parse(o.PublicURL); err != nil || u.Scheme != "https" || u.Host == "" {
			return errors.New("PUBLIC_URL must start with https://")
		}
		if _, err := mail.ParseAddress(o.Support); err != nil {
			return errors.New("SUPPORT_EMAIL is not an email address")
		}
		if len(o.AdminPass) < 12 {
			return errors.New("ADMIN_PASSWORD must be at least 12 characters")
		}
		if key, err = hex.DecodeString(env("DATA_KEY", "")); err != nil || len(key) != 32 {
			return errors.New("DATA_KEY must be exactly 64 characters, using only 0-9 and a-f, as openssl rand -hex 32 prints it")
		}
		if o.CronKey != "" && len(o.CronKey) < 16 {
			return errors.New("CRON_SECRET must be at least 16 characters")
		}
		if len(unset(texting)) == 0 {
			sender = &sms.Twilio{AccountSID: env("TWILIO_ACCOUNT_SID", ""), AuthToken: o.AuthToken,
				From: env("TWILIO_FROM", ""), PublicURL: o.PublicURL}
		} else {
			textOff = "To turn them on, set " + strings.Join(unset(texting), ", ") + ", but only once the number is approved."
		}
		if env("DATABASE_URL", "") == "" {
			if err := os.MkdirAll(dir, 0o700); err != nil {
				return err
			}
		}
	}

	var st *store.Store
	if dsn := env("DATABASE_URL", ""); dsn != "" && !*dev {
		st, err = store.OpenPostgres(dsn, key)
	} else {
		st, err = store.Open(dir, key)
	}
	if err != nil {
		return err
	}
	defer st.Close()
	a := app.New(o, st, sender)
	notify, err := push.New(key, o.Support)
	if err != nil {
		return err
	}
	a.Push, a.PushKey = notify, notify.Public
	// Confirming numbers is optional too. A half-finished setup leaves it off and
	// says so on the results page, so the site never goes down over it.
	// An API key is the better login, since it can be revoked on its own. The
	// account SID and auth token work too.
	a.NightCard, a.TextOff = true, textOff
	if !*dev {
		a.Parallel = 20
	}
	a.Trial = env("VERCEL_ENV", "") == "preview"
	a.Moved = !a.Trial && env("PUBLIC_URL", "") != "" && !strings.HasSuffix(a.Host(), ".vercel.app")
	login := []string{"TWILIO_API_KEY", "TWILIO_API_SECRET"}
	if len(unset(login)) == 2 && env("TWILIO_AUTH_TOKEN", "") != "" {
		login = []string{"TWILIO_ACCOUNT_SID", "TWILIO_AUTH_TOKEN"}
	}
	user, svc := env(login[0], ""), env("TWILIO_VERIFY_SID", "")
	switch n := unset(append(login, "TWILIO_VERIFY_SID")); {
	case len(n) > 0:
		a.VerifyOff = "To ask for one, set " + strings.Join(n, ", ") + "."
	case !strings.HasPrefix(user, "SK") && !strings.HasPrefix(user, "AC"):
		a.VerifyOff = "TWILIO_API_KEY should start with SK."
	case !strings.HasPrefix(svc, "VA"):
		a.VerifyOff = "TWILIO_VERIFY_SID should start with VA."
	default:
		a.Verify = &sms.Verify{User: user, Password: env(login[1], ""), ServiceSID: svc}
	}
	if *dev {
		start := time.Now()
		if s := env("DEV_NOW", ""); s != "" {
			if start, err = time.Parse(time.RFC3339, s); err != nil {
				return err
			}
		}
		ph := app.NewPhone(start)
		a.UseDevPhone(ph)
		a.Verify = app.DevCodes{Phone: ph}
		if env("DEV_TEXTS", "") == "off" { // as before Twilio approves the number
			a.SMS = nil
		}
	}
	if m := a.MissingAudio(); len(m) > 0 {
		slog.Warn("these recordings are missing, so a placeholder sound plays", "files", m)
	}

	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	done := make(chan struct{})
	if vercel {
		close(done)
	} else {
		go func() { a.Run(ctx); close(done) }()
	}
	srv := &http.Server{Addr: addr, Handler: a.Handler(), ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout: 20 * time.Second, WriteTimeout: 60 * time.Second, IdleTimeout: 2 * time.Minute}
	go func() {
		<-ctx.Done()
		c, stop := context.WithTimeout(context.Background(), 10*time.Second)
		defer stop()
		srv.Shutdown(c)
	}()
	if *dev {
		fmt.Printf("\n  Signup page     %s\n  Pretend phone   %s/dev/phone\n  Results         %s/admin (any name, password %q)\n\n",
			o.PublicURL, o.PublicURL, o.PublicURL, o.AdminPass)
	} else {
		slog.Info("running", "url", o.PublicURL, "pilot", o.Pilot.Start+" to "+o.Pilot.End, "cap", o.Pilot.Cap)
	}
	if err := srv.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	<-done // let a text in flight finish
	return nil
}
