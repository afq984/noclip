// Package storetest shares rollback fixtures between store and machine tests.
package storetest

import (
	"database/sql"
	"reflect"
	"testing"
)

// PopulateBoxes leaves an old hold and local Drain on the Resume origin,
// a pending Resume after a failed attempt and a pending write to another
// child. Check the snapshot after fallback and reopening.
func PopulateBoxes(t testing.TB, db *sql.DB) func(*sql.DB) {
	t.Helper()
	_, err := db.Exec(`
		INSERT INTO boxes(id,label,created_at,phase,home,config_home,data_home,runtime_dir,state_dir,
			create_device,create_key,create_label,create_harnesses)
		VALUES('b','saved',1,'creating','/home','/config','/data','/run','/state','phone','create-1','original','["agy","claude"]'),
			('c','new',2,'creating','/home','/config','/data','/run','/state','laptop','create-1','new','[]');
		INSERT INTO box_folders VALUES('b','data',11,20,3),('b','home',12,20,4),('b','journal',13,41,5),
			('b','runtime',14,41,6),('c','data',15,62,7);
		INSERT INTO box_settings VALUES('b',1,'program','["claude"]','[]','/state','[]');
		UPDATE boxes SET desired_revision=1,launch_revision=1,phase='running',last_request_id=5 WHERE id='b';
		INSERT INTO box_instances(box,instance,revision,protocol,first_seen_at,last_start_id)
			VALUES('b','i',1,1,5,7);
		INSERT INTO box_starts(box,instance,start_id,job,kind,source,request_key,agent,harness,revision,session,
			operation,requested_folder,requested_mode,requested_model,folder,mode,model,
			starter,stock_version,snapshot_policy,accept_incomplete_scan,outcome,process,expected_job,origin_job,origin_turn)
		VALUES('b','i',1,'run','agent','device','first','a','claude',1,'own',
			'create',NULL,NULL,NULL,'/home','auto','default','owner',1,'default',0,'started',7,NULL,NULL,NULL),
			('b','i',2,'origin','agent','device','second','z','claude',1,'external',
			'attach','work','auto','default','/home/work','auto','default','owner',2,'off',1,'started',8,NULL,NULL,NULL),
			('b','i',3,'failed','agent','device','third','z','claude',1,'external',
			'resume',NULL,NULL,NULL,'/home/work','auto','default','owner',2,'off',0,'notStarted',NULL,'origin','origin','lost'),
			('b','i',4,'boot','agent','device','boot','c','claude',1,'new',
			'create',NULL,NULL,NULL,'/home','auto','default','owner',1,'default',0,'started',9,NULL,NULL,NULL),
			('b','i',5,'bad','agent','device','bad','d','claude',1,'bad',
			'create',NULL,NULL,NULL,'/home','auto','default','owner',1,'default',0,'started',10,NULL,NULL,NULL),
			('b','i',6,'copy','login','device','copy',NULL,'claude',1,NULL,
			NULL,NULL,NULL,NULL,NULL,NULL,NULL,NULL,NULL,NULL,NULL,'started',11,NULL,NULL,NULL),
			('b','i',7,'next','agent','device','fourth','z','claude',1,'external',
			'resume',NULL,NULL,NULL,'/home/work','auto','default','owner',2,'off',0,'pending',NULL,'failed','origin','lost');
		INSERT INTO box_drivers(box,agent,job,harness,session,turn,disposition,resume_job,resume_turn)
		VALUES('b','a','run','claude','own','t','live',NULL,NULL),
			('b','c','boot','claude','new',NULL,'live',NULL,NULL),
			('b','d','bad','claude','bad',NULL,'ended',NULL,NULL),
			('b','z','next','claude','external',NULL,'starting','origin','lost');
		INSERT INTO box_processes(box,instance,process,last_input_id,stdout_consumed,stderr_consumed,adapter_version,adapter_state,input_state,startup)
			VALUES('b','i',7,2,42,8,1,x'0405','closing','ready'),
			('b','i',9,1,17,0,1,x'0100','open','waiting'),('b','i',11,0,0,0,NULL,NULL,'open',NULL);
		INSERT INTO box_processes(box,instance,process,stdout_consumed,stdout_eof,stderr_eof,input_state,exit_code,forget_state,startup)
			VALUES('b','i',8,28,0,0,'closed',1,'forgotten','ready'),('b','i',10,0,1,1,'closed',1,'forgotten','failed');
		INSERT INTO box_requests(box,hub_id,source,request_key,job,kind,state,body,body_sha,line_id,line_version,line_bytes,cancel_queued)
		VALUES('b',1,'device',printf('send/b%064x',1),'run','message','dispatched',NULL,zeroblob(32),
			'd2ae018c-2008-5e33-846d-34e9d6734ae1','noclip-claude-line/1',21,NULL),
			('b',2,'device','stop','run','stop','dispatched',x'7b7d0a',NULL,
			'6ecd3fae-aa63-562b-8125-2e95cd4f28f3','noclip-claude-line/1',3,1),
			('b',3,'device',printf('send/b%064x',3),'origin','message','held',CAST('{"text":"hi"}'||char(10) AS BLOB),
			x'b1a739316043aecb96e630c172b66971a034131c4fa19ae5c2dbe56bd75696e1',
			'a45720ca-41de-59b1-8a21-2df5f700fb1b','noclip-claude-line/1',14,NULL),
			('b',4,'device','drain','origin','drain','local',NULL,NULL,NULL,NULL,NULL,NULL),
			('b',5,'hub','init:boot','boot','initialize','dispatched',x'7b7d0a',NULL,
			'e2c66760-556e-5d5e-b048-90be88be6822','noclip-claude-line/1',3,NULL);
		INSERT INTO box_inputs(box,instance,process,input_id,source,request_key,outcome)
		VALUES('b','i',7,1,'device',printf('send/b%064x',1),'written'),('b','i',7,2,'device','stop','pending'),
			('b','i',9,1,'hub','init:boot','pending');
		INSERT INTO box_sends(device_id,rid,req_sha,box,agent,kind,hub_id,reason,accepted_at,at,version)
		VALUES('device',printf('b%064x',1),zeroblob(32),'b','a','message',1,NULL,5,6,1),
			('device',printf('b%064x',3),zeroblob(32),'b','z','message',3,NULL,7,7,2),
			('device',printf('b%064x',4),zeroblob(32),'missing','z','interrupt',NULL,'no_box',8,8,3),
			('phone',printf('b%064x',1),NULL,NULL,NULL,NULL,NULL,NULL,NULL,9,4);
		UPDATE meta SET v='4' WHERE k='send_version';
		INSERT INTO box_events(box,instance,process,stream,end_offset,ordinal,kind,turn,version,payload,decision,correlation,matched_hub_id)
		VALUES('b','i',7,'stdout',42,0,'turn','t',1,x'01','applied',NULL,NULL),
			('b','i',7,'stdout',42,1,'listed','t',1,x'02','applied','d2ae018c-2008-5e33-846d-34e9d6734ae1',1),
			('b','i',8,'stdout',12,0,'turn','lost',1,x'03','applied',NULL,NULL),
			('b','i',8,'stdout',28,0,'reset','lost',1,x'04','refused',NULL,NULL),
			('b','i',9,'stdout',17,0,'control_ok',NULL,1,x'05','applied','e2c66760-556e-5d5e-b048-90be88be6822',5),
			('b','i',7,'stderr',8,0,'diagnostic',NULL,1,x'06','recorded',NULL,NULL);
		UPDATE box_processes SET suspended_bytes=131072,suspended_digest=zeroblob(32),
			bad_count=2,bad_start=28,bad_end=40,bad_code='malformed',bad_move=1,stdout_consumed=40 WHERE process=8;
		INSERT INTO box_stream_ranges VALUES
			('b','i',8,'stdout','fault',12,28,'reset','session changed'),
			('b','i',8,'stdout','loss',12,43,'discard','discarded tail'),
			('b','i',8,'stderr','fault',0,NULL,'gap','missing bytes'),
			('b','i',8,'stderr','loss',0,NULL,'discard','unknown extent');`)
	if err != nil {
		t.Fatal(err)
	}
	want := snapshot(t, db)
	for table, rows := range want {
		if len(rows) == 0 {
			t.Fatalf("rollback fixture left %s empty", table)
		}
	}
	return func(db *sql.DB) {
		t.Helper()
		for table, got := range snapshot(t, db) {
			if !reflect.DeepEqual(got, want[table]) {
				t.Errorf("%s changed across rollback: got %v, want %v", table, got, want[table])
			}
		}
	}
}

func snapshot(t testing.TB, db *sql.DB) map[string][][]any {
	t.Helper()
	result := make(map[string][][]any)
	for _, table := range []string{"boxes ORDER BY id", "box_folders ORDER BY box,role", "box_settings", "box_instances", "box_starts ORDER BY start_id",
		"box_drivers ORDER BY agent", "box_processes ORDER BY process", "box_events ORDER BY process,stream,end_offset,ordinal",
		"box_requests ORDER BY hub_id", "box_sends ORDER BY device_id,rid", "box_inputs ORDER BY process,input_id",
		"box_stream_ranges ORDER BY process,stream,kind"} {
		rows, err := db.Query("SELECT * FROM " + table)
		if err != nil {
			t.Fatal(err)
		}
		columns, err := rows.Columns()
		if err != nil {
			t.Fatal(err)
		}
		var all [][]any
		for rows.Next() {
			row, dest := make([]any, len(columns)), make([]any, len(columns))
			for i := range row {
				dest[i] = &row[i]
			}
			if err := rows.Scan(dest...); err != nil {
				t.Fatal(err)
			}
			all = append(all, row)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		result[table] = all
	}
	return result
}
