package store

import (
	"testing"
	"time"
)

// Signups from when a person had one device must survive the move.
func TestOldDevicesMove(t *testing.T) {
	dir, key := t.TempDir(), make([]byte, 32)
	s, err := Open(dir, key)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetDevice("p1", "https://web.push.apple.com/x", []byte("sub"), "v", time.Unix(100, 0), time.Time{}); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{`INSERT INTO {devices} SELECT participant_id,sub_enc,endpoint_hash,consent_version,consent_at,morning_consent_at FROM {endpoints}`, `DELETE FROM {endpoints}`} {
		if _, err := s.contacts.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	s.Close()
	for range 2 { // starting twice must not hurt
		if s, err = Open(dir, key); err != nil {
			t.Fatal(err)
		}
		got, err := s.Devices("p1")
		if err != nil || len(got) != 1 || string(got[0]) != "sub" {
			t.Fatal(got, err)
		}
		var n int
		if s.contacts.QueryRow(`SELECT COUNT(*) FROM {devices}`).Scan(&n); n != 0 {
			t.Fatal("old row left behind")
		}
		s.Close()
	}
}
