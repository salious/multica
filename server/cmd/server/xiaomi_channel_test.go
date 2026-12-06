package main

import (
	"context"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func TestXiaomiVoiceTurn(t *testing.T) {
	agent := createSecondAgent(t)
	other := createSecondAgent(t)
	device := strings.Repeat("a", 64)
	request := func(method, path string, body any, status int) map[string]any {
		return submissionStatus(t, testServer.URL, testToken, testWorkspaceID, method, path, body, status)
	}
	cfg := map[string]string{"device": device, "alias": "Acme Voice", "prompt": "Use a single sentence."}
	channel := "/api/xiaomi/channels/" + agent
	request("POST", "/api/xiaomi/devices", map[string]any{"devices": []any{map[string]string{"id": device, "name": "OH2P"}}}, 204)
	request("PUT", channel, cfg, 204)
	fx := workspaceFixture(t)
	email := "speaker-" + uuid.NewString() + "@example.test"
	visitor := fx.User(t, "Speaker visitor", email)
	fx.Member(t, testWorkspaceID, visitor, "admin")
	token, err := generateTestJWT(visitor, email, "Speaker visitor")
	if err != nil {
		t.Fatal(err)
	}
	own := submissionStatus(t, testServer.URL, token, testWorkspaceID, "GET", "/api/xiaomi/channels", nil, 200)
	if len(own["devices"].([]any)) != 0 || len(own["channels"].(map[string]any)) != 0 {
		t.Fatal("private speaker discovery or configuration leaked")
	}
	submissionStatus(t, testServer.URL, token, testWorkspaceID, "POST", "/api/xiaomi/devices", map[string]any{"devices": []any{map[string]string{"id": device, "name": "OH2P"}}}, 204)
	submissionStatus(t, testServer.URL, token, testWorkspaceID, "PUT", "/api/xiaomi/channels/"+other, map[string]string{"device": device, "alias": "another"}, 409)
	t.Cleanup(func() {
		testPool.Exec(context.Background(), `DELETE FROM channel_installation WHERE workspace_id=$1 AND agent_id=$2 AND channel_type='xiaomi'`, testWorkspaceID, agent)
	})
	request("PUT", "/api/xiaomi/channels/"+other, map[string]string{"device": device, "alias": "acme-voice"}, 409)
	channels := request("GET", "/api/xiaomi/channels", nil, 200)["channels"].(map[string]any)
	revision := channels[agent].(map[string]any)["revision"].(string)
	session := request("POST", "/api/chat/sessions", map[string]string{"agent_id": agent, "xiaomi_revision": revision, "title": "OH2P"}, 201)["id"].(string)
	cleanupSubmissionSession(t, testToken, testWorkspaceID, session)
	source := request("GET", "/api/chat/sessions/"+session, nil, 200)["channel_source"].(map[string]any)
	if source["channel_type"] != "xiaomi" {
		t.Fatal(source)
	}
	msg := map[string]string{"content": "voice question", "submission_id": uuid.NewString(), "xiaomi_revision": revision}
	send := "/api/chat/sessions/" + session + "/messages"
	task := request("POST", send, msg, 201)["task_id"].(string)
	if request("POST", send, msg, 201)["task_id"] != task {
		t.Fatal("duplicate task")
	}
	var prompt string
	fx.QueryRow(t, `SELECT config->>'prompt' FROM channel_task_delivery WHERE task_id=$1 AND channel_type='xiaomi'`, task).Scan(&prompt)
	if prompt != cfg["prompt"] {
		t.Fatal(prompt)
	}
	machine := mintAgentTaskToken(t, agent, task, testUserID)
	submissionStatus(t, testServer.URL, machine, testWorkspaceID, "GET", "/api/xiaomi/channels", nil, 403)
	request("DELETE", channel, nil, 204)
	msg["submission_id"] = uuid.NewString()
	request("POST", send, msg, 409)
	web := request("POST", send, map[string]string{"content": "web follow-up"}, 201)["task_id"]
	var isVoice bool
	fx.QueryRow(t, `SELECT EXISTS(SELECT 1 FROM channel_task_delivery WHERE task_id=$1)`, web).Scan(&isVoice)
	if isVoice {
		t.Fatal("web turn inherited the speaker")
	}
}
