package webpush

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"github.com/afq984/noclip/internal/hub/secrets"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func b64(s string) []byte {
	b, e := base64.RawURLEncoding.DecodeString(s)
	if e != nil {
		panic(e)
	}
	return b
}

// RFC 8291 §5 / Appendix A: https://www.rfc-editor.org/rfc/rfc8291#appendix-A
func TestAppendixAVector(t *testing.T) {
	key, e := ecdh.P256().NewPrivateKey(b64("yfWPiYE-n46HLnH0KqZOF1fJJU3MYrct3AELtAQ-oRw"))
	if e != nil {
		t.Fatal(e)
	}
	pub := b64("BCVxsr7N_eNgVRqvHtD0zTZsEc6-VV-JvLexhqUzORcxaOzi6-AYWXvTBHm4bjyPjs7Vd8pZGH6SRpkNtoIAiw4")
	actual, e := encrypt(pub, b64("BTBZMqHH6r4Tts7J_aSIgg"), []byte("When I grow up, I want to be a watermelon"), key, b64("DGv6ra1nlYgDCS1FRnbzlw"))
	if e != nil {
		t.Fatal(e)
	}
	want := "DGv6ra1nlYgDCS1FRnbzlwAAEABBBP4z9KsN6nGRTbVYI_c7VJSPQTBtkgcy27mlmlMoZIIgDll6e3vCYLocInmYWAmS6TlzAC8wEqKK6PBru3jl7A_yl95bQpu6cVPTpK4Mqgkf1CXztLVBSt2Ks3oZwbuwXPXLWyouBWLVWGNWQexSgSxsj_Qulcy4a-fN"
	if enc(actual) != want {
		t.Fatalf("vector mismatch: %s", enc(actual))
	}
}
func decrypt(t *testing.T, key *ecdh.PrivateKey, auth, body []byte) map[string]any {
	t.Helper()
	if len(body) < 103 {
		t.Fatal("short encrypted body")
	}
	pub, e := ecdh.P256().NewPublicKey(body[21:86])
	if e != nil {
		t.Fatal(e)
	}
	shared, _ := key.ECDH(pub)
	info := append(append([]byte("WebPush: info\x00"), key.PublicKey().Bytes()...), pub.Bytes()...)
	ikm, _ := hkdf.Key(sha256.New, shared, auth, string(info), 32)
	cek, _ := hkdf.Key(sha256.New, ikm, body[:16], "Content-Encoding: aes128gcm\x00", 16)
	nonce, _ := hkdf.Key(sha256.New, ikm, body[:16], "Content-Encoding: nonce\x00", 12)
	block, _ := aes.NewCipher(cek)
	gcm, _ := cipher.NewGCM(block)
	plain, e := gcm.Open(nil, nonce, body[86:], nil)
	if e != nil {
		t.Fatal(e)
	}
	if plain[len(plain)-1] != 2 {
		t.Fatal("invalid delimiter")
	}
	var payload map[string]any
	if e = json.Unmarshal(plain[:len(plain)-1], &payload); e != nil {
		t.Fatal(e)
	}
	return payload
}
func TestFakeServiceVAPIDEncryptionAndResponsePolicies(t *testing.T) {
	for _, first := range []int{201, 404, 410, 413, 429, 500, 400} {
		t.Run(http.StatusText(first), func(t *testing.T) {
			receiver, _ := ecdh.P256().GenerateKey(rand.Reader)
			auth := make([]byte, 16)
			rand.Read(auth)
			key, _ := secrets.Key()
			var calls atomic.Int32
			var slept atomic.Int32
			var server *httptest.Server
			server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				call := calls.Add(1)
				if r.Header.Get("Content-Encoding") != "aes128gcm" || r.Header.Get("TTL") != "21600" || r.Header.Get("Urgency") != "high" || len(r.Header.Get("Topic")) != 24 {
					t.Error("bad push headers")
				}
				authorization := r.Header.Get("Authorization")
				parts := strings.Split(strings.TrimPrefix(authorization, "vapid t="), ", k=")
				if len(parts) != 2 || parts[1] != key.Pub {
					t.Error("bad VAPID header")
					w.WriteHeader(400)
					return
				}
				jwt := strings.Split(parts[0], ".")
				var claims map[string]any
				json.Unmarshal(b64(jwt[1]), &claims)
				if claims["aud"] != server.URL || claims["sub"] != "mailto:operator@example.com" {
					t.Error("bad JWT claims", claims)
				}
				point := b64(key.Pub)
				x, y := elliptic.Unmarshal(elliptic.P256(), point)
				pub := &ecdsa.PublicKey{Curve: elliptic.P256(), X: x, Y: y}
				hash := sha256.Sum256([]byte(jwt[0] + "." + jwt[1]))
				sig := b64(jwt[2])
				if !ecdsa.Verify(pub, hash[:], new(big.Int).SetBytes(sig[:32]), new(big.Int).SetBytes(sig[32:])) {
					t.Error("bad JWT signature")
				}
				body, _ := io.ReadAll(r.Body)
				payload := decrypt(t, receiver, auth, body)
				if payload["body"] != "private push text" {
					t.Error("payload corrupted")
				}
				if first == 413 && call == 2 {
					if _, ok := payload["ask"]; ok {
						t.Error("413 retry kept ask")
					}
				}
				if call == 1 {
					w.Header().Set("Retry-After", "999")
					w.WriteHeader(first)
				} else {
					w.WriteHeader(201)
				}
			}))
			defer server.Close()
			sender := &Sender{Key: key, Subject: "mailto:operator@example.com", Client: server.Client(), Wait: func(_ context.Context, d time.Duration) error {
				slept.Add(1)
				if d != 2*time.Minute {
					t.Error("retry delay not capped")
				}
				return nil
			}}
			result := sender.Send(context.Background(), Subscription{Endpoint: server.URL + "/push", Public: receiver.PublicKey().Bytes(), Auth: auth}, map[string]any{"body": "private push text", "ask": map[string]string{"title": "secret"}}, Topic("local", "t1"), false)
			want := int32(1)
			status := first
			if first == 413 || first == 429 || first == 500 {
				want = 2
				status = 201
			}
			if result.Err != nil || result.Status != status || calls.Load() != want {
				t.Fatal(result, calls.Load())
			}
			if (first == 429 || first == 500) && slept.Load() != 1 {
				t.Fatal("no retry delay")
			}
		})
	}
}
