package agentcli

import (
	"context"
	"os"
	"time"

	"github.com/afq984/noclip/internal/agentwire"
	"github.com/afq984/noclip/internal/filelink"
)

func sendMessage(ctx context.Context, op string, req agentwire.Send, paths []string, sent *agentwire.Sent) error {
	links := filelink.Find(agentwire.Separators.Replace(req.Body))
	if len(links) == 0 {
		var err error
		req.Attachments, err = uploadFiles(ctx, paths)
		if err != nil {
			return err
		}
		return call(ctx, false, op, req, sent)
	}
	return sendLinkedMessage(ctx, op, req, paths, links, sent, 30*time.Second)
}

func sendLinkedMessage(ctx context.Context, op string, req agentwire.Send, paths []string, links []filelink.Occurrence, sent *agentwire.Sent, prepareTimeout time.Duration) error {
	lookup := agentwire.SendLookup{
		CID: req.CID, To: req.To, Thread: req.Thread, ReplyTo: req.ReplyTo,
		Key: agentwire.LinkedSendKey(req, paths),
	}
	prepareCtx, cancel := context.WithTimeout(ctx, prepareTimeout)
	var conn *client
	err := retry(prepareCtx, true, func(attempt context.Context) error {
		var err error
		conn, err = prepareLinkedSend(attempt, ctx, req, lookup, links, sent)
		return err
	})
	cancel()
	if err != nil || conn == nil {
		return err
	}
	defer conn.close()
	req.Attachments, err = uploadOn(conn, paths)
	if err != nil {
		return err
	}
	first := conn
	return retry(ctx, false, func(attempt context.Context) error {
		if first != nil {
			active := first
			first = nil
			if err := active.park(attempt); err != nil {
				return err
			}
			defer active.close()
			return active.call(op, req, sent)
		}
		active, err := prepareLinkedSend(attempt, attempt, req, lookup, links, sent)
		if err != nil || active == nil {
			return err
		}
		defer active.close()
		return active.call(op, req, sent)
	})
}

// The same socket carries the checked send and the upload. Transfer it to
// the upload's context before ending the preparation deadline.
func prepareLinkedSend(prepare, next context.Context, req agentwire.Send, lookup agentwire.SendLookup, links []filelink.Occurrence, sent *agentwire.Sent) (*client, error) {
	c, err := connectAs(prepare, agentwire.Hello{Client: "cli", Version: 2}, time.Second, nil)
	if err != nil {
		return nil, err
	}
	var prepared agentwire.SendPrepared
	if err := c.call("send.prepare", lookup, &prepared); err != nil {
		c.close()
		return nil, err
	}
	if prepared.Sent != nil {
		c.close()
		*sent = *prepared.Sent
		return nil, nil
	}
	if prepared.Owner {
		if err := checkLinks(c, req, lookup.Key, links); err != nil {
			c.close()
			return nil, err
		}
	}
	if err := c.park(next); err != nil {
		c.close()
		return nil, err
	}
	return c, nil
}

func checkLinks(c *client, req agentwire.Send, key [32]byte, links []filelink.Occurrence) error {
	cwd, cwdErr := os.Getwd()
	home, _ := os.UserHomeDir()
	req.Attachments = nil
	check := agentwire.LinkChecks{Send: req, Key: key, CWD: cwd, Home: home}
	for _, link := range links {
		path, _, err := filelink.Resolve(link.Target, cwd, home)
		if err == nil {
			var id filelink.Identity
			id, err = filelink.Identify(path)
			check.Files = append(check.Files, id)
		}
		if err != nil {
			if cwdErr != nil && path == "" && cwd == "" {
				err = cwdErr
			}
			return agentwire.BrokenLink(link.Target, cwd, path, err)
		}
	}
	return c.call("filelinks.check", check, nil)
}
