// Package herdrsock speaks herdr's one-request-per-connection socket protocol.
package herdrsock

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"time"

	"github.com/afq984/noclip/internal/proto"
)

type Client struct{ Socket string }

// SocketPath selects a named session explicitly. An unnamed session may use the
// endpoint exported by herdr to a pane. It never starts a herdr process.
func SocketPath(session string) string {
	if session == "" {
		if p := os.Getenv("HERDR_SOCKET_PATH"); p != "" {
			return p
		}
	}
	base := os.Getenv("XDG_CONFIG_HOME")
	if base == "" {
		home, _ := os.UserHomeDir()
		base = filepath.Join(home, ".config")
	}
	if session != "" {
		return filepath.Join(base, "herdr", "sessions", session, "herdr.sock")
	}
	return filepath.Join(base, "herdr", "herdr.sock")
}

func (c Client) connect(ctx context.Context, method string, params any) (net.Conn, *json.Decoder, func(), error) {
	conn, err := (&net.Dialer{}).DialContext(ctx, "unix", c.Socket)
	if err != nil {
		return nil, nil, nil, err
	}
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	cleanup := func() { stop(); conn.Close() }
	if err := json.NewEncoder(conn).Encode(proto.Request{ID: "1", Method: method, Params: proto.JSON(params)}); err != nil {
		cleanup()
		return nil, nil, nil, err
	}
	return conn, json.NewDecoder(bufio.NewReader(conn)), cleanup, nil
}
func (c Client) Call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	_, dec, close, err := c.connect(ctx, method, params)
	if err != nil {
		return nil, err
	}
	defer close()
	var f proto.Frame
	if err = dec.Decode(&f); err != nil {
		return nil, err
	}
	if f.Error != nil {
		return nil, f.Error
	}
	return f.Result, nil
}

// Subscribe returns only after herdr has acknowledged the subscription.
func (c Client) Subscribe(ctx context.Context, subscriptions []map[string]any) (*json.Decoder, func(), error) {
	initCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	conn, dec, close, err := c.connect(ctx, "events.subscribe", map[string]any{"subscriptions": subscriptions})
	if err != nil {
		cancel()
		return nil, nil, err
	}
	stop := context.AfterFunc(initCtx, func() { conn.Close() })
	var f proto.Frame
	err = dec.Decode(&f)
	stopped := stop()
	cancel()
	if err != nil || !stopped {
		close()
		if err == nil {
			err = context.DeadlineExceeded
		}
		return nil, nil, err
	}
	if f.Error != nil {
		close()
		return nil, nil, f.Error
	}
	var result struct {
		Type string `json:"type"`
	}
	json.Unmarshal(f.Result, &result)
	if result.Type != "subscription_started" {
		close()
		return nil, nil, fmt.Errorf("unexpected subscription reply: %s", f.Result)
	}
	return dec, close, nil
}
