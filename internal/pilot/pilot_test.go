package pilot

import (
	"testing"
	"time"
)

var cfg = Config{Start: "2027-01-01", End: "2027-01-31", EnrollClose: "2027-01-24", PurgeOn: "2027-03-01", Cap: 10}

func person(tz string) Participant {
	return Participant{ID: "p", TZ: tz, Evening: "22:00", QuietStart: "23:00", QuietEnd: "07:00", Morning: "08:00",
		MorningOn: true, Week1: -1, Status: Active}
}

func when(t *testing.T, tz, s string) time.Time {
	t.Helper()
	x, err := time.ParseInLocation("2006-01-02 15:04", s, Loc(tz))
	if err != nil {
		t.Fatal(err)
	}
	return x
}

func TestEveningTiming(t *testing.T) {
	for _, tz := range []string{"America/New_York", "America/Phoenix", "Pacific/Honolulu"} {
		p := person(tz)
		for _, c := range []struct {
			at   string
			want Action
		}{
			{"2027-01-05 21:59", None}, {"2027-01-05 22:00", SendEvening}, {"2027-01-05 22:29", SendEvening},
			{"2027-01-05 22:30", None}, // too late: skip, don't text late
			{"2026-12-31 22:00", None}, {"2027-01-31 22:00", SendEvening}, {"2027-02-01 22:00", None},
		} {
			if got, _ := Decide(cfg, p, nil, when(t, tz, c.at)); got != c.want {
				t.Errorf("%s %s: got %v want %v", tz, c.at, got, c.want)
			}
		}
	}
}

func TestAfterMidnight(t *testing.T) {
	tz := "America/Chicago"
	p := person(tz)
	p.Evening, p.QuietStart = "00:30", "01:00"
	act, night := Decide(cfg, p, nil, when(t, tz, "2027-01-06 00:30"))
	if act != SendEvening || night != "2027-01-05" {
		t.Fatal(act, night)
	}
	last := &Night{Date: "2027-01-05", SendStatus: "sent"}
	if act, _ := Decide(cfg, p, last, when(t, tz, "2027-01-06 00:35")); act != None {
		t.Fatal("second text for the same night")
	}
	if act, _ := Decide(cfg, p, nil, when(t, tz, "2027-02-01 00:30")); act != None {
		t.Fatal("text after January 31")
	}
}

func TestQuietHoursBeatSchedule(t *testing.T) {
	tz := "America/New_York"
	p := person(tz)
	p.QuietStart = "21:00"
	if act, _ := Decide(cfg, p, nil, when(t, tz, "2027-01-05 22:00")); act != None {
		t.Fatal("sent in quiet hours")
	}
	if CheckTimes(p) == nil {
		t.Fatal("conflict not reported")
	}
	p.QuietStart = "22:15" // text due 22:00 but the server is 20 minutes late
	if act, _ := Decide(cfg, p, nil, when(t, tz, "2027-01-05 22:20")); act != None {
		t.Fatal("late text sent in quiet hours")
	}
	p.QuietStart = "broken"
	if act, _ := Decide(cfg, p, nil, when(t, tz, "2027-01-05 22:00")); act != None {
		t.Fatal("unreadable quiet hours must block")
	}
}

func TestStatusesThatStaySilent(t *testing.T) {
	tz := "America/New_York"
	for _, s := range []Status{Pending, Waiting, Stopped, Paused, Resting} {
		p := person(tz)
		p.Status = s
		if act, _ := Decide(cfg, p, nil, when(t, tz, "2027-01-05 22:00")); act != None {
			t.Errorf("%s got a text", s)
		}
	}
}

func TestDST(t *testing.T) {
	// Clocks spring forward on March 14, 2027.
	c := cfg
	c.End = "2027-03-31"
	tz := "America/New_York"
	for _, d := range []string{"2027-03-13", "2027-03-14", "2027-03-15"} {
		if act, _ := Decide(c, person(tz), nil, when(t, tz, d+" 22:00")); act != SendEvening {
			t.Error(d)
		}
	}
}

func TestSuggestions(t *testing.T) {
	p := person("America/New_York")
	p.Path = "guide"
	if o := Order(p, nil); o[0] != "guide" {
		t.Fatal(o)
	}
	h := []Night{{Path: "guide", Felt: "worse"}, {Path: "guide", Felt: "worse"}}
	if o := Order(p, h); o[2] != "guide" {
		t.Fatal(o)
	}
	if GuideClip("2027-01-02", nil).ID != "body-breath" ||
		GuideClip("2027-01-03", []Night{{Clip: "body-breath"}}).ID != "breathing-a" ||
		GuideClip("2027-01-04", []Night{{Clip: "breathing-a"}}).ID != "breathing-b" ||
		GuideClip("2027-01-05", []Night{{Clip: "breathing-b"}}).ID != "body-breath" ||
		GuideClip("2027-01-10", nil).Theme != "tension" {
		t.Fatal("guide clip")
	}
	p.Themes = []string{"tomorrow"}
	for _, d := range []string{"2027-01-02", "2027-01-03", "2027-01-09"} {
		if c := SurpriseClip(p, d, []Night{{Clip: "tomorrow-a", Felt: "worse"}}); c.ID != "tomorrow-b" {
			t.Fatal(c.ID)
		}
	}
}

func TestClipsFitTheMinute(t *testing.T) {
	for _, c := range append([]Clip{LongScan, Awake}, Clips...) {
		length := 60
		if c.ID == LongScan.ID {
			length = 180
		}
		if c.ID == Awake.ID {
			length = 1200
		}
		for i, q := range c.Cues {
			end := length
			if i+1 < len(c.Cues) {
				end = c.Cues[i+1].At
			}
			// An unhurried read is about two and a half words a second.
			if words := len(fieldsOf(q.Text)); float64(words)/2.5 > float64(end-q.At) {
				t.Errorf("%s at %d: %d words in %d seconds", c.ID, q.At, words, end-q.At)
			}
		}
	}
}

func fieldsOf(s string) (out []string) {
	w := ""
	for _, r := range s + " " {
		if r == ' ' {
			if w != "" {
				out = append(out, w)
			}
			w = ""
		} else {
			w += string(r)
		}
	}
	return
}
