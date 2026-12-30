// Package hubtest contains isolated test fixtures.
package hubtest

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"github.com/afq984/noclip/internal/hub"
	"github.com/afq984/noclip/internal/hub/auth"
	"github.com/afq984/noclip/internal/hub/secrets"
	"github.com/afq984/noclip/internal/hub/store"
	"path/filepath"
	"sync"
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

type Fake struct {
	Handler      func(context.Context, string, any, any) error
	WatchHandler func(context.Context, string, any) (hub.Stream, error)
}

func (f *Fake) Call(ctx context.Context, m string, p, r any) error {
	if f.Handler == nil {
		return errors.New("not configured")
	}
	return f.Handler(ctx, m, p, r)
}
func (f *Fake) Watch(ctx context.Context, m string, p any) (hub.Stream, error) {
	if f.WatchHandler != nil {
		return f.WatchHandler(ctx, m, p)
	}
	return nil, errors.New("not configured")
}
func Put(dst, src any) error {
	b, e := json.Marshal(src)
	if e != nil {
		return e
	}
	return json.Unmarshal(b, dst)
}

type Stream struct {
	Data chan json.RawMessage
	Done chan struct{}
	once sync.Once
}

func NewStream() *Stream {
	return &Stream{Data: make(chan json.RawMessage, 32), Done: make(chan struct{})}
}
func (s *Stream) Recv(ctx context.Context) (json.RawMessage, error) {
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-s.Done:
		return nil, errors.New("disconnected")
	case data := <-s.Data:
		return data, nil
	}
}
func (s *Stream) Close()     { s.once.Do(func() { close(s.Done) }) }
func (s *Stream) Push(v any) { b, _ := json.Marshal(v); s.Data <- b }
