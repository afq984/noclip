package auth_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"github.com/afq984/noclip/internal/hub/auth"
	"github.com/afq984/noclip/internal/hub/hubtest"
	"sync"
	"sync/atomic"
	"testing"
)

func TestPairTriesReplayAndSignatureBindings(t *testing.T) {
	s := hubtest.Store(t)
	a := hubtest.Auth(t, s)
	ctx := context.Background()
	a.Mint(ctx)
	if _, e := a.Pair(ctx, "x", "x", "bad", ""); e == nil || e.Error() != "bad_code" {
		t.Fatal(e)
	}
	for i := 0; i < 5; i++ {
		_, e := a.Pair(ctx, "22222222", "x", "bad", "")
		want := "wrong_code"
		if i == 4 {
			want = "exhausted"
		}
		if e == nil || e.Error() != want {
			t.Fatalf("try %d: %v", i, e)
		}
	}
	var n int
	s.DB.QueryRow("SELECT COUNT(*) FROM pairing").Scan(&n)
	if n != 0 {
		t.Fatal("exhausted code retained")
	}
	// Use a separate auth instance to reset the global rate limiter.
	a = hubtest.Auth(t, s)
	d, k := hubtest.Pair(t, a, "Phone\u2028\u0000")
	if d.Name != "Phone" {
		t.Fatal(d.Name)
	}
	h := sha256.Sum256(auth.Message(a.Secrets.HubID, "https://hub.test", "nonce", d.ID))
	r, v, e := ecdsa.Sign(rand.Reader, k, h[:])
	if e != nil {
		t.Fatal(e)
	}
	sig := base64.RawURLEncoding.EncodeToString(append(r.FillBytes(make([]byte, 32)), v.FillBytes(make([]byte, 32))...))
	var closed atomic.Int32
	_, unreg, e := a.Register(ctx, d.ID, "https://hub.test", "nonce", sig, func() { closed.Add(1) })
	if e != nil {
		t.Fatal(e)
	}
	defer unreg()
	for _, test := range []struct{ origin, nonce, sig string }{{"https://evil.test", "nonce", sig}, {"https://hub.test", "other", sig}, {"https://hub.test", "nonce", base64.RawURLEncoding.EncodeToString([]byte("DER"))}} {
		if _, _, e = a.Register(ctx, d.ID, test.origin, test.nonce, test.sig, func() {}); e == nil {
			t.Fatal("bad binding accepted")
		}
	}
	if e = a.Revoke(ctx, d.ID); e != nil {
		t.Fatal(e)
	}
	if closed.Load() != 1 {
		t.Fatal("socket not closed")
	}
	if _, _, e = a.Register(ctx, d.ID, "https://hub.test", "nonce", sig, func() {}); e == nil || e.Error() != "revoked" {
		t.Fatal(e)
	}
}
func TestRegisterRevokeRace(t *testing.T) {
	s := hubtest.Store(t)
	a := hubtest.Auth(t, s)
	d, k := hubtest.Pair(t, a, "race")
	ctx := context.Background()
	h := sha256.Sum256(auth.Message(a.Secrets.HubID, "https://hub.test", "n", d.ID))
	r, v, _ := ecdsa.Sign(rand.Reader, k, h[:])
	sig := base64.RawURLEncoding.EncodeToString(append(r.FillBytes(make([]byte, 32)), v.FillBytes(make([]byte, 32))...))
	var wg sync.WaitGroup
	var live atomic.Int32
	for i := 0; i < 30; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, unreg, e := a.Register(ctx, d.ID, "https://hub.test", "n", sig, func() { live.Add(-1) })
			if e == nil {
				_ = unreg
				live.Add(1)
			}
		}()
	}
	wg.Add(1)
	go func() { defer wg.Done(); a.Revoke(ctx, d.ID) }()
	wg.Wait()
	if live.Load() != 0 {
		t.Fatal("registration escaped revocation", live.Load())
	}
}
