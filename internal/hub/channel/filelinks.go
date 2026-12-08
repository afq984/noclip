package channel

import (
	"bytes"
	"context"
	"database/sql"
	"errors"

	"github.com/afq984/noclip/internal/agentwire"
	"github.com/afq984/noclip/internal/filelink"
	"github.com/afq984/noclip/internal/hub"
)

func (c *Channel) prepareSend(ctx context.Context, sender hub.Agent, agents []hub.Agent, req agentwire.SendLookup, process ownerProcess) (agentwire.SendPrepared, error) {
	var result agentwire.SendPrepared
	if len(req.CID) < 16 || len(req.CID) > 64 || req.Thread != "" && req.ReplyTo != "" {
		return result, refuse("bad_request")
	}
	db := c.store.DB
	principal := Principal(ref(sender))
	var sent Sent
	old, recipient, err := previousSend(ctx, db, principal, req.CID, &sent)
	if err == nil && recipient == Owner {
		if !bytes.Equal(old, req.Key[:]) {
			return result, refuse("cid_conflict")
		}
		if err := ownerReplay(ctx, db, sender, process, &sent); err != nil {
			return result, err
		}
		return agentwire.SendPrepared{Owner: true, Sent: &sent}, nil
	}
	if err == nil {
		// Peer replays are resolved by the unchanged send path.
		return result, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return result, err
	}
	to, thread, routeErr := sendTarget(ctx, db, sender, agents, req.To, req.Thread, req.ReplyTo)
	if routeErr != nil {
		return result, routeErr
	}
	if to != Owner {
		return result, nil
	}
	since, err := switchOn(ctx, db, ref(sender), process)
	if err != nil {
		return result, err
	}
	if since == 0 || sender.Kind == "agy" {
		return result, refuse("chat_off")
	}
	if thread != "" {
		var same bool
		err = db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM threads WHERE id=? AND owner_of=? AND owner_boot=? AND owner_pid=? AND owner_start=?)`,
			thread, principal, process.boot, process.pid, process.start).Scan(&same)
		if err != nil {
			return result, err
		}
		if !same {
			return result, refuse("not_member")
		}
	}
	result.Owner = true
	return result, nil
}

func previousSend(ctx context.Context, db queryRower, principal, cid string, sent *Sent) ([]byte, string, error) {
	var old []byte
	var recipient string
	err := db.QueryRowContext(ctx, `SELECT id,thread,seq,req_sha,recipient FROM messages JOIN deliveries ON msg=id WHERE sender=? AND cid=?`, principal, cid).
		Scan(&sent.Msg, &sent.Thread, &sent.Seq, &old, &recipient)
	return old, recipient, err
}

func ownerReplay(ctx context.Context, db interface {
	queryer
	queryRower
}, sender hub.Agent, process ownerProcess, sent *Sent) error {
	since, err := switchOn(ctx, db, ref(sender), process)
	if err != nil {
		return err
	}
	if since == 0 {
		return refuse("chat_off")
	}
	var same bool
	if err := db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM threads WHERE id=? AND owner_boot=? AND owner_pid=? AND owner_start=?)`,
		sent.Thread, process.boot, process.pid, process.start).Scan(&same); err != nil {
		return err
	}
	if !same {
		return refuse("not_member")
	}
	sent.Owner, sent.To, sent.Dup = true, Owner, true
	sent.Files, err = chatFiles(ctx, db, sent.Msg)
	return err
}

func storeFileLinks(ctx context.Context, db *sql.Conn, msg, machine string, links []filelink.Record) error {
	for _, link := range links {
		if _, err := db.ExecContext(ctx, `INSERT INTO message_file_links(msg,occurrence,digest,machine,path,line,column_no,end_line,heading)
			VALUES(?,?,?,?,?,?,?,?,?)`, msg, link.Occurrence, link.Digest, machine, link.Path, link.Line, link.Column, link.EndLine, link.Heading); err != nil {
			return err
		}
	}
	return nil
}

func (c *Channel) fileLinks(ctx context.Context, msg string) ([]filelink.Record, error) {
	rows, err := c.store.DB.QueryContext(ctx, `SELECT occurrence,digest,machine,path,line,column_no,end_line,heading
		FROM message_file_links WHERE msg=? ORDER BY occurrence`, msg)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var links []filelink.Record
	for rows.Next() {
		var link filelink.Record
		if err := rows.Scan(&link.Occurrence, &link.Digest, &link.Machine, &link.Path, &link.Line, &link.Column, &link.EndLine, &link.Heading); err != nil {
			return nil, err
		}
		links = append(links, link)
	}
	return links, rows.Err()
}
