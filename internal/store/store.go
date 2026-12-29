// Package store keeps phone numbers and activity in two separate SQLite files.
// contacts.db knows phone numbers (encrypted) and consent. activity.db knows
// what happened, under a random ID. Neither is useful for contacting or
// identifying anyone without the other.
package store

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"path/filepath"
	"strings"
	"time"

	"goodnight/internal/pilot"

	_ "github.com/mattn/go-sqlite3"
)

var ErrNotFound = errors.New("not found")

type Store struct {
	contacts, activity *sql.DB
	aead               cipher.AEAD
	hashKey            []byte
}

const contactsSchema = `
CREATE TABLE IF NOT EXISTS contacts (
  id TEXT PRIMARY KEY,
  phone_enc BLOB NOT NULL,
  phone_hash TEXT NOT NULL UNIQUE,
  consent_version TEXT NOT NULL,
  sms_consent_at INTEGER NOT NULL,
  morning_consent_at INTEGER NOT NULL DEFAULT 0
);`

const activitySchema = `
CREATE TABLE IF NOT EXISTS participants (
  id TEXT PRIMARY KEY, created_at INTEGER, confirmed_at INTEGER, source TEXT, tz TEXT,
  evening TEXT, quiet_start TEXT, quiet_end TEXT, path TEXT, ritual TEXT, themes TEXT,
  morning_on INTEGER, morning TEXT, phone_down TEXT, baseline INTEGER, week1 INTEGER,
  status TEXT, pause_until TEXT, ignored INTEGER, eligible_at INTEGER
);
CREATE TABLE IF NOT EXISTS nights (
  id TEXT PRIMARY KEY, participant_id TEXT NOT NULL, date TEXT NOT NULL, gentle INTEGER,
  sent_at INTEGER, send_status TEXT, engaged_at INTEGER DEFAULT 0, path TEXT DEFAULT '',
  clip TEXT DEFAULT '', started_at INTEGER DEFAULT 0, done_at INTEGER DEFAULT 0,
  skipped_at INTEGER DEFAULT 0, morning_sent_at INTEGER DEFAULT 0, phone_down TEXT DEFAULT '',
  tried TEXT DEFAULT '', felt TEXT DEFAULT '', concern TEXT DEFAULT '', answered_at INTEGER DEFAULT 0,
  UNIQUE (participant_id, date)
);
CREATE TABLE IF NOT EXISTS tokens (
  hash TEXT PRIMARY KEY, participant_id TEXT NOT NULL, kind TEXT NOT NULL, night_id TEXT, expires_at INTEGER
);
CREATE TABLE IF NOT EXISTS messages (
  id TEXT PRIMARY KEY, participant_id TEXT NOT NULL, night_id TEXT, kind TEXT, status TEXT, error TEXT, at INTEGER
);
CREATE TABLE IF NOT EXISTS counts (source TEXT, event TEXT, n INTEGER, PRIMARY KEY (source, event));
`

// Open creates or opens both databases. key is 32 random bytes.
func Open(dir string, key []byte) (*Store, error) {
	if len(key) != 32 {
		return nil, errors.New("the data key must be 32 bytes")
	}
	sub := func(label string) []byte {
		m := hmac.New(sha256.New, key)
		m.Write([]byte(label))
		return m.Sum(nil)
	}
	block, err := aes.NewCipher(sub("encrypt"))
	if err != nil {
		return nil, err
	}
	s := &Store{hashKey: sub("lookup")}
	if s.aead, err = cipher.NewGCM(block); err != nil {
		return nil, err
	}
	open := func(name, schema string) (*sql.DB, error) {
		// secure_delete overwrites removed rows, so "deleted" means deleted.
		db, err := sql.Open("sqlite3", "file:"+filepath.Join(dir, name)+
			"?_journal_mode=WAL&_busy_timeout=5000&_synchronous=FULL&_secure_delete=on")
		if err != nil {
			return nil, err
		}
		db.SetMaxOpenConns(1)
		_, err = db.Exec(schema)
		return db, err
	}
	if s.contacts, err = open("contacts.db", contactsSchema); err != nil {
		return nil, err
	}
	if s.activity, err = open("activity.db", activitySchema); err != nil {
		return nil, err
	}
	return s, nil
}

func (s *Store) Close() { s.contacts.Close(); s.activity.Close() }

func (s *Store) Ping() error {
	if err := s.contacts.Ping(); err != nil {
		return err
	}
	return s.activity.Ping()
}

// NewID returns 100 random bits in characters that survive being the last
// thing in a text-message link.
func NewID() string {
	const abc = "abcdefghijkmnpqrstuvwxyz23456789"
	b := make([]byte, 20)
	rand.Read(b)
	for i := range b {
		b[i] = abc[b[i]&31]
	}
	return string(b)
}

func unix(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.Unix()
}
func at(n int64) time.Time {
	if n == 0 {
		return time.Time{}
	}
	return time.Unix(n, 0)
}

// ---- contacts ----

func (s *Store) phoneHash(phone string) string {
	m := hmac.New(sha256.New, s.hashKey)
	m.Write([]byte(phone))
	return hex.EncodeToString(m.Sum(nil))
}

func (s *Store) AddContact(id, phone, consentVersion string, sms, morning time.Time) error {
	nonce := make([]byte, s.aead.NonceSize())
	rand.Read(nonce)
	enc := s.aead.Seal(nonce, nonce, []byte(phone), []byte(id))
	_, err := s.contacts.Exec(`INSERT INTO contacts VALUES (?,?,?,?,?,?)`,
		id, enc, s.phoneHash(phone), consentVersion, unix(sms), unix(morning))
	return err
}

func (s *Store) SetMorningConsent(id string, t time.Time) error {
	_, err := s.contacts.Exec(`UPDATE contacts SET morning_consent_at=? WHERE id=?`, unix(t), id)
	return err
}

func (s *Store) Phone(id string) (string, error) {
	var enc []byte
	err := s.contacts.QueryRow(`SELECT phone_enc FROM contacts WHERE id=?`, id).Scan(&enc)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotFound
	}
	if err != nil {
		return "", err
	}
	n := s.aead.NonceSize()
	if len(enc) < n {
		return "", errors.New("corrupt contact")
	}
	p, err := s.aead.Open(nil, enc[:n], enc[n:], []byte(id))
	return string(p), err
}

func (s *Store) IDByPhone(phone string) (string, error) {
	var id string
	err := s.contacts.QueryRow(`SELECT id FROM contacts WHERE phone_hash=?`, s.phoneHash(phone)).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotFound
	}
	return id, err
}

// ---- participants ----

const pCols = `id,created_at,confirmed_at,source,tz,evening,quiet_start,quiet_end,path,ritual,themes,
morning_on,morning,phone_down,baseline,week1,status,pause_until,ignored,eligible_at`

type scanner interface{ Scan(...any) error }

func scanP(r scanner) (p pilot.Participant, err error) {
	var c, cf, el int64
	var themes string
	err = r.Scan(&p.ID, &c, &cf, &p.Source, &p.TZ, &p.Evening, &p.QuietStart, &p.QuietEnd, &p.Path, &p.Ritual,
		&themes, &p.MorningOn, &p.Morning, &p.PhoneDown, &p.Baseline, &p.Week1, &p.Status, &p.PauseUntil, &p.Ignored, &el)
	p.CreatedAt, p.ConfirmedAt, p.EligibleAt = at(c), at(cf), at(el)
	if themes != "" {
		p.Themes = strings.Split(themes, ",")
	}
	if errors.Is(err, sql.ErrNoRows) {
		err = ErrNotFound
	}
	return
}

// SaveParticipant inserts or fully updates a participant.
func (s *Store) SaveParticipant(p pilot.Participant) error {
	_, err := s.activity.Exec(`INSERT OR REPLACE INTO participants (`+pCols+`)
VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		p.ID, unix(p.CreatedAt), unix(p.ConfirmedAt), p.Source, p.TZ, p.Evening, p.QuietStart, p.QuietEnd, p.Path, p.Ritual,
		strings.Join(p.Themes, ","), p.MorningOn, p.Morning, p.PhoneDown, p.Baseline, p.Week1, p.Status, p.PauseUntil,
		p.Ignored, unix(p.EligibleAt))
	return err
}

func (s *Store) Participant(id string) (pilot.Participant, error) {
	return scanP(s.activity.QueryRow(`SELECT `+pCols+` FROM participants WHERE id=?`, id))
}

func (s *Store) Participants() ([]pilot.Participant, error) {
	rows, err := s.activity.Query(`SELECT ` + pCols + ` FROM participants ORDER BY confirmed_at, created_at`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []pilot.Participant
	for rows.Next() {
		p, err := scanP(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// Delete erases a person from both databases.
func (s *Store) Delete(id string) error {
	if _, err := s.contacts.Exec(`DELETE FROM contacts WHERE id=?`, id); err != nil {
		return err
	}
	for _, q := range []string{
		`DELETE FROM tokens WHERE participant_id=?`, `DELETE FROM messages WHERE participant_id=?`,
		`DELETE FROM nights WHERE participant_id=?`, `DELETE FROM participants WHERE id=?`} {
		if _, err := s.activity.Exec(q, id); err != nil {
			return err
		}
	}
	return nil
}

// Purge removes everything that could identify someone after the pilot. What
// remains is structured activity under random IDs that no longer map to anyone.
func (s *Store) Purge() error {
	if _, err := s.contacts.Exec(`DELETE FROM contacts`); err != nil {
		return err
	}
	for _, q := range []string{`DELETE FROM tokens`,
		`DELETE FROM participants WHERE status='pending'`,
		`UPDATE participants SET ritual='', tz='', status='stopped' WHERE ritual<>'' OR tz<>'' OR status<>'stopped'`} {
		if _, err := s.activity.Exec(q); err != nil {
			return err
		}
	}
	// Empty the write-ahead logs too, so no copy lingers there.
	s.contacts.Exec(`PRAGMA wal_checkpoint(TRUNCATE)`)
	s.activity.Exec(`PRAGMA wal_checkpoint(TRUNCATE)`)
	return nil
}

// ---- nights ----

const nCols = `id,participant_id,date,gentle,sent_at,send_status,engaged_at,path,clip,started_at,done_at,
skipped_at,morning_sent_at,phone_down,tried,felt,concern,answered_at`

func scanN(r scanner) (n pilot.Night, err error) {
	var sent, eng, st, dn, sk, ms, an int64
	err = r.Scan(&n.ID, &n.ParticipantID, &n.Date, &n.Gentle, &sent, &n.SendStatus, &eng, &n.Path, &n.Clip, &st, &dn,
		&sk, &ms, &n.PhoneDown, &n.Tried, &n.Felt, &n.Concern, &an)
	n.SentAt, n.EngagedAt, n.StartedAt, n.DoneAt = at(sent), at(eng), at(st), at(dn)
	n.SkippedAt, n.MorningSentAt, n.AnsweredAt = at(sk), at(ms), at(an)
	if errors.Is(err, sql.ErrNoRows) {
		err = ErrNotFound
	}
	return
}

// ClaimNight records an invitation before it is sent. It returns false when
// that night already has one, which is what makes a double text impossible.
func (s *Store) ClaimNight(n pilot.Night) (bool, error) {
	r, err := s.activity.Exec(`INSERT OR IGNORE INTO nights (id,participant_id,date,gentle,sent_at,send_status)
VALUES (?,?,?,?,?,?)`, n.ID, n.ParticipantID, n.Date, n.Gentle, unix(n.SentAt), "sending")
	if err != nil {
		return false, err
	}
	c, _ := r.RowsAffected()
	return c == 1, nil
}

// ClaimMorning marks the follow-up as sent, once.
func (s *Store) ClaimMorning(nightID string, t time.Time) (bool, error) {
	r, err := s.activity.Exec(`UPDATE nights SET morning_sent_at=? WHERE id=? AND morning_sent_at=0`, unix(t), nightID)
	if err != nil {
		return false, err
	}
	c, _ := r.RowsAffected()
	return c == 1, nil
}

func (s *Store) SetNightSend(id, status string) error {
	_, err := s.activity.Exec(`UPDATE nights SET send_status=? WHERE id=?`, status, id)
	return err
}

// SaveNightActivity stores what the participant did. It leaves the delivery
// columns alone, because a delivery report can land at the same moment.
func (s *Store) SaveNightActivity(n pilot.Night) error {
	_, err := s.activity.Exec(`UPDATE nights SET engaged_at=?,path=?,clip=?,started_at=?,done_at=?,skipped_at=?,
phone_down=?,tried=?,felt=?,concern=?,answered_at=? WHERE id=?`, unix(n.EngagedAt), n.Path, n.Clip, unix(n.StartedAt),
		unix(n.DoneAt), unix(n.SkippedAt), n.PhoneDown, n.Tried, n.Felt, n.Concern, unix(n.AnsweredAt), n.ID)
	return err
}

func (s *Store) Night(id string) (pilot.Night, error) {
	return scanN(s.activity.QueryRow(`SELECT `+nCols+` FROM nights WHERE id=?`, id))
}

// Nights returns one participant's nights, oldest first. An empty id returns
// everyone's.
func (s *Store) Nights(pid string) ([]pilot.Night, error) {
	rows, err := s.activity.Query(`SELECT `+nCols+` FROM nights WHERE participant_id=? OR ?='' ORDER BY date`, pid, pid)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []pilot.Night
	for rows.Next() {
		n, err := scanN(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

// ---- link tokens ----

type Token struct {
	ParticipantID, Kind, NightID string
	ExpiresAt                    time.Time
}

func tokHash(t string) string { h := sha256.Sum256([]byte(t)); return hex.EncodeToString(h[:]) }

// NewToken stores only a hash, so a copy of the database opens no links.
func (s *Store) NewToken(t Token) (string, error) {
	raw := NewID()
	_, err := s.activity.Exec(`INSERT INTO tokens VALUES (?,?,?,?,?)`,
		tokHash(raw), t.ParticipantID, t.Kind, t.NightID, unix(t.ExpiresAt))
	return raw, err
}

func (s *Store) Token(raw string, now time.Time) (t Token, err error) {
	var exp int64
	err = s.activity.QueryRow(`SELECT participant_id,kind,night_id,expires_at FROM tokens WHERE hash=?`, tokHash(raw)).
		Scan(&t.ParticipantID, &t.Kind, &t.NightID, &exp)
	t.ExpiresAt = at(exp)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && !now.Before(t.ExpiresAt)) {
		return Token{}, ErrNotFound
	}
	return
}

func (s *Store) DropExpiredTokens(now time.Time) {
	s.activity.Exec(`DELETE FROM tokens WHERE expires_at<?`, unix(now))
}

// ---- messages and counters ----

type Message struct {
	ID, ParticipantID, NightID, Kind, Status, Error string
	At                                              time.Time
}

func (s *Store) AddMessage(m Message) error {
	_, err := s.activity.Exec(`INSERT INTO messages VALUES (?,?,?,?,?,?,?)`,
		m.ID, m.ParticipantID, m.NightID, m.Kind, m.Status, m.Error, unix(m.At))
	return err
}

// UpdateMessage records a delivery result and returns the message. Reports can
// arrive out of order, so a final state is never overwritten.
func (s *Store) UpdateMessage(id, status, errCode string) (m Message, err error) {
	_, err = s.activity.Exec(`UPDATE messages SET status=?, error=? WHERE id=? AND status NOT IN ('delivered','failed')`,
		status, errCode, id)
	if err != nil {
		return
	}
	err = s.activity.QueryRow(`SELECT id,participant_id,night_id,kind,status,error FROM messages WHERE id=?`, id).
		Scan(&m.ID, &m.ParticipantID, &m.NightID, &m.Kind, &m.Status, &m.Error)
	if errors.Is(err, sql.ErrNoRows) {
		err = ErrNotFound
	}
	return
}

type Tally struct {
	A, B, C string
	N       int
}

func (s *Store) MessageTally() ([]Tally, error) {
	return s.tally(`SELECT kind,status,error,COUNT(*) FROM messages GROUP BY 1,2,3 ORDER BY 1,2,3`)
}

func (s *Store) Count(source, event string) {
	s.activity.Exec(`INSERT INTO counts VALUES (?,?,1) ON CONFLICT(source,event) DO UPDATE SET n=n+1`, source, event)
}

func (s *Store) Counts() ([]Tally, error) {
	return s.tally(`SELECT source,event,'',n FROM counts`)
}

func (s *Store) tally(q string) ([]Tally, error) {
	rows, err := s.activity.Query(q)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Tally
	for rows.Next() {
		var t Tally
		if err := rows.Scan(&t.A, &t.B, &t.C, &t.N); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}
