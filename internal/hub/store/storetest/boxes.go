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
		INSERT INTO boxes(id,label,created_at,phase,home,config_home,data_home,runtime_dir,state_dir)
			VALUES('b','saved',1,'creating','/home','/config','/data','/run','/state');
		INSERT INTO box_settings VALUES('b',1,'program','["claude"]','[]','/state','[]');
		UPDATE boxes SET desired_revision=1,launch_revision=1,phase='running',last_request_id=4 WHERE id='b';
		INSERT INTO box_instances(box,instance,revision,protocol,first_seen_at,last_start_id)
			VALUES('b','i',1,1,5,4);
		INSERT INTO box_starts(box,instance,start_id,job,kind,source,request_key,agent,harness,revision,session,
			operation,requested_folder,requested_mode,requested_model,folder,mode,model,
			starter,stock_version,snapshot_policy,accept_incomplete_scan,outcome,process,expected_job,origin_job,origin_turn)
		VALUES('b','i',1,'run','agent','device','first','a','claude',1,'own',
			'create',NULL,NULL,NULL,'/home','auto','default','owner',1,'default',0,'started',7,NULL,NULL,NULL),
			('b','i',2,'origin','agent','device','second','z','claude',1,'external',
			'attach','work','auto','default','/home/work','auto','default','owner',2,'off',1,'started',8,NULL,NULL,NULL),
			('b','i',3,'failed','agent','device','third','z','claude',1,'external',
			'resume',NULL,NULL,NULL,'/home/work','auto','default','owner',2,'off',0,'notStarted',NULL,'origin','origin','lost'),
			('b','i',4,'next','agent','device','fourth','z','claude',1,'external',
			'resume',NULL,NULL,NULL,'/home/work','auto','default','owner',2,'off',0,'pending',NULL,'failed','origin','lost');
		INSERT INTO box_drivers(box,agent,job,harness,session,turn,disposition,resume_job,resume_turn)
		VALUES('b','a','run','claude','own','t','live',NULL,NULL),
			('b','z','next','claude','external',NULL,'starting','origin','lost');
		INSERT INTO box_processes(box,instance,process,last_input_id,stdout_consumed,stderr_consumed,adapter_version,adapter_state,input_state)
			VALUES('b','i',7,2,42,8,1,x'0405','closing');
		INSERT INTO box_processes(box,instance,process,stdout_eof,stderr_eof,input_state,exit_code,forget_state)
			VALUES('b','i',8,1,1,'closed',1,'forgotten');
		INSERT INTO box_events(box,instance,process,stream,end_offset,ordinal,kind,turn,version,payload)
			VALUES('b','i',7,'stdout',42,0,'turn','t',1,x'01');
		INSERT INTO box_requests(box,hub_id,source,request_key,job,kind,state,body,body_sha,line_id,line_version,line_bytes,cancel_queued)
		VALUES('b',1,'device','send','run','message','dispatched',NULL,zeroblob(32),
			'd2ae018c-2008-5e33-846d-34e9d6734ae1','noclip-claude-line/1',21,NULL),
			('b',2,'device','stop','run','stop','dispatched',x'7b7d0a',NULL,
			'6ecd3fae-aa63-562b-8125-2e95cd4f28f3','noclip-claude-line/1',3,1),
			('b',3,'device','hold','origin','message','held',CAST('{"text":"hi"}'||char(10) AS BLOB),
			x'b1a739316043aecb96e630c172b66971a034131c4fa19ae5c2dbe56bd75696e1',
			'a45720ca-41de-59b1-8a21-2df5f700fb1b','noclip-claude-line/1',14,NULL),
			('b',4,'device','drain','origin','drain','local',NULL,NULL,NULL,NULL,NULL,NULL);
		INSERT INTO box_inputs(box,instance,process,input_id,source,request_key,outcome)
		VALUES('b','i',7,1,'device','send','written'),('b','i',7,2,'device','stop','pending');`)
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
	for _, table := range []string{"boxes", "box_settings", "box_instances", "box_starts ORDER BY start_id",
		"box_drivers ORDER BY agent", "box_processes ORDER BY process", "box_events", "box_requests ORDER BY hub_id", "box_inputs ORDER BY input_id"} {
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
