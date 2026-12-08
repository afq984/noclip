package agentcli

import (
	"context"
	"os"
	"time"

	"github.com/afq984/noclip/internal/agentwire"
	"github.com/afq984/noclip/internal/filelink"
)

func sendMessage(ctx context.Context, op string, req agentwire.Send, paths []string, sent *agentwire.Sent) error {
	links := filelink.Find(req.Body)
	if len(links) == 0 {
		var err error
		req.Attachments, err = uploadFiles(ctx, paths)
		if err != nil {
			return err
		}
		return call(ctx, false, op, req, sent)
	}
	lookup := agentwire.SendLookup{
		CID: req.CID, To: req.To, Thread: req.Thread, ReplyTo: req.ReplyTo,
		Key: agentwire.LinkedSendKey(req, paths),
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	return retry(ctx, true, func(ctx context.Context) error {
		c, err := connectAs(ctx, agentwire.Hello{Client: "cli", Version: 2}, time.Second, nil)
		if err != nil {
			return err
		}
		defer c.close()
		var prepared agentwire.SendPrepared
		if err := c.call("send.prepare", lookup, &prepared); err != nil {
			return err
		}
		if prepared.Sent != nil {
			*sent = *prepared.Sent
			return nil
		}
		if prepared.Owner {
			if err := checkLinks(c, req, lookup.Key, links); err != nil {
				return err
			}
		}
		if req.Attachments == nil {
			req.Attachments, err = uploadOn(c, paths)
			if err != nil {
				return err
			}
		}
		return c.call(op, req, sent)
	})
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
