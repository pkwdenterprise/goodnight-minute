// Package push sends Web Push notifications using only the standard library:
// message encryption (RFC 8291) and sender identification (VAPID, RFC 8292).
package push

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

var b64 = base64.RawURLEncoding

// Subscription is what a browser returns from pushManager.subscribe.
type Subscription struct {
	Endpoint string `json:"endpoint"`
	Keys     struct {
		P256dh string `json:"p256dh"`
		Auth   string `json:"auth"`
	} `json:"keys"`
}

// The push services of the browsers we support. Endpoints come from the
// visitor, so anything else is refused: otherwise the server could be made to
// send requests to addresses of someone else's choosing.
var services = []string{".push.apple.com", "fcm.googleapis.com", ".push.services.mozilla.com", ".notify.windows.com"}

func (s Subscription) Check() error {
	u, err := url.Parse(s.Endpoint)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Port() != "" || len(s.Endpoint) > 1024 {
		return errors.New("bad endpoint")
	}
	ok := false
	for _, h := range services {
		ok = ok || u.Hostname() == h || (h[0] == '.' && strings.HasSuffix(u.Hostname(), h))
	}
	if !ok {
		return errors.New("unknown push service")
	}
	_, _, err = s.keys()
	return err
}

func (s Subscription) keys() (*ecdh.PublicKey, []byte, error) {
	p, err := b64.DecodeString(strings.TrimRight(s.Keys.P256dh, "="))
	if err != nil {
		return nil, nil, errors.New("bad key")
	}
	pub, err := ecdh.P256().NewPublicKey(p)
	if err != nil {
		return nil, nil, errors.New("bad key")
	}
	auth, err := b64.DecodeString(strings.TrimRight(s.Keys.Auth, "="))
	if err != nil || len(auth) != 16 {
		return nil, nil, errors.New("bad auth secret")
	}
	return pub, auth, nil
}

// ErrGone means the person removed the app or turned notifications off.
var ErrGone = errors.New("subscription is gone")

// ErrUnknown means the message may or may not have been accepted.
var ErrUnknown = errors.New("push outcome unknown")

type Message struct {
	Title, Body, URL string
	// ID is also the notification's tag. It must differ every time: a phone
	// that still shows one with the same tag swaps it silently, with no alert.
	ID     string
	Silent bool          // no sound or buzz
	TTL    time.Duration // how long a phone that is off may take; 30 minutes if zero
}

type Sender struct {
	key     *ecdsa.PrivateKey
	Public  string // for the browser, base64url
	contact string
	Client  *http.Client
	base    string // tests only: replaces the push service's address
}

// New derives the sender's key pair from the data key, so there is one secret
// to look after. Changing the data key orphans every subscription, but it also
// makes them unreadable, so nothing is lost twice.
func New(dataKey []byte, contactEmail string) (*Sender, error) {
	for i := byte(0); i < 8; i++ { // a random scalar is valid almost every time
		m := hmac.New(sha256.New, dataKey)
		m.Write([]byte{'v', 'a', 'p', 'i', 'd', i})
		if k, err := ecdsa.ParseRawPrivateKey(elliptic.P256(), m.Sum(nil)); err == nil {
			pub, err := k.PublicKey.Bytes()
			if err != nil {
				return nil, err
			}
			return &Sender{key: k, Public: b64.EncodeToString(pub), contact: "mailto:" + contactEmail,
				Client: &http.Client{Timeout: 15 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}, nil
		}
	}
	return nil, errors.New("no usable push key")
}

func (s *Sender) Send(ctx context.Context, sub Subscription, m Message) error {
	if err := sub.Check(); err != nil {
		return err
	}
	// Newer iPhones show this format by themselves, and "mutable" makes them wake
	// the service worker too, so it can report back. Everywhere else the service
	// worker reads the same fields and shows it.
	body, err := json.Marshal(map[string]any{"web_push": 8030, "mutable": true, "notification": map[string]any{
		"title": m.Title, "body": m.Body, "navigate": m.URL, "tag": m.ID, "silent": m.Silent, "lang": "en-US"}})
	if err != nil {
		return err
	}
	pub, auth, _ := sub.keys()
	eph, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		return err
	}
	salt := make([]byte, 16)
	rand.Read(salt)
	sealed, err := seal(body, pub, auth, eph, salt)
	if err != nil {
		return err
	}
	u, _ := url.Parse(sub.Endpoint)
	jwt, err := s.token(u.Scheme+"://"+u.Host, time.Now())
	if err != nil {
		return err
	}
	to := sub.Endpoint
	if s.base != "" {
		to = s.base + u.Path
	}
	req, err := http.NewRequestWithContext(ctx, "POST", to, bytes.NewReader(sealed))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "vapid t="+jwt+", k="+s.Public)
	req.Header.Set("Content-Encoding", "aes128gcm")
	req.Header.Set("Content-Type", "application/octet-stream")
	ttl := m.TTL
	if ttl == 0 {
		ttl = 30 * time.Minute // a phone that is off should not buzz at 3 AM
	}
	req.Header.Set("TTL", strconv.Itoa(int(ttl.Seconds())))
	req.Header.Set("Urgency", "high")
	res, err := s.Client.Do(req)
	if err != nil {
		return ErrUnknown
	}
	defer res.Body.Close()
	io.Copy(io.Discard, io.LimitReader(res.Body, 4096))
	switch {
	case res.StatusCode < 300:
		return nil
	case res.StatusCode == 404 || res.StatusCode == 410:
		return ErrGone
	case res.StatusCode >= 500:
		return ErrUnknown
	}
	return fmt.Errorf("push %d", res.StatusCode)
}

// seal encrypts one message for one browser (RFC 8291, one aes128gcm record).
func seal(plain []byte, ua *ecdh.PublicKey, auth []byte, eph *ecdh.PrivateKey, salt []byte) ([]byte, error) {
	shared, err := eph.ECDH(ua)
	if err != nil {
		return nil, err
	}
	as := eph.PublicKey().Bytes()
	ikm, err := hkdf.Key(sha256.New, shared, auth, "WebPush: info\x00"+string(ua.Bytes())+string(as), 32)
	if err != nil {
		return nil, err
	}
	cek, err := hkdf.Key(sha256.New, ikm, salt, "Content-Encoding: aes128gcm\x00", 16)
	if err != nil {
		return nil, err
	}
	nonce, err := hkdf.Key(sha256.New, ikm, salt, "Content-Encoding: nonce\x00", 12)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(cek)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	out := append([]byte(nil), salt...)
	out = binary.BigEndian.AppendUint32(out, 4096)
	out = append(out, byte(len(as)))
	out = append(out, as...)
	return gcm.Seal(out, nonce, append(append([]byte(nil), plain...), 2), nil), nil
}

// token signs who we are for one push service, valid for twelve hours.
func (s *Sender) token(audience string, now time.Time) (string, error) {
	claims, err := json.Marshal(map[string]any{"aud": audience, "exp": now.Add(12 * time.Hour).Unix(), "sub": s.contact})
	if err != nil {
		return "", err
	}
	head := b64.EncodeToString([]byte(`{"typ":"JWT","alg":"ES256"}`)) + "." + b64.EncodeToString(claims)
	h := sha256.Sum256([]byte(head))
	r, sg, err := ecdsa.Sign(rand.Reader, s.key, h[:])
	if err != nil {
		return "", err
	}
	sig := make([]byte, 64)
	r.FillBytes(sig[:32])
	sg.FillBytes(sig[32:])
	return head + "." + b64.EncodeToString(sig), nil
}
