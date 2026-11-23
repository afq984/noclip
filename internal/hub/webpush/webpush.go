// Package webpush implements RFC 8291 encryption and RFC 8292 authentication.
package webpush

import (
	"bytes"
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
	"encoding/binary"
	"encoding/json"
	"errors"
	"github.com/afq984/noclip/internal/hub/secrets"
	"io"
	"math/big"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

func enc(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }
func Encrypt(pub, auth, plain []byte) ([]byte, error) {
	key, e := ecdh.P256().GenerateKey(rand.Reader)
	if e != nil {
		return nil, e
	}
	salt := make([]byte, 16)
	if _, e = rand.Read(salt); e != nil {
		return nil, e
	}
	return encrypt(pub, auth, plain, key, salt)
}
func encrypt(pub, auth, plain []byte, key *ecdh.PrivateKey, salt []byte) ([]byte, error) {
	if len(auth) != 16 || len(salt) != 16 || len(plain) > 3800 {
		return nil, errors.New("invalid push key or payload size")
	}
	p, e := ecdh.P256().NewPublicKey(pub)
	if e != nil {
		return nil, e
	}
	shared, e := key.ECDH(p)
	if e != nil {
		return nil, e
	}
	info := append(append([]byte("WebPush: info\x00"), pub...), key.PublicKey().Bytes()...)
	ikm, e := hkdf.Key(sha256.New, shared, auth, string(info), 32)
	if e != nil {
		return nil, e
	}
	cek, e := hkdf.Key(sha256.New, ikm, salt, "Content-Encoding: aes128gcm\x00", 16)
	if e != nil {
		return nil, e
	}
	nonce, e := hkdf.Key(sha256.New, ikm, salt, "Content-Encoding: nonce\x00", 12)
	if e != nil {
		return nil, e
	}
	block, e := aes.NewCipher(cek)
	if e != nil {
		return nil, e
	}
	gcm, e := cipher.NewGCM(block)
	if e != nil {
		return nil, e
	}
	out := append([]byte{}, salt...)
	out = binary.BigEndian.AppendUint32(out, 4096)
	out = append(out, 65)
	out = append(out, key.PublicKey().Bytes()...)
	return gcm.Seal(out, nonce, append(append([]byte{}, plain...), 2), nil), nil
}

type token struct {
	header string
	until  time.Time
}
type Sender struct {
	Key     secrets.VAPID
	Subject string
	Client  *http.Client
	mu      sync.Mutex
	tokens  map[string]token
	Wait    func(context.Context, time.Duration) error
}

func (s *Sender) authorization(origin string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if t := s.tokens[origin]; time.Now().Before(t.until) {
		return t.header, nil
	}
	d, e := base64.RawURLEncoding.DecodeString(s.Key.D)
	if e != nil {
		return "", e
	}
	k, e := ecdh.P256().NewPrivateKey(d)
	if e != nil {
		return "", e
	}
	x, y := elliptic.Unmarshal(elliptic.P256(), k.PublicKey().Bytes())
	priv := &ecdsa.PrivateKey{PublicKey: ecdsa.PublicKey{Curve: elliptic.P256(), X: x, Y: y}, D: new(big.Int).SetBytes(d)}
	sub, e := url.Parse(s.Subject)
	if e != nil || ((sub.Scheme != "mailto" || sub.Opaque == "") && (sub.Scheme != "https" || sub.Host == "")) {
		return "", errors.New("push_subject must be mailto: or https:")
	}
	b, _ := json.Marshal(map[string]any{"aud": origin, "exp": time.Now().Add(12 * time.Hour).Unix(), "sub": s.Subject})
	jwt := enc([]byte(`{"typ":"JWT","alg":"ES256"}`)) + "." + enc(b)
	h := sha256.Sum256([]byte(jwt))
	r, t, e := ecdsa.Sign(rand.Reader, priv, h[:])
	if e != nil {
		return "", e
	}
	sig := append(r.FillBytes(make([]byte, 32)), t.FillBytes(make([]byte, 32))...)
	header := "vapid t=" + jwt + "." + enc(sig) + ", k=" + s.Key.Pub
	if s.tokens == nil {
		s.tokens = map[string]token{}
	}
	s.tokens[origin] = token{header, time.Now().Add(11 * time.Hour)}
	return header, nil
}
func Origin(endpoint string) (string, error) {
	u, e := url.Parse(endpoint)
	if e != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.Fragment != "" {
		return "", errors.New("push endpoint must be an https URL")
	}
	return u.Scheme + "://" + u.Host, nil
}
func Topic(m, term string) string {
	h := sha256.Sum256([]byte("agent:" + m + ":" + term))
	return enc(h[:])[:24]
}

type Subscription struct {
	Endpoint, Device string
	Public, Auth     []byte
}
type Result struct {
	Status int
	Err    error
}

// Send retries throttles and transient server failures once. Redirects are
// forbidden: neither subscription authentication nor VAPID follows another host.
func (s *Sender) Send(ctx context.Context, sub Subscription, payload map[string]any, topic string, finished bool) Result {
	origin, e := Origin(sub.Endpoint)
	if e != nil {
		return Result{Err: e}
	}
	authorization, e := s.authorization(origin)
	if e != nil {
		return Result{Err: e}
	}
	client := s.Client
	if client == nil {
		client = &http.Client{Timeout: 15 * time.Second}
	}
	copyClient := *client
	copyClient.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	retry, shrunk := false, false
	for {
		plain, e := json.Marshal(payload)
		if e != nil {
			return Result{Err: e}
		}
		if len(plain) > 3800 {
			delete(payload, "ask")
			payload["askDropped"] = true
			plain, e = json.Marshal(payload)
			if e != nil || len(plain) > 3800 {
				return Result{Err: errors.New("push payload exceeds 3800 bytes")}
			}
		}
		body, e := Encrypt(sub.Public, sub.Auth, plain)
		if e != nil {
			return Result{Err: e}
		}
		req, e := http.NewRequestWithContext(ctx, "POST", sub.Endpoint, bytes.NewReader(body))
		if e != nil {
			return Result{Err: e}
		}
		req.Header.Set("Authorization", authorization)
		req.Header.Set("Content-Encoding", "aes128gcm")
		req.Header.Set("Content-Type", "application/octet-stream")
		req.Header.Set("TTL", "21600")
		req.Header.Set("Urgency", "high")
		if finished {
			req.Header.Set("TTL", "3600")
			req.Header.Set("Urgency", "normal")
		}
		req.Header.Set("Topic", topic)
		resp, e := copyClient.Do(req)
		if e != nil {
			return Result{Err: e}
		}
		io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		resp.Body.Close()
		status := resp.StatusCode
		if status == 413 && !shrunk {
			delete(payload, "ask")
			payload["askDropped"] = true
			shrunk = true
			continue
		}
		if (status == 429 || status >= 500) && !retry {
			retry = true
			delay := 30 * time.Second
			if n, e := strconv.Atoi(resp.Header.Get("Retry-After")); e == nil {
				delay = time.Duration(n) * time.Second
			} else if at, e := http.ParseTime(resp.Header.Get("Retry-After")); e == nil {
				delay = time.Until(at)
			}
			delay = max(time.Duration(0), min(delay, 2*time.Minute))
			if s.Wait != nil {
				e = s.Wait(ctx, delay)
			} else {
				timer := time.NewTimer(delay)
				select {
				case <-ctx.Done():
					e = ctx.Err()
				case <-timer.C:
				}
				timer.Stop()
			}
			if e != nil {
				return Result{Status: status, Err: e}
			}
			continue
		}
		return Result{Status: status}
	}
}

// CompactAsk limits the rich notification card independently from the payload.
func CompactAsk(v any) json.RawMessage {
	b, _ := json.Marshal(v)
	var m map[string]any
	if json.Unmarshal(b, &m) != nil || m == nil {
		return nil
	}
	for _, k := range []string{"input", "questions", "more", "hold"} {
		delete(m, k)
	}
	b, _ = json.Marshal(m)
	for _, k := range []string{"subject", "question", "title"} {
		if s, ok := m[k].(string); ok {
			for len(b) > 2048 && len(s) > 0 {
				r := []rune(s)
				s = string(r[:len(r)/2])
				m[k] = strings.TrimSpace(s) + "…"
				b, _ = json.Marshal(m)
			}
		}
	}
	if len(b) > 2048 {
		return nil
	}
	return b
}

func (s *Sender) SnapshotKey() secrets.VAPID { s.mu.Lock(); defer s.mu.Unlock(); return s.Key }
func (s *Sender) ReplaceKey(key secrets.VAPID) {
	s.mu.Lock()
	s.Key = key
	s.tokens = nil
	s.mu.Unlock()
}
