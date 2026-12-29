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
	"goodnight/internal/sms"
	"goodnight/internal/store"
)

func env(k, def string) string {
	if v := strings.TrimSpace(os.Getenv(k)); v != "" {
		return v
	}
	return def
}

func main() {
	if err := run(); err != nil {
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
			Start: env("PILOT_START", "2027-01-01"), End: env("PILOT_END", "2027-01-31"),
			EnrollClose: env("ENROLL_CLOSE", "2027-01-24"), PurgeOn: env("PURGE_ON", "2027-03-01"),
		},
		PublicURL: strings.TrimRight(env("PUBLIC_URL", ""), "/"),
		Operator:  env("OPERATOR_NAME", ""), Support: env("SUPPORT_EMAIL", ""), Number: env("DISPLAY_NUMBER", ""),
		Price: env("PRICE", "$9.99"), AuthToken: env("TWILIO_AUTH_TOKEN", ""), AdminPass: env("ADMIN_PASSWORD", ""),
		AudioDir: env("AUDIO_DIR", "audio"), TrustProx: env("TRUST_PROXY", "") == "1", Dev: *dev,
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
	if *dev {
		addr = "127.0.0.1:" + port
		o.PublicURL = "http://localhost:" + port
		o.Operator, o.Support = env("OPERATOR_NAME", "Your Name"), env("SUPPORT_EMAIL", "help@example.com")
		o.Number, o.AdminPass, o.Price = env("DISPLAY_NUMBER", "(555) 010-0199"), env("ADMIN_PASSWORD", "dev"), env("PRICE", "$9.99")
		key = make([]byte, 32)
		if dir, err = os.MkdirTemp("", "goodnight-dev-"); err != nil {
			return err
		}
		defer os.RemoveAll(dir)
	} else {
		var missing []string
		for _, k := range []string{"PUBLIC_URL", "OPERATOR_NAME", "SUPPORT_EMAIL", "DISPLAY_NUMBER", "ADMIN_PASSWORD",
			"DATA_KEY", "TWILIO_ACCOUNT_SID", "TWILIO_AUTH_TOKEN", "TWILIO_FROM"} {
			if env(k, "") == "" {
				missing = append(missing, k)
			}
		}
		if len(missing) > 0 {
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
			return errors.New("DATA_KEY must be 64 hex characters; make one with -new-key")
		}
		sender = &sms.Twilio{AccountSID: env("TWILIO_ACCOUNT_SID", ""), AuthToken: o.AuthToken,
			From: env("TWILIO_FROM", ""), PublicURL: o.PublicURL}
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return err
		}
	}

	st, err := store.Open(dir, key)
	if err != nil {
		return err
	}
	defer st.Close()
	a := app.New(o, st, sender)
	if *dev {
		start := time.Now()
		if s := env("DEV_NOW", ""); s != "" {
			if start, err = time.Parse(time.RFC3339, s); err != nil {
				return err
			}
		}
		a.UseDevPhone(app.NewPhone(start))
	}
	if m := a.MissingAudio(); len(m) > 0 {
		slog.Warn("these recordings are missing, so a placeholder sound plays", "dir", o.AudioDir, "files", m)
	}

	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	done := make(chan struct{})
	go func() { a.Run(ctx); close(done) }()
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
