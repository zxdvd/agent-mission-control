package mission_test

import (
	"path/filepath"
	"testing"

	"github.com/zxdvd/agent-mission-control/internal/mission"
	"github.com/zxdvd/agent-mission-control/internal/platform"
)

func TestProjectDefaultDirectoryRoundTripsThroughMissionAPI(t *testing.T) {
	request := client(t)
	cwd := filepath.Join(t.TempDir(), "remote workspace")
	project := request("POST", "/missions", payload(t, record{"kind": "project", "title": "Payments", "default_cwd": cwd}), 201)
	id := project["id"].(string)
	if project["default_cwd"] != cwd {
		t.Fatalf("create lost the project directory: %v", project)
	}
	if got := request("GET", "/missions/"+id, "", 200); got["default_cwd"] != cwd {
		t.Fatalf("detail lost the project directory: %v", got)
	}
	for _, path := range []string{"/missions?kind=project", "/missions?kind=project&view=summary"} {
		list := request("GET", path, "", 200)["items"].([]any)
		if len(list) != 1 || list[0].(map[string]any)["default_cwd"] != cwd {
			t.Fatalf("project query %s lost the project directory: %v", path, list)
		}
	}
}

func TestProjectDefaultDirectoryValidatesAndClearsWithRevision(t *testing.T) {
	request := client(t)
	cwd := filepath.Join(t.TempDir(), "worker")
	goal := request("POST", "/missions", `{"title":"Existing goal caller"}`, 201)
	if goal["kind"] != "goal" || goal["default_cwd"] != "" {
		t.Fatalf("omitted kind no longer defaults to goal with no directory: %v", goal)
	}
	request("POST", "/missions", payload(t, record{"title": "Omitted kind", "default_cwd": cwd}), 400)
	request("POST", "/missions", payload(t, record{"kind": "service", "title": "Cannot configure a service directory", "default_cwd": cwd}), 400)
	for _, invalid := range []string{"relative/path", cwd + "\nnext", cwd + "\x00suffix"} {
		request("POST", "/missions", payload(t, record{"kind": "project", "title": "Invalid directory", "default_cwd": invalid}), 400)
	}
	project := request("POST", "/missions", payload(t, record{"kind": "project", "title": "Project", "default_cwd": cwd}), 201)
	path := "/missions/" + project["id"].(string)
	request("PATCH", path, `{"expected_revision":1,"default_cwd":"relative"}`, 400)
	request("PATCH", path, `{"expected_revision":1,"kind":"service"}`, 400)
	next := filepath.Join(cwd, "next")
	changed := request("PATCH", path, payload(t, record{"expected_revision": 1, "default_cwd": next}), 200)
	if changed["default_cwd"] != next || changed["revision"] != float64(2) {
		t.Fatalf("did not save the directory change: %v", changed)
	}
	request("PATCH", path, `{"expected_revision":1,"default_cwd":""}`, 409)
	cleared := request("PATCH", path, `{"expected_revision":2,"default_cwd":""}`, 200)
	if cleared["kind"] != "project" || cleared["default_cwd"] != "" || cleared["revision"] != float64(3) {
		t.Fatalf("clearing changed project type or failed to update revision: %v", cleared)
	}
	request("PATCH", path, `{"expected_revision":3,"kind":"service"}`, 200)
}

func TestProjectDefaultDirectoryMigrationPreservesExistingMissions(t *testing.T) {
	path := filepath.Join(t.TempDir(), "pmc.db")
	before, err := platform.Open(path, mission.Migration)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = before.Close() })
	oldRequest := missionClient(t, before)
	project := oldRequest("POST", "/missions", `{"kind":"project","title":"Existing project","status":"paused"}`, 201)
	goal := oldRequest("POST", "/missions", `{"title":"Existing goal"}`, 201)
	if err := before.Close(); err != nil {
		t.Fatal(err)
	}

	after, err := platform.Open(path, mission.Migration, mission.ProjectDefaultCWDMigration)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = after.Close() })
	request := missionClient(t, after)
	for _, previous := range []record{project, goal} {
		detail := request("GET", "/missions/"+previous["id"].(string), "", 200)
		if detail["default_cwd"] != "" || detail["kind"] != previous["kind"] || detail["title"] != previous["title"] ||
			detail["revision"] != previous["revision"] || detail["status"] != previous["status"] {
			t.Fatalf("migration rewrote an existing mission: before %v, after %v", previous, detail)
		}
	}
	cwd := filepath.Join(t.TempDir(), "project")
	item := request("PATCH", "/missions/"+project["id"].(string), payload(t, record{"expected_revision": 1, "default_cwd": cwd}), 200)
	if item["default_cwd"] != cwd {
		t.Fatalf("upgraded project cannot be configured: %v", item)
	}
}
