// Package hubtest contains isolated test fixtures; no fixture contacts herdr.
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
	"github.com/afq984/noclip/internal/coordapi"
	"github.com/afq984/noclip/internal/hub"
	"github.com/afq984/noclip/internal/hub/auth"
	"github.com/afq984/noclip/internal/hub/secrets"
	"github.com/afq984/noclip/internal/hub/store"
	"github.com/afq984/noclip/internal/hub/store/storetest"
	"path/filepath"
	"sync"
	"testing"
)

func Store(t testing.TB) *store.Store {
	t.Helper()
	return openStore(t, filepath.Join(t.TempDir(), "state"))
}

// StoreWithBoxes runs machine tests on a reopened store and checks that
// ordinary machine operations leave the box extension alone.
func StoreWithBoxes(t testing.TB) *store.Store {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "state")
	first, err := store.OpenWithBoxes(dir)
	if err != nil {
		t.Fatal(err)
	}
	unchanged := storetest.PopulateBoxes(t, first.DB)
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	// Register first so openStore's cleanup releases the writer lock before this.
	t.Cleanup(func() {
		last, err := store.Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		defer last.Close()
		unchanged(last.DB)
	})
	s := openStore(t, dir)
	// Open verified the box objects. Any later DDL changes schema_version.
	var generation int
	if err := s.DB.QueryRow("PRAGMA schema_version").Scan(&generation); err != nil {
		t.Fatal(err)
	}
	check := func() {
		t.Helper()
		var ok bool
		err := s.DB.QueryRow(`SELECT (SELECT v FROM meta WHERE k='box_schema')='1'
			AND (SELECT user_version FROM pragma_user_version)=12
			AND (SELECT schema_version FROM pragma_schema_version)=?`, generation).Scan(&ok)
		if err != nil || !ok {
			t.Errorf("box schema changed: %v", err)
		}
		unchanged(s.DB)
	}
	check()
	t.Cleanup(check)
	return s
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
	mu           sync.Mutex
	Up           bool
	Calls        []string
	Handler      func(context.Context, string, any, any) error
	WatchHandler func(context.Context, string, any) (hub.Stream, error)
}

func (f *Fake) Get(string) (hub.Coordinator, bool) { f.mu.Lock(); defer f.mu.Unlock(); return f, f.Up }
func (f *Fake) SetUp(up bool)                      { f.mu.Lock(); f.Up = up; f.mu.Unlock() }
func (f *Fake) Call(ctx context.Context, m string, p, r any) error {
	f.mu.Lock()
	f.Calls = append(f.Calls, m)
	handler := f.Handler
	f.mu.Unlock()
	if handler != nil {
		return handler(ctx, m, p, r)
	}
	return Put(r, coordapi.SendResult{Outcome: "delivered"})
}
func (f *Fake) Watch(ctx context.Context, m string, p any) (hub.Stream, error) {
	if f.WatchHandler != nil {
		return f.WatchHandler(ctx, m, p)
	}
	return nil, errors.New("not configured")
}
func (f *Fake) Count(m string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, v := range f.Calls {
		if v == m {
			n++
		}
	}
	return n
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
