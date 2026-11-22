package main

import (
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"os"
	"time"
)

func tail(ctx context.Context, path string, offset int64, send func(any) error) error {
	if path == "" || offset < 0 {
		return fmt.Errorf("file.tail requires path and nonnegative offset")
	}
	var previous os.FileInfo
	tick := time.NewTicker(250 * time.Millisecond)
	defer tick.Stop()
	for {
		f, err := os.Open(path)
		if err != nil && !(previous != nil && os.IsNotExist(err)) {
			return err
		}
		if err == nil {
			info, e := f.Stat()
			if e != nil {
				f.Close()
				return e
			}
			if !info.Mode().IsRegular() {
				f.Close()
				return fmt.Errorf("tail requires regular file")
			}
			kind := ""
			if previous != nil && !os.SameFile(previous, info) {
				kind = "replaced"
			} else if info.Size() < offset || (previous != nil && info.Size() < previous.Size()) {
				kind = "truncated"
			}
			if kind != "" {
				offset = 0
				if e = send(map[string]any{"type": kind, "offset": offset}); e != nil {
					f.Close()
					return e
				}
			}
			previous = info
			// Bound work per poll so a continuously growing file cannot starve cancel.
			limit := info.Size()
			buf := make([]byte, 32*1024)
			for offset < limit {
				if e = ctx.Err(); e != nil {
					f.Close()
					return e
				}
				n := int64(len(buf))
				if limit-offset < n {
					n = limit - offset
				}
				count, readErr := f.ReadAt(buf[:n], offset)
				if count > 0 {
					e = send(map[string]any{"offset": offset, "data_b64": base64.StdEncoding.EncodeToString(buf[:count])})
					offset += int64(count)
					if e != nil {
						f.Close()
						return e
					}
				}
				if readErr != nil {
					if readErr != io.EOF {
						f.Close()
						return readErr
					}
					break
				}
			}
			f.Close()
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-tick.C:
		}
	}
}
