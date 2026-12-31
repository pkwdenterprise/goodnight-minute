// Package store keeps phone numbers and activity apart: two SQLite files, or
// two schemas in Postgres. The contacts side knows phone numbers (encrypted)
// and consent. The activity side knows what happened, under a random ID.
// Neither is useful for contacting or identifying anyone without the other.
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
	"log/slog"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"goodnight/internal/pilot"

	"github.com/lib/pq"
	_ "github.com/mattn/go-sqlite3"
)

var ErrNotFound = errors.New("not found")

// db wraps a connection pool so the same queries run on both databases.
type db struct {
	*sql.DB
	pg bool
}

// q adapts a query: numbered placeholders for Postgres, and the contacts table
// in a schema of its own.
func (d db) q(s string) string {
	if !d.pg {
		return s
	}
	s = strings.NewReplacer("{contacts}", "vault.contacts", "{devices}", "vault.devices", "{people}", "vault.people", "{endpoints}", "vault.endpoints").Replace(s)
	var b strings.Builder
	n := 0
	for _, r := range s {
		if r == '?' {
			n++
			b.WriteString("$" + strconv.Itoa(n))
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

func (d db) Exec(s string, a ...any) (sql.Result, error) { return d.DB.Exec(d.q(plain(d, s)), a...) }
func (d db) Query(s string, a ...any) (*sql.Rows, error) { return d.DB.Query(d.q(plain(d, s)), a...) }
func (d db) QueryRow(s string, a ...any) *sql.Row        { return d.DB.QueryRow(d.q(plain(d, s)), a...) }

func plain(d db, s string) string {
	if d.pg {
		return s
	}
	return strings.NewReplacer("{contacts}", "contacts", "{devices}", "devices", "{people}", "people", "{endpoints}", "endpoints").Replace(s)
}

type Store struct {
	contacts, activity db
	mu                 sync.Mutex
	aead               cipher.AEAD
	hashKey            []byte
}

const contactsSchema = `
CREATE TABLE IF NOT EXISTS {contacts} (
  id TEXT PRIMARY KEY,
  phone_enc BLOB NOT NULL,
  phone_hash TEXT NOT NULL UNIQUE,
  consent_version TEXT NOT NULL,
  sms_consent_at INTEGER NOT NULL,
  morning_consent_at INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE IF NOT EXISTS {devices} (
  participant_id TEXT PRIMARY KEY,
  sub_enc BLOB NOT NULL,
  endpoint_hash TEXT NOT NULL UNIQUE,
  consent_version TEXT NOT NULL,
  consent_at INTEGER NOT NULL,
  morning_consent_at INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE IF NOT EXISTS {endpoints} (
  endpoint_hash TEXT PRIMARY KEY,
  participant_id TEXT NOT NULL,
  sub_enc BLOB NOT NULL,
  consent_version TEXT NOT NULL,
  consent_at INTEGER NOT NULL,
  morning_consent_at INTEGER NOT NULL DEFAULT 0
);
INSERT INTO {endpoints} SELECT endpoint_hash,participant_id,sub_enc,consent_version,consent_at,morning_consent_at FROM {devices} WHERE 1=1 ON CONFLICT DO NOTHING;
DELETE FROM {devices} WHERE endpoint_hash IN (SELECT endpoint_hash FROM {endpoints});
CREATE TABLE IF NOT EXISTS {people} (
  participant_id TEXT PRIMARY KEY,
  name_enc BLOB NOT NULL,
  phone_enc BLOB NOT NULL,
  phone_hash TEXT NOT NULL UNIQUE,
  consent_version TEXT NOT NULL,
  confirmed_at INTEGER NOT NULL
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
CREATE TABLE IF NOT EXISTS seen (participant_id TEXT PRIMARY KEY, at INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS overnight (participant_id TEXT PRIMARY KEY, last_night TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS cleared (participant_id TEXT PRIMARY KEY, at INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS counts (source TEXT, event TEXT, n INTEGER, PRIMARY KEY (source, event));
CREATE TABLE IF NOT EXISTS daily (day TEXT, source TEXT, event TEXT, firsts INTEGER, n INTEGER, PRIMARY KEY (day, source, event));
CREATE TABLE IF NOT EXISTS limits (key_hash TEXT NOT NULL, at INTEGER NOT NULL);
`

func newStore(key []byte) (*Store, error) {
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
	s.aead, err = cipher.NewGCM(block)
	return s, err
}

// Open creates or opens two SQLite files in dir. key is 32 random bytes.
func Open(dir string, key []byte) (*Store, error) {
	s, err := newStore(key)
	if err != nil {
		return nil, err
	}
	open := func(name, schema string) (db, error) {
		// secure_delete overwrites removed rows, so "deleted" means deleted.
		raw, err := sql.Open("sqlite3", "file:"+filepath.Join(dir, name)+
			"?_journal_mode=WAL&_busy_timeout=5000&_synchronous=FULL&_secure_delete=on")
		if err != nil {
			return db{}, err
		}
		raw.SetMaxOpenConns(1)
		d := db{DB: raw}
		_, err = d.Exec(schema)
		return d, err
	}
	if s.contacts, err = open("contacts.db", contactsSchema); err != nil {
		return nil, err
	}
	s.activity, err = open("activity.db", activitySchema)
	return s, err
}

// lockID names the one advisory lock this program takes.
const lockID = 7341902251

// OpenPostgres connects to Postgres and creates the tables if needed.
func OpenPostgres(dsn string, key []byte) (*Store, error) {
	s, err := newStore(key)
	if err != nil {
		return nil, err
	}
	// Neon can also show the address as a psql command. Accept that too.
	dsn = strings.Trim(strings.TrimSpace(strings.TrimPrefix(dsn, "psql")), `"'`)
	u, err := url.Parse(dsn)
	if err != nil || (u.Scheme != "postgres" && u.Scheme != "postgresql") {
		return nil, errors.New("DATABASE_URL must be an address that starts with postgresql://") // never print it: it holds a password
	}
	v := u.Query()
	v.Set("binary_parameters", "yes") // one round trip a query, so a transaction pooler is fine too
	v.Del("channel_binding")          // the driver doesn't know this setting
	u.RawQuery = v.Encode()
	raw, err := sql.Open("postgres", u.String())
	if err != nil {
		return nil, errors.New("can't use DATABASE_URL")
	}
	raw.SetMaxOpenConns(10)
	raw.SetConnMaxIdleTime(time.Minute)
	d := db{raw, true}
	s.contacts, s.activity = d, d
	if err := s.migrate(d); err != nil {
		raw.Close()
		return nil, publicErr(err)
	}
	return s, nil
}

// publicErr logs the full database error and returns one that is safe to show
// on a web page: no host, user or password.
func publicErr(err error) error {
	slog.Error("database", "err", err)
	var pe *pq.Error
	if !errors.As(err, &pe) {
		return errors.New("DATABASE_URL: can't reach the database. Check that the whole address was copied")
	}
	switch pe.Code {
	case "28P01", "28000":
		return errors.New("DATABASE_URL: the database refused the user name or password. Copy the address again with the password shown, not hidden by stars")
	case "3D000":
		return errors.New("DATABASE_URL: that database name doesn't exist")
	}
	return errors.New("DATABASE_URL: the database answered with error " + string(pe.Code))
}

func (s *Store) migrate(d db) error {
	tx, err := d.DB.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// Several copies can start at once; only one creates the tables.
	if _, err := tx.Exec(`SELECT pg_advisory_xact_lock($1)`, lockID); err != nil {
		return err
	}
	ddl := strings.NewReplacer("INTEGER", "BIGINT", "BLOB", "BYTEA").Replace(contactsSchema + activitySchema)
	for _, stmt := range strings.Split("CREATE SCHEMA IF NOT EXISTS vault;"+ddl, ";") {
		if strings.TrimSpace(stmt) == "" {
			continue
		}
		if _, err := tx.Exec(d.q(stmt)); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// Locked runs f while no other copy of the program is inside Locked. Reading a
// participant and writing it back must happen here.
func (s *Store) Locked(f func() error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.activity.pg {
		return f()
	}
	tx, err := s.activity.DB.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback() // releases the lock
	if _, err := tx.Exec(`SELECT pg_advisory_xact_lock($1)`, lockID); err != nil {
		return err
	}
	return f()
}

// Allow counts one use of key and reports whether it is within max uses per
// window. Keys are hashed, because some hold an address or a phone number.
func (s *Store) Allow(key string, max int, per time.Duration, now time.Time) bool {
	h := s.phoneHash("limit:" + key)
	if _, err := s.activity.Exec(`DELETE FROM limits WHERE key_hash=? AND at<=?`, h, now.Add(-per).Unix()); err != nil {
		return false
	}
	var n int
	if err := s.activity.QueryRow(`SELECT COUNT(*) FROM limits WHERE key_hash=?`, h).Scan(&n); err != nil || n >= max {
		return false
	}
	_, err := s.activity.Exec(`INSERT INTO limits VALUES (?,?)`, h, now.Unix())
	return err == nil
}

// Refund takes back one use of key at now, for a try that never happened.
func (s *Store) Refund(key string, now time.Time) {
	s.activity.Exec(`DELETE FROM limits WHERE key_hash=? AND at=?`, s.phoneHash("limit:"+key), now.Unix())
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
	_, err := s.contacts.Exec(`INSERT INTO {contacts} VALUES (?,?,?,?,?,?)`,
		id, enc, s.phoneHash(phone), consentVersion, unix(sms), unix(morning))
	return err
}

func (s *Store) SetMorningConsent(id string, t time.Time) error {
	if _, err := s.contacts.Exec(`UPDATE {contacts} SET morning_consent_at=? WHERE id=?`, unix(t), id); err != nil {
		return err
	}
	_, err := s.contacts.Exec(`UPDATE {endpoints} SET morning_consent_at=? WHERE participant_id=?`, unix(t), id)
	return err
}

func (s *Store) Phone(id string) (string, error) {
	var enc []byte
	err := s.contacts.QueryRow(`SELECT phone_enc FROM {contacts} WHERE id=?`, id).Scan(&enc)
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
	err := s.contacts.QueryRow(`SELECT id FROM {contacts} WHERE phone_hash=?`, s.phoneHash(phone)).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotFound
	}
	return id, err
}

// ---- devices ----

// MaxDevices is how many devices one person can be reminded on.
const MaxDevices = 5

// SetDevice stores where to send one person's notifications. Reaching a device
// is as good as knowing a phone number, so it is kept and encrypted the same
// way. Someone who adds too many loses the oldest.
func (s *Store) SetDevice(id, endpoint string, sub []byte, consentVersion string, consent, morning time.Time) error {
	h := s.phoneHash("device:" + endpoint)
	if _, err := s.contacts.Exec(`DELETE FROM {endpoints} WHERE endpoint_hash=?`, h); err != nil {
		return err
	}
	if _, err := s.contacts.Exec(`INSERT INTO {endpoints} VALUES (?,?,?,?,?,?)`, h, id, s.seal(string(sub), id), consentVersion, unix(consent), unix(morning)); err != nil {
		return err
	}
	_, err := s.contacts.Exec(`DELETE FROM {endpoints} WHERE participant_id=? AND endpoint_hash NOT IN
(SELECT endpoint_hash FROM {endpoints} WHERE participant_id=? ORDER BY consent_at DESC, endpoint_hash LIMIT ?) AND endpoint_hash<>?`, id, id, MaxDevices, h)
	return err
}

// Devices returns the subscriptions of everything this person is reminded on.
func (s *Store) Devices(id string) ([][]byte, error) {
	rows, err := s.contacts.Query(`SELECT sub_enc FROM {endpoints} WHERE participant_id=? ORDER BY consent_at`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out [][]byte
	for rows.Next() {
		var enc []byte
		if err := rows.Scan(&enc); err != nil {
			return nil, err
		}
		v, err := s.unseal(enc, id)
		if err != nil {
			return nil, err
		}
		out = append(out, []byte(v))
	}
	return out, rows.Err()
}

func (s *Store) CountDevices(id string) (n int) {
	s.contacts.QueryRow(`SELECT COUNT(*) FROM {endpoints} WHERE participant_id=?`, id).Scan(&n)
	return
}

func (s *Store) IDByDevice(endpoint string) (string, error) {
	var id string
	err := s.contacts.QueryRow(`SELECT participant_id FROM {endpoints} WHERE endpoint_hash=?`, s.phoneHash("device:"+endpoint)).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotFound
	}
	return id, err
}

// DropEndpoint forgets one device, DropDevice all of someone's.
func (s *Store) DropEndpoint(endpoint string) error {
	_, err := s.contacts.Exec(`DELETE FROM {endpoints} WHERE endpoint_hash=?`, s.phoneHash("device:"+endpoint))
	return err
}

func (s *Store) DropDevice(id string) error {
	_, err := s.contacts.Exec(`DELETE FROM {endpoints} WHERE participant_id=?`, id)
	return err
}

// Merge moves one participant's history to another, then removes the first.
// Where both have the same night, the second one's stays.
func (s *Store) Merge(from, to string) error {
	if _, err := s.activity.Exec(`UPDATE nights SET participant_id=? WHERE participant_id=? AND date NOT IN (SELECT date FROM nights WHERE participant_id=?)`, to, from, to); err != nil {
		return err
	}
	if _, err := s.activity.Exec(`UPDATE messages SET participant_id=? WHERE participant_id=?`, to, from); err != nil {
		return err
	}
	return s.Delete(from)
}

// ---- people ----

// Person is someone who chose to add a name and a confirmed number. It keeps
// their place across devices, and lets us ask how it went. No reminder is ever
// sent to it.
type Person struct {
	Name, Phone string
	Confirmed   time.Time
}

func (s *Store) seal(v, bind string) []byte {
	nonce := make([]byte, s.aead.NonceSize())
	rand.Read(nonce)
	return s.aead.Seal(nonce, nonce, []byte(v), []byte(bind))
}

func (s *Store) unseal(enc []byte, bind string) (string, error) {
	n := s.aead.NonceSize()
	if len(enc) < n {
		return "", errors.New("corrupt record")
	}
	b, err := s.aead.Open(nil, enc[:n], enc[n:], []byte(bind))
	return string(b), err
}

func (s *Store) SetPerson(id string, p Person, consentVersion string) error {
	if _, err := s.contacts.Exec(`DELETE FROM {people} WHERE participant_id=?`, id); err != nil {
		return err
	}
	_, err := s.contacts.Exec(`INSERT INTO {people} VALUES (?,?,?,?,?,?)`, id, s.seal(p.Name, id+"/name"), s.seal(p.Phone, id+"/phone"),
		s.phoneHash("person:"+p.Phone), consentVersion, unix(p.Confirmed))
	return err
}

func (s *Store) People() (map[string]Person, error) {
	rows, err := s.contacts.Query(`SELECT participant_id,name_enc,phone_enc,confirmed_at FROM {people}`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]Person{}
	for rows.Next() {
		var id string
		var name, phone []byte
		var t int64
		if err := rows.Scan(&id, &name, &phone, &t); err != nil {
			return nil, err
		}
		p := Person{Confirmed: at(t)}
		if p.Name, err = s.unseal(name, id+"/name"); err != nil {
			return nil, err
		}
		if p.Phone, err = s.unseal(phone, id+"/phone"); err != nil {
			return nil, err
		}
		out[id] = p
	}
	return out, rows.Err()
}

func (s *Store) HasPerson(id string) bool {
	var n int
	return s.contacts.QueryRow(`SELECT COUNT(*) FROM {people} WHERE participant_id=?`, id).Scan(&n) == nil && n > 0
}

func (s *Store) IDByPerson(phone string) (string, error) {
	var id string
	err := s.contacts.QueryRow(`SELECT participant_id FROM {people} WHERE phone_hash=?`, s.phoneHash("person:"+phone)).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotFound
	}
	return id, err
}

// Sign returns a code only this program can make for v.
func (s *Store) Sign(v string) string { return s.phoneHash("sign:" + v) }

// ---- participants ----

const pCols = `id,created_at,confirmed_at,source,tz,evening,quiet_start,quiet_end,path,ritual,themes,
morning_on,morning,phone_down,baseline,week1,status,pause_until,ignored,eligible_at`

// pSet copies every column of a conflicting insert.
var pSet = func() string {
	var out []string
	for _, c := range strings.Split(strings.ReplaceAll(pCols, "\n", ""), ",")[1:] {
		out = append(out, c+"=excluded."+c)
	}
	return strings.Join(out, ",")
}()

func flag(b bool) int64 {
	if b {
		return 1
	}
	return 0
}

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
	_, err := s.activity.Exec(`INSERT INTO participants (`+pCols+`)
VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?) ON CONFLICT (id) DO UPDATE SET `+pSet,
		p.ID, unix(p.CreatedAt), unix(p.ConfirmedAt), p.Source, p.TZ, p.Evening, p.QuietStart, p.QuietEnd, p.Path, p.Ritual,
		strings.Join(p.Themes, ","), flag(p.MorningOn), p.Morning, p.PhoneDown, p.Baseline, p.Week1, string(p.Status), p.PauseUntil,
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
	if _, err := s.contacts.Exec(`DELETE FROM {contacts} WHERE id=?`, id); err != nil {
		return err
	}
	if err := s.DropDevice(id); err != nil {
		return err
	}
	if _, err := s.contacts.Exec(`DELETE FROM {people} WHERE participant_id=?`, id); err != nil {
		return err
	}
	for _, q := range []string{
		`DELETE FROM tokens WHERE participant_id=?`, `DELETE FROM messages WHERE participant_id=?`, `DELETE FROM seen WHERE participant_id=?`, `DELETE FROM cleared WHERE participant_id=?`, `DELETE FROM overnight WHERE participant_id=?`,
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
	for _, q := range []string{`DELETE FROM {contacts}`, `DELETE FROM {devices}`, `DELETE FROM {endpoints}`, `DELETE FROM {people}`} {
		if _, err := s.contacts.Exec(q); err != nil {
			return err
		}
	}
	for _, q := range []string{`DELETE FROM tokens`, `DELETE FROM limits`,
		`DELETE FROM participants WHERE status='pending'`,
		`UPDATE participants SET ritual='', tz='', status='stopped' WHERE ritual<>'' OR tz<>'' OR status<>'stopped'`} {
		if _, err := s.activity.Exec(q); err != nil {
			return err
		}
	}
	if s.activity.pg {
		return nil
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
	r, err := s.activity.Exec(`INSERT INTO nights (id,participant_id,date,gentle,sent_at,send_status)
VALUES (?,?,?,?,?,?) ON CONFLICT DO NOTHING`, n.ID, n.ParticipantID, n.Date, flag(n.Gentle), unix(n.SentAt), "sending")
	if err != nil {
		return false, err
	}
	c, _ := r.RowsAffected()
	return c == 1, nil
}

// ClaimMorning marks the follow-up as sent, once.
// LastNights returns everyone's most recent night in one query, by participant.
func (s *Store) LastNights() (map[string]pilot.Night, error) {
	rows, err := s.activity.Query(`SELECT ` + nCols + ` FROM nights AS n WHERE date=(SELECT MAX(date) FROM nights WHERE participant_id=n.participant_id)`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]pilot.Night{}
	for rows.Next() {
		n, err := scanN(rows)
		if err != nil {
			return nil, err
		}
		out[n.ParticipantID] = n
	}
	return out, rows.Err()
}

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
	rows, err := s.activity.Query(`SELECT `+nCols+` FROM nights WHERE participant_id=? OR CAST(? AS TEXT)='' ORDER BY date`, pid, pid)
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
	s.activity.Exec(`DELETE FROM limits WHERE at<?`, unix(now.Add(-24*time.Hour)))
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

// MessagesFor returns one participant's latest messages, newest first, leaving
// out any they have cleared.
func (s *Store) MessagesFor(pid string, max int) ([]Message, error) {
	rows, err := s.activity.Query(`SELECT id,participant_id,night_id,kind,status,error,at FROM messages WHERE participant_id=? AND at>COALESCE((SELECT at FROM cleared WHERE participant_id=?),0) ORDER BY at DESC LIMIT ?`, pid, pid, max)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Message
	for rows.Next() {
		var m Message
		var t int64
		if err := rows.Scan(&m.ID, &m.ParticipantID, &m.NightID, &m.Kind, &m.Status, &m.Error, &t); err != nil {
			return nil, err
		}
		m.At = at(t)
		out = append(out, m)
	}
	return out, rows.Err()
}

// Unread counts messages since this participant last looked.
func (s *Store) Unread(pid string) (n int) {
	s.activity.QueryRow(`SELECT COUNT(*) FROM messages WHERE participant_id=? AND kind<>'night' AND at>COALESCE((SELECT at FROM seen WHERE participant_id=?),0)`, pid, pid).Scan(&n)
	return
}

// The overnight card is a silent notification that comes with reminders. A row
// here holds the last night it was sent, or 'off' for people who turned it off.
func (s *Store) Overnight(pid string) bool {
	var v string
	s.activity.QueryRow(`SELECT last_night FROM overnight WHERE participant_id=?`, pid).Scan(&v)
	return v != "off"
}

func (s *Store) SetOvernight(pid string, on bool) error {
	v := "off"
	if on {
		if s.Overnight(pid) {
			return nil
		}
		v = ""
	}
	_, err := s.activity.Exec(`INSERT INTO overnight VALUES (?,?) ON CONFLICT(participant_id) DO UPDATE SET last_night=excluded.last_night`, pid, v)
	return err
}

func (s *Store) ClaimOvernight(pid, date string) (bool, error) {
	r, err := s.activity.Exec(`INSERT INTO overnight VALUES (?,?) ON CONFLICT(participant_id) DO UPDATE SET last_night=excluded.last_night
WHERE overnight.last_night<>excluded.last_night AND overnight.last_night<>'off'`, pid, date)
	if err != nil {
		return false, err
	}
	c, _ := r.RowsAffected()
	return c == 1, nil
}

// Clear empties someone's list. The delivery records stay for the results page.
func (s *Store) Clear(pid string, now time.Time) error {
	_, err := s.activity.Exec(`INSERT INTO cleared VALUES (?,?) ON CONFLICT(participant_id) DO UPDATE SET at=excluded.at`, pid, unix(now))
	return err
}

func (s *Store) SetSeen(pid string, now time.Time) {
	s.activity.Exec(`INSERT INTO seen VALUES (?,?) ON CONFLICT(participant_id) DO UPDATE SET at=excluded.at`, pid, unix(now))
}

type Tally struct {
	A, B, C string
	N       int
}

func (s *Store) MessageTally() ([]Tally, error) {
	return s.tally(`SELECT kind,status,error,COUNT(*) FROM messages GROUP BY 1,2,3 ORDER BY 1,2,3`)
}

func (s *Store) Count(source, event string) {
	s.activity.Exec(`INSERT INTO counts VALUES (?,?,1) ON CONFLICT(source,event) DO UPDATE SET n=counts.n+1`, source, event)
}

// Step is how many devices did one thing on one day. Firsts counts those that
// had never done it before, so adding them up gives different devices.
type Step struct {
	Day, Source, Event string
	Firsts, N          int
}

func (s *Store) CountStep(day, source, event string, first bool) {
	s.activity.Exec(`INSERT INTO daily VALUES (?,?,?,?,1) ON CONFLICT(day,source,event) DO UPDATE SET n=daily.n+1, firsts=daily.firsts+excluded.firsts`,
		day, source, event, flag(first))
}

func (s *Store) Steps() (out []Step, err error) {
	rows, err := s.activity.Query(`SELECT day,source,event,firsts,n FROM daily ORDER BY day DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var x Step
		if err := rows.Scan(&x.Day, &x.Source, &x.Event, &x.Firsts, &x.N); err != nil {
			return nil, err
		}
		out = append(out, x)
	}
	return out, rows.Err()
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
