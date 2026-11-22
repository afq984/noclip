// Package secrets atomically maintains the private hub identity and signing keys.
package secrets

import (
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"github.com/afq984/noclip/internal/hub"
	"github.com/afq984/noclip/internal/hub/store"
	"os"
	"path/filepath"
	"time"
)

type VAPID struct {
	D   string `json:"d"`
	Pub string `json:"pub"`
}
type Secrets struct {
	Version   int    `json:"version"`
	HubID     string `json:"hubId"`
	CreatedAt int64  `json:"createdAt"`
	VAPID     VAPID  `json:"vapid"`
	HMACKey   string `json:"hmacKey"`
}

func Key() (VAPID, error) {
	k, e := ecdh.P256().GenerateKey(rand.Reader)
	if e != nil {
		return VAPID{}, e
	}
	return VAPID{base64.RawURLEncoding.EncodeToString(k.Bytes()), base64.RawURLEncoding.EncodeToString(k.PublicKey().Bytes())}, nil
}
func Load(dir string) (*Secrets, error) {
	if err := store.PrivateDir(dir); err != nil {
		return nil, err
	}
	path := filepath.Join(dir, "secrets.json")
	i, err := os.Lstat(path)
	if err == nil {
		if !i.Mode().IsRegular() || i.Mode().Perm()&0077 != 0 {
			return nil, errors.New("secrets file must be private (0600)")
		}
		b, e := os.ReadFile(path)
		if e != nil {
			return nil, e
		}
		var s Secrets
		if e = json.Unmarshal(b, &s); e != nil {
			return nil, e
		}
		d, e := base64.RawURLEncoding.DecodeString(s.VAPID.D)
		if e != nil {
			return nil, e
		}
		k, e := ecdh.P256().NewPrivateKey(d)
		if e != nil {
			return nil, e
		}
		h, e := base64.RawURLEncoding.DecodeString(s.HMACKey)
		if e != nil || len(h) != 32 || s.Version != 1 || s.HubID == "" || base64.RawURLEncoding.EncodeToString(k.PublicKey().Bytes()) != s.VAPID.Pub {
			return nil, errors.New("invalid secrets")
		}
		return &s, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	key, e := Key()
	if e != nil {
		return nil, e
	}
	h := make([]byte, 32)
	if _, e = rand.Read(h); e != nil {
		return nil, e
	}
	s := &Secrets{1, hub.ID("hub_", 16), time.Now().UnixMilli(), key, base64.RawURLEncoding.EncodeToString(h)}
	if e = Save(dir, s); e != nil {
		return nil, e
	}
	return s, nil
}
func Save(dir string, s *Secrets) error {
	if err := store.PrivateDir(dir); err != nil {
		return err
	}
	b, err := json.Marshal(s)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".secrets-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	defer f.Close()
	if err = f.Chmod(0600); err != nil {
		return err
	}
	if _, err = f.Write(b); err != nil {
		return err
	}
	if err = f.Sync(); err != nil {
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	if err = os.Rename(f.Name(), filepath.Join(dir, "secrets.json")); err != nil {
		return err
	}
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}
