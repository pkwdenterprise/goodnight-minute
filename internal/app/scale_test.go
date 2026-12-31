package app

import (
	"context"
	"fmt"
	"os"
	"sync"
	"testing"
	"time"

	"goodnight/internal/pilot"
	"goodnight/internal/push"
	"goodnight/internal/store"
)

type slowPush struct {
	mu   sync.Mutex
	got  map[string]int
	busy int
	most int
}

func (s *slowPush) Send(_ context.Context, sub push.Subscription, _ push.Message) error {
	s.mu.Lock()
	s.got[sub.Endpoint]++
	s.busy++
	s.most = max(s.most, s.busy)
	s.mu.Unlock()
	time.Sleep(150 * time.Millisecond)
	s.mu.Lock()
	s.busy--
	s.mu.Unlock()
	return nil
}

// A thousand people who all chose 10 PM each hear once, well inside a minute,
// even when two runs overlap. Set SCALE=1 to run it.
func TestAThousandAtTenPM(t *testing.T) {
	n := 60
	if os.Getenv("SCALE") != "" {
		n = 1000
	}
	r, _, _ := phoneRig(t, "2027-01-02 12:00")
	p := &slowPush{got: map[string]int{}}
	r.a.Push, r.a.Parallel = p, 20
	now := r.a.Now()
	for i := range n {
		id := store.NewID()
		if err := r.a.St.SaveParticipant(pilot.Participant{ID: id, CreatedAt: now, ConfirmedAt: now, EligibleAt: now, Source: "x", TZ: "America/New_York",
			Evening: "22:00", QuietStart: "23:00", QuietEnd: "07:00", Morning: "08:00", Baseline: -1, Week1: -1, Status: pilot.Active}); err != nil {
			t.Fatal(err)
		}
		e := fmt.Sprintf("https://web.push.apple.com/%d", i)
		if err := r.a.St.SetDevice(id, e, []byte(subJSON(fmt.Sprint(i))), "v", now, time.Time{}); err != nil {
			t.Fatal(err)
		}
	}
	at := time.Date(2027, 1, 2, 22, 1, 0, 0, pilot.Loc("America/New_York"))
	r.a.Now = func() time.Time { return at }
	start := time.Now()
	var wg sync.WaitGroup
	for range 2 {
		wg.Add(1)
		go func() { defer wg.Done(); r.a.Tick(context.Background()) }()
	}
	wg.Wait()
	took := time.Since(start)
	if len(p.got) != n {
		t.Fatal("reached", len(p.got), "of", n)
	}
	for e, c := range p.got {
		if c != 1 {
			t.Fatal(e, c)
		}
	}
	if p.most < 2 || took > 45*time.Second {
		t.Fatal("too slow", took, p.most)
	}
	t.Log(n, "people in", took.Round(time.Millisecond), "with", p.most, "at once")
}
