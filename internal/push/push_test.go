package push

import (
	"context"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/rand"
	"crypto/sha256"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func dec(t *testing.T, s string) []byte {
	b, err := b64.DecodeString(s)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// The worked example from RFC 8291, appendix A.
func TestPublishedExample(t *testing.T) {
	eph, err := ecdh.P256().NewPrivateKey(dec(t, "yfWPiYE-n46HLnH0KqZOF1fJJU3MYrct3AELtAQ-oRw"))
	if err != nil {
		t.Fatal(err)
	}
	ua, err := ecdh.P256().NewPublicKey(dec(t, "BCVxsr7N_eNgVRqvHtD0zTZsEc6-VV-JvLexhqUzORcxaOzi6-AYWXvTBHm4bjyPjs7Vd8pZGH6SRpkNtoIAiw4"))
	if err != nil {
		t.Fatal(err)
	}
	got, err := seal([]byte("When I grow up, I want to be a watermelon"), ua, dec(t, "BTBZMqHH6r4Tts7J_aSIgg"), eph, dec(t, "DGv6ra1nlYgDCS1FRnbzlw"))
	if err != nil {
		t.Fatal(err)
	}
	want := "DGv6ra1nlYgDCS1FRnbzlwAAEABBBP4z9KsN6nGRTbVYI_c7VJSPQTBtkgcy27mlmlMoZIIgDll6e3vCYLocInmYWAmS6TlzAC8wEqKK6PBru3jl7A_yl95bQpu6cVPTpK4Mqgkf1CXztLVBSt2Ks3oZwbuwXPXLWyouBWLVWGNWQexSgSxsj_Qulcy4a-fN"
	if b64.EncodeToString(got) != want {
		t.Fatal(b64.EncodeToString(got))
	}
}

func testSub() (s Subscription) {
	k, _ := ecdh.P256().GenerateKey(rand.Reader)
	s.Endpoint = "https://fcm.googleapis.com/fcm/send/abc"
	s.Keys.P256dh, s.Keys.Auth = b64.EncodeToString(k.PublicKey().Bytes()), b64.EncodeToString(make([]byte, 16))
	return
}

func TestSend(t *testing.T) {
	s, err := New([]byte("k"), "a@b.co")
	if err != nil {
		t.Fatal(err)
	}
	code := 201
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		tok := strings.TrimPrefix(strings.Split(r.Header.Get("Authorization"), ",")[0], "vapid t=")
		p := strings.Split(tok, ".")
		h, sig := sha256.Sum256([]byte(p[0]+"."+p[1])), dec(t, p[2])
		if !ecdsa.Verify(&s.key.PublicKey, h[:], new(big.Int).SetBytes(sig[:32]), new(big.Int).SetBytes(sig[32:])) {
			t.Error("signature")
		}
		if c := string(dec(t, p[1])); !strings.Contains(c, `"aud":"https://fcm.googleapis.com"`) || !strings.Contains(c, "mailto:a@b.co") {
			t.Error(c)
		}
		if len(b) < 100 || r.Header.Get("Content-Encoding") != "aes128gcm" || r.Header.Get("TTL") != "1800" {
			t.Error("request")
		}
		w.WriteHeader(code)
	}))
	defer srv.Close()
	s.base = srv.URL
	for c, want := range map[int]error{201: nil, 410: ErrGone, 404: ErrGone, 503: ErrUnknown} {
		code = c
		if err := s.Send(context.Background(), testSub(), Message{Title: "Hi"}); err != want {
			t.Error(c, err)
		}
	}
	again, _ := New([]byte("k"), "a@b.co")
	if again.Public != s.Public {
		t.Error("key is not stable")
	}
}

func TestOnlyKnownPushServices(t *testing.T) {
	ok := testSub()
	if err := ok.Check(); err != nil {
		t.Fatal(err)
	}
	for _, e := range []string{"http://fcm.googleapis.com/x", "https://127.0.0.1/x", "https://evil.example/x",
		"https://fcm.googleapis.com.evil.example/x", "https://evilpush.apple.com.example/x", "https://a@fcm.googleapis.com/x", "https://fcm.googleapis.com:8443/x"} {
		s := ok
		s.Endpoint = e
		if s.Check() == nil {
			t.Error("accepted", e)
		}
	}
	ok.Endpoint = "https://web.push.apple.com/abc"
	if err := ok.Check(); err != nil {
		t.Error(err)
	}
}
