// Package auth implements one-use pairing, P1363 challenge verification and revocation.
package auth

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"database/sql"
	"encoding/base64"
	"errors"
	"github.com/afq984/noclip/internal/hub"
	"github.com/afq984/noclip/internal/hub/secrets"
	"github.com/afq984/noclip/internal/hub/store"
	"math/big"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"
)

const alphabet = "23456789ABCDEFGHJKMNPQRSTWXYZ"

type Error string

func (e Error) Error() string { return string(e) }

type Device struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	CreatedAt  int64  `json:"createdAt"`
	LastSeenAt int64  `json:"lastSeenAt"`
	Current    bool   `json:"current"`
}
type Auth struct {
	Store    *store.Store
	Secrets  *secrets.Secrets
	mu       sync.Mutex
	secretMu sync.RWMutex
	sockets  map[string]map[string]func()
	rateMu   sync.Mutex
	attempts []time.Time
}

func New(s *store.Store, k *secrets.Secrets) *Auth {
	return &Auth{Store: s, Secrets: k, sockets: map[string]map[string]func(){}}
}
func (a *Auth) mac(code string) []byte {
	key, _ := base64.RawURLEncoding.DecodeString(a.Secrets.HMACKey)
	h := hmac.New(sha256.New, key)
	h.Write([]byte(code))
	return h.Sum(nil)
}
func (a *Auth) Mint(ctx context.Context) (string, error) {
	var b strings.Builder
	for i := 0; i < 8; i++ {
		n, e := rand.Int(rand.Reader, big.NewInt(int64(len(alphabet))))
		if e != nil {
			return "", e
		}
		b.WriteByte(alphabet[n.Int64()])
	}
	code := b.String()
	_, err := a.Store.DB.ExecContext(ctx, "INSERT OR REPLACE INTO pairing VALUES(1,?,?,5)", a.mac(code), time.Now().Add(10*time.Minute).UnixMilli())
	return code, err
}
func normalize(s string) string {
	var b strings.Builder
	for _, r := range strings.ToUpper(s) {
		if strings.ContainsRune(alphabet, r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}
func (a *Auth) Pair(ctx context.Context, code, name, pub, ua string) (Device, error) {
	now := time.Now()
	a.rateMu.Lock()
	var recent []time.Time
	for _, t := range a.attempts {
		if now.Sub(t) < time.Minute {
			recent = append(recent, t)
		}
	}
	if len(recent) >= 10 {
		a.attempts = recent
		a.rateMu.Unlock()
		return Device{}, Error("rate_limited")
	}
	a.attempts = append(recent, now)
	a.rateMu.Unlock()
	code = normalize(code)
	if len(code) != 8 {
		return Device{}, Error("bad_code")
	}
	var d Device
	var refusal error
	err := a.Store.Tx(ctx, func(c *sql.Conn) error {
		var mac []byte
		var expires int64
		var tries int
		e := c.QueryRowContext(ctx, "SELECT code_mac,expires_at,tries_left FROM pairing WHERE id=1").Scan(&mac, &expires, &tries)
		if errors.Is(e, sql.ErrNoRows) || expires <= now.UnixMilli() {
			refusal = Error("expired")
			return nil
		}
		if e != nil {
			return e
		}
		if !hmac.Equal(mac, a.mac(code)) {
			tries--
			if tries <= 0 {
				_, e = c.ExecContext(ctx, "DELETE FROM pairing")
				refusal = Error("exhausted")
			} else {
				_, e = c.ExecContext(ctx, "UPDATE pairing SET tries_left=?", tries)
				refusal = Error("wrong_code")
			}
			return e
		}
		// A valid claim consumes the code even if the public key/name is invalid.
		if _, e = c.ExecContext(ctx, "DELETE FROM pairing"); e != nil {
			return e
		}
		raw, e := base64.RawURLEncoding.DecodeString(pub)
		if e != nil {
			refusal = Error("bad_request")
			return nil
		}
		k, e := x509.ParsePKIXPublicKey(raw)
		p, ok := k.(*ecdsa.PublicKey)
		if e != nil || !ok || p.Curve != elliptic.P256() {
			refusal = Error("bad_request")
			return nil
		}
		name = strings.Map(func(r rune) rune {
			if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || unicode.Is(unicode.Zl, r) || unicode.Is(unicode.Zp, r) {
				return -1
			}
			return r
		}, name)
		name = strings.TrimSpace(name)
		if utf8.RuneCountInString(name) < 1 || utf8.RuneCountInString(name) > 64 {
			refusal = Error("bad_request")
			return nil
		}
		d = Device{ID: hub.ID("dev_", 16), Name: name, CreatedAt: now.UnixMilli(), LastSeenAt: now.UnixMilli()}
		sha := sha256.Sum256(raw)
		ua = string([]rune(ua)[:min(len([]rune(ua)), 160)])
		if _, e = c.ExecContext(ctx, "INSERT INTO devices(id,name,pubkey_spki,pubkey_sha,user_agent,created_at,last_seen_at) VALUES(?,?,?,?,?,?,?)", d.ID, d.Name, raw, sha[:], ua, d.CreatedAt, d.LastSeenAt); e != nil {
			refusal = Error("bad_request")
			return nil
		}
		_, e = c.ExecContext(ctx, "INSERT INTO notify_rules(device_id,updated_at) VALUES(?,?)", d.ID, now.UnixMilli())
		return e
	})
	if err != nil {
		return Device{}, err
	}
	return d, refusal
}
func Message(hubID, origin, nonce, device string) []byte {
	return []byte("hub-ws-auth-v1\n" + hubID + "\n" + origin + "\n" + nonce + "\n" + device)
}

// Register verifies and registers under the same mutex used by Revoke. closeFn
// must not call back into Auth. unregister is safe to call more than once.
func (a *Auth) Register(ctx context.Context, id, origin, nonce, sig string, closeFn func()) (Device, func(), error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	var d Device
	var raw []byte
	var revoked sql.NullInt64
	e := a.Store.DB.QueryRowContext(ctx, "SELECT id,name,pubkey_spki,created_at,last_seen_at,revoked_at FROM devices WHERE id=?", id).Scan(&d.ID, &d.Name, &raw, &d.CreatedAt, &d.LastSeenAt, &revoked)
	if e != nil {
		return d, nil, Error("unauthorized")
	}
	if revoked.Valid {
		return d, nil, Error("revoked")
	}
	k, e := x509.ParsePKIXPublicKey(raw)
	p, ok := k.(*ecdsa.PublicKey)
	b, e2 := base64.RawURLEncoding.DecodeString(sig)
	sha := sha256.Sum256(Message(a.Secrets.HubID, origin, nonce, id))
	if e != nil || e2 != nil || !ok || len(b) != 64 || !ecdsa.Verify(p, sha[:], new(big.Int).SetBytes(b[:32]), new(big.Int).SetBytes(b[32:])) {
		return d, nil, Error("unauthorized")
	}
	token := hub.ID("", 10)
	if a.sockets[id] == nil {
		a.sockets[id] = map[string]func(){}
	}
	a.sockets[id][token] = closeFn
	_, e = a.Store.DB.ExecContext(ctx, "UPDATE devices SET last_seen_at=? WHERE id=? AND last_seen_at<?", time.Now().UnixMilli(), id, time.Now().Add(-5*time.Minute).UnixMilli())
	if e != nil {
		delete(a.sockets[id], token)
		return d, nil, e
	}
	return d, func() { a.mu.Lock(); delete(a.sockets[id], token); a.mu.Unlock() }, nil
}
func (a *Auth) Revoke(ctx context.Context, id string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	err := a.Store.Tx(ctx, func(c *sql.Conn) error {
		r, e := c.ExecContext(ctx, "UPDATE devices SET revoked_at=COALESCE(revoked_at,?) WHERE id=?", time.Now().UnixMilli(), id)
		if e != nil {
			return e
		}
		n, _ := r.RowsAffected()
		if n == 0 {
			return Error("not_found")
		}
		_, e = c.ExecContext(ctx, "DELETE FROM push_subscriptions WHERE device_id=?", id)
		return e
	})
	if err != nil {
		return err
	}
	for _, closeFn := range a.sockets[id] {
		closeFn()
	}
	delete(a.sockets, id)
	return nil
}
func (a *Auth) Devices(ctx context.Context, current string) ([]Device, error) {
	rows, e := a.Store.DB.QueryContext(ctx, "SELECT id,name,created_at,last_seen_at FROM devices WHERE revoked_at IS NULL ORDER BY created_at,id")
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	out := []Device{}
	for rows.Next() {
		var d Device
		if e = rows.Scan(&d.ID, &d.Name, &d.CreatedAt, &d.LastSeenAt); e != nil {
			return nil, e
		}
		d.Current = d.ID == current
		out = append(out, d)
	}
	return out, rows.Err()
}

func (a *Auth) Info() secrets.Secrets {
	a.secretMu.RLock()
	defer a.secretMu.RUnlock()
	return *a.Secrets
}
func (a *Auth) SetVAPID(key secrets.VAPID) {
	a.secretMu.Lock()
	a.Secrets.VAPID = key
	a.secretMu.Unlock()
}
