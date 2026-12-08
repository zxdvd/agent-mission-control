package mission_test

import (
	"fmt"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/zxdvd/agent-mission-control/internal/execution"
	"github.com/zxdvd/agent-mission-control/internal/ledger"
	"github.com/zxdvd/agent-mission-control/internal/mission"
	"github.com/zxdvd/agent-mission-control/internal/platform"
)

func TestProjectWorkGroupUpgradeAndMovesPreserveOriginalRecords(t *testing.T) {
	path := filepath.Join(t.TempDir(), "old.db")
	schema := []string{ledger.Migration, mission.Migration, execution.Migration, mission.ProjectDefaultCWDMigration}
	db, err := platform.Open(path, schema...)
	if err != nil {
		t.Fatal(err)
	}
	request := missionClient(t, db)
	project := request("POST", "/missions", `{"kind":"project","title":"消息接入"}`, 201)["id"].(string)
	other := request("POST", "/missions", `{"kind":"project","title":"另一个项目"}`, 201)["id"].(string)
	goal := request("POST", "/missions", `{"kind":"goal","title":"目标"}`, 201)["id"].(string)
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := db.Exec(query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO work_items(id,mission_id,title,status,created_at,updated_at) VALUES('W_parent',?,'上级工作','open','old','old')`, project)
	exec(`INSERT INTO work_items(id,mission_id,parent_id,title,status,created_at,updated_at) VALUES('W_chat',?,'W_parent','私聊收发','open','old','old')`, project)
	exec(`INSERT INTO work_dependencies(work_id,target,note) VALUES('W_chat','W_parent','旧依赖')`)
	request("POST", "/updates", `{"target_type":"work","target_id":"W_chat","kind":"progress","summary":"旧备注"}`, 201)
	exec(`INSERT INTO artifacts(id,kind,canonical_key,uri,title,sync_status,created_at,updated_at) VALUES('A_mr','gitlab_mr','mr1','https://example.invalid/-/merge_requests/1','原交付','unknown','old','old')`)
	exec(`INSERT INTO artifact_links(work_id,artifact_id,relation) VALUES('W_chat','A_mr','produces')`)
	exec(`INSERT INTO sessions(id,harness,host,cwd,profile,store_ref,created_at,updated_at) VALUES('S_old','codex','fixture','/fixture','codex','fixture','old','old')`)
	exec(`INSERT INTO runs(id,target_kind,target,scope,role,prompt,session_id,status,created_at,updated_at) VALUES('R_active','work','W_chat','work:W_chat','worker','合成运行','S_old','running','old','old')`)
	exec(`INSERT INTO schedules(id,target_kind,target,role,prompt,timing_kind,timing_spec,timezone,state,created_at,updated_at) VALUES('SC_wait','work','W_chat','worker','合成等待','gitlab_merged','A_mr','UTC','active','old','old')`)

	snapshot := func() map[string][][]any {
		t.Helper()
		out := map[string][][]any{}
		for _, table := range []string{"work_items", "missions", "work_dependencies", "activity", "updates", "artifacts", "artifact_links", "runs", "sessions", "schedules"} {
			rows, err := db.Query("SELECT * FROM " + table + " ORDER BY rowid")
			if err != nil {
				t.Fatal(err)
			}
			cols, err := rows.Columns()
			if err != nil {
				t.Fatal(err)
			}
			for rows.Next() {
				vals := make([]any, len(cols))
				args := make([]any, len(cols))
				for i := range vals {
					args[i] = &vals[i]
				}
				if err := rows.Scan(args...); err != nil {
					t.Fatal(err)
				}
				out[table] = append(out[table], vals)
			}
			if err := rows.Err(); err != nil {
				t.Fatal(err)
			}
			rows.Close()
		}
		return out
	}
	before := snapshot()
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = platform.Open(path, append(schema, mission.ProjectWorkGroupsMigration, mission.GroupPlanMigration)...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	request = missionClient(t, db)
	groups := "/missions/" + project + "/work-groups"
	raw := request("GET", groups, "", 200)
	if len(raw["groups"].([]any)) != 0 || len(raw["work"].([]any)) != 2 {
		t.Fatalf("unexpected old project tree: %v", raw)
	}
	for _, work := range raw["work"].([]any) {
		if work.(map[string]any)["group_id"] != "" {
			t.Fatal("old work was backfilled")
		}
	}
	request("GET", "/missions/"+goal+"/work-groups", "", 404)
	create := func(path, title, parent string, status int) record {
		return request("POST", path, payload(t, record{"title": title, "parent_id": parent}), status)
	}
	root := create(groups, "飞书接入", "", 201)["id"].(string)
	sub := create(groups, "连接配置", root, 201)["id"].(string)
	if create(groups, "连接配置", root, 201)["id"] != sub {
		t.Fatal("retry duplicated a sibling")
	}
	create(groups, "多余的一层", sub, 400)
	create("/missions/"+other+"/work-groups", "跨项目", root, 400)
	second := create(groups, "应用接入", "", 201)["id"].(string)
	create(groups, "连接配置", second, 201)
	foreign := create("/missions/"+other+"/work-groups", "飞书接入", "", 201)["id"].(string)
	move := func(body string, status int) record { return request("PATCH", "/work/W_chat/group", body, status) }
	move(`{}`, 400)
	move(`{"path":["一","二","三"]}`, 400)
	move(`{"path":["不存在"]}`, 400)
	move(`{"path":["连接配置"]}`, 409)
	move(fmt.Sprintf(`{"group_id":%q}`, foreign), 400)
	if move(`{"path":["飞书接入"]}`, 200)["group_id"] != root {
		t.Fatal("cannot attach directly to major group")
	}
	move(fmt.Sprintf(`{"group_id":%q,"expected_group_id":""}`, sub), 409)
	if move(`{"path":["飞书接入","连接配置"]}`, 200)["group_id"] != sub {
		t.Fatal("wrong path")
	}
	if move(`{"path":[]}`, 200)["group_id"] != "" {
		t.Fatal("cannot move back to project root")
	}
	if !reflect.DeepEqual(before, snapshot()) {
		t.Fatal("upgrade or grouping changed a Work, history, delivery or execution record")
	}
	move(fmt.Sprintf(`{"group_id":%q}`, sub), 200)
	exec("UPDATE work_items SET mission_id=? WHERE id='W_chat'", other)
	var memberships int
	if err := db.QueryRow("SELECT count(*) FROM work_group_memberships").Scan(&memberships); err != nil || memberships != 0 {
		t.Fatalf("old membership crossed projects: %d %v", memberships, err)
	}
}

func TestGroupPlanKeepsEvidenceOnItsWork(t *testing.T) {
	db, err := platform.Open(filepath.Join(t.TempDir(), "plans.db"), ledger.Migration, mission.Migration, mission.ProjectDefaultCWDMigration, mission.ProjectWorkGroupsMigration, mission.GroupPlanMigration)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	request := missionClient(t, db)
	project := request("POST", "/missions", `{"kind":"project","title":"容量"}`, 201)["id"].(string)
	groups := "/missions/" + project + "/work-groups"
	group := request("POST", groups, `{"title":"性能"}`, 201)["id"].(string)
	for _, id := range []string{"W_a", "W_b"} {
		if _, err := db.Exec("INSERT INTO work_items(id,mission_id,title,status,created_at,updated_at) VALUES(?,?,?,'open','old','old')", id, project, id); err != nil {
			t.Fatal(err)
		}
	}
	request("PATCH", "/work/W_a/group", payload(t, record{"group_id": group}), 200)
	update := request("POST", "/updates", `{"target_type":"work","target_id":"W_a","kind":"result","summary":"目录返回 304"}`, 201)["id"]
	url := groups + "/" + group + "/plan"
	request("GET", url, "", 200)
	body := record{"expected_revision": 0, "goal": "容量目标", "steps": []record{{"work_id": "W_a", "action": "回归"}}, "evidence": []record{{"work_id": "W_a", "update_id": update, "scope": "staging 目录"}}}
	// Only the targeted staging check supports the recorded verdict.
	if _, err := db.Exec(`INSERT INTO verifications(id,kind,verdict,summary,environment,scope,observed_at,created_at) VALUES('V_a','acceptance','passed','页面回归','staging','目录','now','now');
 INSERT INTO verification_targets(verification_id,target_kind,target_id) VALUES('V_a','work','W_a')`); err != nil {
		t.Fatal(err)
	}
	body["evidence"] = append(body["evidence"].([]record), record{"work_id": "W_a", "verification_id": "V_a", "scope": "浏览器回归"})
	request("PUT", url, payload(t, body), 200)
	request("PUT", url, payload(t, body), 409)
	body["expected_revision"] = 1
	body["steps"] = []record{{"work_id": "W_b", "action": "越界"}}
	request("PUT", url, payload(t, body), 400)
	read := request("GET", url, "", 200)
	if read["revision"] != float64(1) || read["evidence"].([]any)[0].(map[string]any)["summary"] != "目录返回 304" {
		t.Fatalf("unexpected plan %v", read)
	}
	source := read["evidence"].([]any)[1].(map[string]any)
	if source["environment"] != "staging" || source["recorded_scope"] != "目录" || source["verdict"] != "passed" {
		t.Fatal(source)
	}
	foreign := request("POST", "/updates", `{"target_type":"work","target_id":"W_b","kind":"result","summary":"另一个范围"}`, 201)["id"]
	body["steps"] = []record{}
	body["evidence"] = []record{{"work_id": "W_a", "update_id": foreign, "scope": "目录"}}
	request("PUT", url, payload(t, body), 400)
	request("PATCH", "/work/W_a/group", `{"path":[]}`, 200)
	read = request("GET", url, "", 200)
	if len(read["steps"].([]any)) != 0 || len(read["evidence"].([]any)) != 0 {
		t.Fatalf("removed Work still visible: %v", read)
	}
}
