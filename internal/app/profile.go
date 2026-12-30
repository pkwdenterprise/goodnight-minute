package app

import (
	"errors"
	"net/http"

	"goodnight/internal/pilot"
	"goodnight/internal/sms"
	"goodnight/internal/store"
)

// A profile is a name and a confirmed number on top of an anonymous signup. It
// is always optional. It lets one person use several devices, and come back
// after losing one.

type profileData struct {
	Name, Phone string
	Devices     int
	Joined      bool // this device just joined an existing profile
}

func (a *App) profile(w http.ResponseWriter, r *http.Request) {
	if a.Verify == nil {
		http.Redirect(w, r, "/", 303)
		return
	}
	p, ok := a.member(r)
	v := view{Title: "Your profile", Light: "lamp", NoIndex: true, P: p, Member: ok, Data: profileData{}}
	if ok {
		people, err := a.St.People()
		if err != nil {
			a.fail(w, err)
			return
		}
		if w, known := people[p.ID]; known {
			v.Data = profileData{w.Name, prettyPhone(w.Phone), a.St.CountDevices(p.ID), r.URL.Query().Get("joined") != ""}
		}
	}
	a.render(w, 200, "profile", v)
}

func (a *App) profileSave(w http.ResponseWriter, r *http.Request) {
	if a.Verify == nil {
		http.NotFound(w, r)
		return
	}
	phone, name := sms.Normalize(r.PostFormValue("phone")), personName(r.PostFormValue("name"))
	if !a.proven(phone, r.PostFormValue("proof")) {
		answer(w, 422, "error", "Confirm your number again. The last code has run out.")
		return
	}
	p, member := a.member(r)
	next, bad := "/profile", ""
	err := a.St.Locked(func() error {
		owner, err := a.St.IDByPerson(phone)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return err
		}
		switch {
		case member && a.St.HasPerson(p.ID):
			bad = "This device already has a profile."
		case owner != "" && member:
			// Same person, second device: it joins the profile they already have.
			subs, err := a.St.Devices(p.ID)
			if err != nil {
				return err
			}
			q, err := a.St.Participant(owner)
			if err != nil {
				return err
			}
			if err := a.St.Merge(p.ID, owner); err != nil {
				return err
			}
			for _, raw := range subs {
				if err := a.saveDevice(q, raw); err != nil {
					return err
				}
			}
			next = "/profile?joined=1"
			return a.signIn(w, owner)
		case owner != "":
			next = "/remind?here=1"
			return a.signIn(w, owner)
		case !member:
			bad = "We don't have a profile with that number yet. Turn on reminders first, then add your number."
		case name == "":
			bad = "Enter your name."
		default:
			return a.St.SetPerson(p.ID, store.Person{Name: name, Phone: phone, Confirmed: a.Now()}, consentVersion)
		}
		return nil
	})
	switch {
	case err != nil:
		answer(w, 500, "error", "That didn't save. Try once more.")
	case bad != "":
		answer(w, 422, "error", bad)
	default:
		answer(w, 200, "next", next)
	}
}

// offerProfile waits until someone has used a few nights, and for daytime.
func (a *App) offerProfile(p pilot.Participant) bool {
	if a.Verify == nil || p.Status != pilot.Active || a.St.HasPerson(p.ID) {
		return false
	}
	if h := a.Now().In(pilot.Loc(p.TZ)).Hour(); h < 6 || h >= 17 {
		return false
	}
	ns, _ := a.St.Nights(p.ID)
	used := 0
	for _, n := range ns {
		if !n.StartedAt.IsZero() {
			used++
		}
	}
	return used >= 3
}
