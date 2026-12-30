// Package hubtest contains isolated test fixtures.
package hubtest

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"github.com/afq984/noclip/internal/hub/auth"
	"github.com/afq984/noclip/internal/hub/secrets"
	"github.com/afq984/noclip/internal/hub/store"
	"path/filepath"
	"testing"
)

func Store(t testing.TB) *store.Store {
	t.Helper()
	return openStore(t, filepath.Join(t.TempDir(), "state"))
}

func openStore(t testing.TB, dir string) *store.Store {
	t.Helper()
	s, e := store.Open(dir)
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { s.Close() })
	return s
}
func Auth(t testing.TB, s *store.Store) *auth.Auth {
	t.Helper()
	keys, e := secrets.Load(filepath.Join(t.TempDir(), "secrets"))
	if e != nil {
		t.Fatal(e)
	}
	return auth.New(s, keys)
}
func Pair(t testing.TB, a *auth.Auth, name string) (auth.Device, *ecdsa.PrivateKey) {
	t.Helper()
	k, e := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if e != nil {
		t.Fatal(e)
	}
	raw, e := x509.MarshalPKIXPublicKey(&k.PublicKey)
	if e != nil {
		t.Fatal(e)
	}
	code, e := a.Mint(context.Background())
	if e != nil {
		t.Fatal(e)
	}
	d, e := a.Pair(context.Background(), code, name, base64.RawURLEncoding.EncodeToString(raw), "test")
	if e != nil {
		t.Fatal(e)
	}
	return d, k
}
