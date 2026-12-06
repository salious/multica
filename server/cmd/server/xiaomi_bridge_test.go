package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/multica-ai/multica/server/internal/cli"
	"github.com/multica-ai/multica/server/internal/xiaomi"
)

type speakerTransport struct {
	localHost string
	device    string
	played    chan string
	polls     int
}

func (s *speakerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Host == s.localHost {
		return http.DefaultTransport.RoundTrip(r)
	}
	w := httptest.NewRecorder()
	switch r.URL.Host + r.URL.Path {
	case "api2.mina.mi.com/admin/v2/device_list":
		fmt.Fprintf(w, `{"code":0,"data":[{"hardware":"OH2P","deviceID":%q}]}`, s.device)
	case "userprofile.mina.mi.com/device_profile/v2/conversation":
		s.polls++
		if s.polls == 2 {
			now := time.Now().UnixMilli()
			fmt.Fprintf(w, `{"code":0,"data":{"records":[{"time":%d,"query":"二加二等于几","requestId":"question"},{"time":%d,"query":"帮我找小禾","requestId":"handoff","answers":[{"tts":{"text":"小禾已接通，请提问。"}}]}]}}`, now, now-1)
		} else {
			io.WriteString(w, `{"code":0,"data":{"records":[]}}`)
		}
	case "api2.mina.mi.com/remote/ubus":
		if r.FormValue("deviceId") != s.device {
			return nil, fmt.Errorf("incorrect playback target")
		}
		var line struct{ Text string }
		if err := json.Unmarshal([]byte(r.FormValue("message")), &line); err != nil {
			return nil, err
		}
		s.played <- line.Text
		io.WriteString(w, `{"code":0}`)
	default:
		return nil, fmt.Errorf("unexpected speaker service")
	}
	return w.Result(), nil
}

func TestXiaomiSpeakerToNativeChat(t *testing.T) {
	fx := workspaceFixture(t)
	rt := fx.Runtime(t, "Voice runtime")
	agent := fx.Agent(t, "Voice agent", rt)
	speaker := &speakerTransport{localHost: strings.TrimPrefix(testServer.URL, "http://"), device: uuid.NewString(), played: make(chan string, 4)}
	key := fmt.Sprintf("%x", sha256.Sum256([]byte(speaker.device)))
	request := func(method, path string, body any, status int) map[string]any {
		return submissionStatus(t, testServer.URL, testToken, testWorkspaceID, method, path, body, status)
	}
	request("POST", "/api/xiaomi/devices", map[string]any{"devices": []map[string]string{{"id": key, "name": "OH2P"}}}, 204)
	request("PUT", "/api/xiaomi/channels/"+agent, map[string]string{"device": key, "alias": "小禾", "prompt": "Use short sentences."}, 204)
	t.Cleanup(func() {
		testPool.Exec(context.Background(), "DELETE FROM channel_installation WHERE agent_id=$1", agent)
	})
	path := filepath.Join(t.TempDir(), "session")
	if err := os.WriteFile(path, []byte(`{"userId":42,"micoapi":["secret","token"]}`), 0600); err != nil {
		t.Fatal(err)
	}
	client := cli.NewAPIClient(testServer.URL, testWorkspaceID, testToken)
	client.HTTPClient.Transport = speaker
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	done := make(chan error, 1)
	go func() { done <- xiaomi.Run(ctx, client, path, "", false, io.Discard) }()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()
	var task struct {
		ID      string
		Agent   string `json:"agent_id"`
		Session string `json:"chat_session_id"`
		Channel string `json:"chat_channel_type"`
		Prompt  string `json:"chat_voice_prompt"`
	}
	api := cli.NewAPIClient(testServer.URL, testWorkspaceID, testToken)
	for task.ID == "" && ctx.Err() == nil {
		var claim struct{ Task json.RawMessage }
		if err := api.PostJSON(ctx, "/api/daemon/runtimes/"+rt+"/tasks/claim", map[string]string{}, &claim); err != nil {
			t.Fatal("claim failed", err)
		}
		if len(claim.Task) > 0 {
			if err := json.Unmarshal(claim.Task, &task); err != nil {
				t.Fatal(err)
			}
		}
		if task.ID == "" {
			time.Sleep(50 * time.Millisecond)
		}
	}
	if task.Channel != "xiaomi" || task.Agent != agent || task.Session == "" || task.Prompt != "Use short sentences." {
		t.Fatal("missing native Chat claim or voice instructions")
	}
	cleanupSubmissionSession(t, testToken, testWorkspaceID, task.Session)
	endpoint := "/api/daemon/tasks/" + task.ID
	for _, op := range []struct {
		path string
		body map[string]string
	}{
		{"/start", map[string]string{}}, {"/complete", map[string]string{"output": `{"spoken_text":"四","full_text":"二加二等于四。"}`}},
	} {
		if err := api.PostJSON(ctx, endpoint+op.path, op.body, nil); err != nil {
			t.Fatal("runtime update", err)
		}
	}
	for heardAnswer := false; !heardAnswer; {
		select {
		case text := <-speaker.played:
			if text == "四" {
				heardAnswer = true
			} else if text != "收到，请稍等。" {
				t.Fatalf("unexpected spoken reply %q", text)
			}
		case <-ctx.Done():
			t.Fatal("no TTS")
		}
	}
	var history []struct{ Content string }
	if err := api.GetJSON(ctx, "/api/chat/sessions/"+task.Session+"/messages", &history); err != nil || len(history) != 2 || history[0].Content != "二加二等于几" || !strings.Contains(history[1].Content, "二加二等于四。") {
		t.Fatal("missing full Chat history", err)
	}
}
